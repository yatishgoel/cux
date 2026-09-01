package integrate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

func isolateHome(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "share"))
}

// repo builds a throwaway git repository with a main branch and a
// feature branch that changes one file.
type repo struct {
	dir string
	t   *testing.T
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{dir: t.TempDir(), t: t}
	r.git("init", "-q", "-b", "main")
	r.git("config", "user.email", "t@example.test")
	r.git("config", "user.name", "t")
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a + b }\n")
	r.write("README.md", "# demo\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "base")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) write(rel, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) head() string { return r.git("rev-parse", "HEAD") }

// branchWithChange creates a branch off main that changes app.go.
func (r *repo) branchWithChange(name, content string) string {
	r.git("checkout", "-q", "-b", name)
	r.write("app.go", content)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "change on "+name)
	return r.head()
}

func store(t *testing.T, r *repo) *Store {
	t.Helper()
	s, err := OpenFor(r.dir)
	if err != nil {
		t.Fatalf("OpenFor: %v", err)
	}
	return s
}

func author() provider.SessionRef {
	return provider.SessionRef{Provider: provider.Claude, ID: "author-session"}
}

func reviewerSession() provider.SessionRef {
	return provider.SessionRef{Provider: provider.Codex, ID: "reviewer-session"}
}

// The finding that shaped the phase: a caller cannot supply the facts.
func TestTheFactualHalfIsReadFromGitAndCannotBeSupplied(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	base := r.head()
	head := r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)

	c, err := s.Capture(CaptureOptions{
		TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main",
		Summary: "I fixed everything and all tests pass",
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if c.Facts.Head != head {
		t.Errorf("head = %q, want the real %q", c.Facts.Head, head)
	}
	if c.Facts.MergeBase != base {
		t.Errorf("merge base = %q, want %q", c.Facts.MergeBase, base)
	}
	if len(c.Facts.ChangedFiles) != 1 || c.Facts.ChangedFiles[0] != "app.go" {
		t.Errorf("changed files = %v, want [app.go]", c.Facts.ChangedFiles)
	}
	if len(c.Facts.Commits) != 1 {
		t.Errorf("commits = %v, want one", c.Facts.Commits)
	}
	// The author's claim is kept, and kept apart.
	if c.Summary != "I fixed everything and all tests pass" {
		t.Errorf("summary = %q", c.Summary)
	}
	// Nothing in the facts came from the summary. This is the property
	// task.Result did not have: there is no field a caller can set to
	// make cux believe a check passed.
	st := c.Verified([]Check{{Name: "tests", Importance: Required}})
	if st.Satisfied() {
		t.Error("a candidate with no check results reports its checks satisfied; " +
			"the author's claim that tests pass was treated as evidence")
	}
	if len(st.MissingRequired) != 1 {
		t.Errorf("missing = %v", st.MissingRequired)
	}
}

// §3, §4: identity is git facts, never the branch name.
func TestIdentityIsTheCommitAndNotTheBranch(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	first := r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)

	c1, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	// The same branch now points somewhere else.
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a * b }\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "second change")
	second := r.head()
	if second == first {
		t.Fatal("the branch did not move")
	}

	c2, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if c2.ID == c1.ID {
		t.Fatal("the branch moved and the candidate id did not change. A review of the " +
			"first commit would silently apply to the second.")
	}
	if c2.Generation != 2 || c2.Supersedes != c1.ID {
		t.Errorf("generation=%d supersedes=%q", c2.Generation, c2.Supersedes)
	}
	// The earlier candidate is untouched history.
	old, err := s.Get(c1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if old.Facts.Head != first {
		t.Errorf("the earlier candidate's head changed to %q", old.Facts.Head)
	}
	if old.Stage != StageSuperseded {
		t.Errorf("the earlier candidate is %s", old.Stage)
	}
}

func TestCapturingTheSameCommitTwiceIsOneCandidate(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	opts := CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"}

	a, err := s.Capture(opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Capture(opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID {
		t.Errorf("two captures of one commit produced %s and %s", a.ID, b.ID)
	}
	all, _ := s.ForTask("t-1")
	if len(all) != 1 {
		t.Errorf("%d candidates for one commit", len(all))
	}
}

// A record edited after capture is detectable.
func TestAnEditedCandidateFailsItsOwnIdentity(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "x")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Matches() {
		t.Fatal("a freshly captured candidate does not match its own facts")
	}
	tampered := c
	tampered.Facts.Head = "0000000000000000000000000000000000000000"
	if tampered.Matches() {
		t.Error("a candidate whose head was rewritten still matches its id; every " +
			"review attached to it was of different work")
	}
	d := Decide(tampered, DefaultPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("an edited candidate was declared ready")
	}
}

func TestACandidateMustNameItsTarget(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	s := store(t, r)
	_, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir})
	if err == nil {
		t.Error("a candidate was captured with no target; cux would have to guess " +
			"which branch this is meant to land on")
	}
}

func TestACredentialInASummaryIsRefused(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "x")
	s := store(t, r)
	const token = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	_, err := s.Capture(CaptureOptions{
		TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main",
		Summary: "pushed with " + token,
	})
	if !errors.Is(err, ErrCredential) {
		t.Fatalf("a credential in a summary was accepted: %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("the refusal quoted the credential: %v", err)
	}
}

// §6: dirty is captured, and blocks by default.
func TestADirtyWorktreeIsCapturedAndBlocks(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n")
	r.write("uncommitted.go", "package app\n")
	s := store(t, r)

	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Facts.Dirty {
		t.Fatal("an uncommitted file was not noticed")
	}
	if len(c.Facts.DirtyPaths) == 0 {
		t.Error("the dirty paths were not recorded")
	}
	d := Decide(c, DefaultPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("a candidate from a dirty worktree was declared ready; the proposal " +
			"would not be reproducible")
	}
	var found bool
	for _, b := range d.Blockers {
		if b.Kind == BlockDirty {
			found = true
		}
	}
	if !found {
		t.Errorf("nothing blocked on the dirty worktree: %+v", d.Blockers)
	}
}

func TestANonGitDirectoryProducesAnHonestlyEmptyCandidate(t *testing.T) {
	isolateHome(t)
	dir := t.TempDir()
	s, err := OpenFor(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: dir, Target: "main"})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if c.Facts.Head != "" {
		t.Errorf("a directory with no git produced a head: %q", c.Facts.Head)
	}
	if c.Facts.Complete() {
		t.Error("facts with no commit report themselves complete")
	}
	d := Decide(c, DefaultPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("a candidate with no commit was declared ready")
	}
}

func TestTheStoreIsPrivateToTheUser(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "x")
	s := store(t, r)
	if _, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(s.file)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("candidates.json is %o", perm)
	}
}

var _ = work.ProjectID

// Found by running the command: a repository whose default branch was
// `master` accepted `--target main` and produced an empty candidate.
func TestATargetThatDoesNotResolveIsRefused(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n")
	s := store(t, r)

	_, err := s.Capture(CaptureOptions{
		TaskID: "t-1", Author: author(), Dir: r.dir, Target: "no-such-branch",
	})
	if err == nil {
		t.Fatal("a candidate was captured against a branch this repository does not " +
			"have. It would have had no merge base and no changed files, and every " +
			"emptiness would have read as a small change.")
	}
	if !strings.Contains(err.Error(), "no-such-branch") {
		t.Errorf("the refusal does not name the branch: %v", err)
	}
	// The suggestion matters: the ordinary cause is a branch that
	// exists on the remote and has not been fetched.
	if !strings.Contains(err.Error(), "fetch") {
		t.Errorf("the refusal does not say what to do: %v", err)
	}
}
