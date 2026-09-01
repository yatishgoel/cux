package integrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// §8: the target moving under a reviewed candidate.
func TestDriftIsDetectedAgainstRealGit(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}

	// Nothing has moved.
	if got := CheckDrift(r.dir, c, nil); got.Drift != DriftNone {
		t.Errorf("drift = %s with an unmoved target", got.Drift)
	}

	// main gains a commit somewhere else entirely.
	r.git("checkout", "-q", "main")
	r.write("docs.md", "# docs\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "unrelated")
	r.git("checkout", "-q", "feature")

	yes := true
	got := CheckDrift(r.dir, c, &yes)
	if got.Drift != DriftAhead {
		t.Errorf("drift = %s after the target moved", got.Drift)
	}
	if got.NewCommits != 1 {
		t.Errorf("new commits = %d", got.NewCommits)
	}
	if len(got.OverlappingPaths) != 0 {
		t.Errorf("unrelated changes were reported as overlapping: %v", got.OverlappingPaths)
	}
	// Drift on unrelated files does not block: the reviewed diff still
	// describes what would land.
	d := readyDecision(t, s, c)
	d2 := Decide(mustGet(t, s, c.ID), readyPolicy(), got)
	if !d2.Ready {
		t.Errorf("unrelated drift blocked a ready candidate: %s", d2.Describe())
	}
	_ = d
}

// The drift that matters: the target changed a file this candidate
// changes, so the reviewed diff is not the diff that would land.
func TestOverlappingDriftBlocks(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, c)

	// main changes app.go too.
	r.git("checkout", "-q", "main")
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a + b }\n// touched on main\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "main also changes app.go")
	r.git("checkout", "-q", "feature")

	got := CheckDrift(r.dir, c, boolp(true))
	if len(got.OverlappingPaths) != 1 || got.OverlappingPaths[0] != "app.go" {
		t.Fatalf("overlapping = %v, want [app.go]", got.OverlappingPaths)
	}
	d := Decide(mustGet(t, s, c.ID), readyPolicy(), got)
	if d.Ready {
		t.Fatal("the target changed the same file and the candidate stayed ready; " +
			"the review was of a different diff")
	}
	if !strings.Contains(d.Describe(), "app.go") {
		t.Errorf("the blocker does not name the file:\n%s", d.Describe())
	}
}

// §29: a conflict is a state, not something to resolve during review.
func TestAConflictIsDetectedAndBlocks(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, c)

	// main edits the same line differently.
	r.git("checkout", "-q", "main")
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a * b }\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "conflicting change")
	r.git("checkout", "-q", "feature")

	m := Mergeable(r.dir, c)
	if m == nil {
		t.Fatal("mergeability could not be determined in a healthy repository")
	}
	if *m {
		t.Fatal("a genuine conflict was reported as mergeable")
	}
	got := CheckDrift(r.dir, c, m)
	if got.Drift != DriftConflict {
		t.Errorf("drift = %s", got.Drift)
	}
	d := Decide(mustGet(t, s, c.ID), readyPolicy(), got)
	if d.Ready {
		t.Fatal("a conflicting candidate was declared ready")
	}
}

// §28: testing mergeability must not touch the developer's tree.
func TestTestingMergeabilityLeavesTheWorkingTreeAlone(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	c, _ := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})

	r.git("checkout", "-q", "main")
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a * b }\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "conflicting")
	r.git("checkout", "-q", "feature")

	before := r.git("status", "--porcelain=v1", "-uall")
	beforeHead := r.head()
	content, err := os.ReadFile(filepath.Join(r.dir, "app.go"))
	if err != nil {
		t.Fatal(err)
	}

	if m := Mergeable(r.dir, c); m == nil || *m {
		t.Fatalf("expected a conflict, got %v", m)
	}

	if after := r.git("status", "--porcelain=v1", "-uall"); after != before {
		t.Errorf("testing mergeability dirtied the working tree:\n  before %q\n  after  %q", before, after)
	}
	if r.head() != beforeHead {
		t.Error("testing mergeability moved HEAD")
	}
	now, _ := os.ReadFile(filepath.Join(r.dir, "app.go"))
	if string(now) != string(content) {
		t.Errorf("testing mergeability left conflict markers in a real file:\n%s", now)
	}
	if wt := r.git("worktree", "list"); strings.Contains(wt, "cux-review-") {
		t.Errorf("a review worktree was left behind:\n%s", wt)
	}
}

// §45: the reviewer gets its own checkout.
func TestAReviewerGetsADisposableCheckoutAndCannotTouchTheAuthors(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	head := r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")

	co, err := CheckoutAt(r.dir, head)
	if err != nil {
		t.Fatalf("CheckoutAt: %v", err)
	}
	if co.Dir == r.dir {
		t.Fatal("the reviewer was pointed at the author's checkout")
	}
	if strings.HasPrefix(co.Dir, r.dir) {
		t.Errorf("the review worktree is inside the author's repository: %s", co.Dir)
	}

	// A confused reviewer writes. The author's tree must not notice.
	if err := os.WriteFile(filepath.Join(co.Dir, "app.go"), []byte("package app\n// reviewer edited this\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	authorCopy, _ := os.ReadFile(filepath.Join(r.dir, "app.go"))
	if strings.Contains(string(authorCopy), "reviewer edited") {
		t.Fatal("a reviewer's edit reached the author's working tree")
	}
	if st := r.git("status", "--porcelain=v1", "-uall"); st != "" {
		t.Errorf("the author's tree is dirty after a reviewer wrote in its own: %q", st)
	}

	co.Close()
	if _, err := os.Stat(co.Dir); !os.IsNotExist(err) {
		t.Error("the review worktree survived Close")
	}
	if wt := r.git("worktree", "list"); strings.Contains(wt, "cux-review-") {
		t.Errorf("a worktree stayed registered:\n%s", wt)
	}
}

func TestCheckingOutAnUnknownCommitFailsClearly(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	_, err := CheckoutAt(r.dir, "0000000000000000000000000000000000000000")
	if err == nil {
		t.Fatal("a commit this repository does not have was checked out")
	}
	if !strings.Contains(err.Error(), "does not have") {
		t.Errorf("the error does not explain: %v", err)
	}
}

// A failed lookup must not read as "no drift".
func TestUnanswerableDriftBlocksRatherThanPassing(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "x")
	s := store(t, r)
	c, _ := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	makeReady(t, s, c)

	// A target that does not resolve at all.
	broken := c
	broken.Facts.Target = "no-such-branch"
	got := CheckDrift(r.dir, broken, nil)
	if got.Drift != DriftUnknown {
		t.Errorf("drift = %s for a target that does not resolve", got.Drift)
	}
	d := Decide(mustGet(t, s, c.ID), readyPolicy(), got)
	if d.Ready {
		t.Error("a candidate was declared ready while cux could not tell whether its " +
			"target had moved")
	}
}

// --- helpers ---------------------------------------------------------

func boolp(b bool) *bool { return &b }

func mustGet(t *testing.T, s *Store, id string) Candidate {
	t.Helper()
	c, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func readyPolicy() Policy {
	p := DefaultPolicy()
	p.Checks = []Check{{Name: "tests", Importance: Required}}
	return p
}

// makeReady attaches a passing check and an independent approval.
func makeReady(t *testing.T, s *Store, c Candidate) {
	t.Helper()
	if _, err := s.AttachVerification(c.ID, passing("tests", c.Facts.Head)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachReview(c.ID, Review{Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()},
		At:       time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func readyDecision(t *testing.T, s *Store, c Candidate) Decision {
	t.Helper()
	makeReady(t, s, c)
	return Decide(mustGet(t, s, c.ID), readyPolicy(), DriftReport{Drift: DriftNone})
}
