package integrate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

func captured(t *testing.T) (*Store, *repo, Candidate) {
	t.Helper()
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n\nfunc Add(a, b int) int { return a - b }\n")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return s, r, c
}

func passing(name, head string) Verification {
	return Verification{Head: head, Name: name, Importance: Required,
		Passed: true, StartedAt: time.Now(), FinishedAt: time.Now()}
}

// §13: a result from another commit cannot count, and cannot attach.
func TestVerificationFromAnotherCommitIsRefused(t *testing.T) {
	s, _, c := captured(t)
	stale := passing("tests", "0000000000000000000000000000000000000000")
	_, err := s.AttachVerification(c.ID, stale)
	if err == nil {
		t.Fatal("a check result from a different commit was attached")
	}
	if !strings.Contains(err.Error(), "vouches for") {
		t.Errorf("the refusal does not explain itself: %v", err)
	}
}

func TestVerificationGoesStaleWhenTheWorkMovesOn(t *testing.T) {
	s, r, c := captured(t)
	if _, err := s.AttachVerification(c.ID, passing("tests", c.Facts.Head)); err != nil {
		t.Fatal(err)
	}
	required := []Check{{Name: "tests", Importance: Required}}

	got, _ := s.Get(c.ID)
	if !got.Verified(required).Satisfied() {
		t.Fatal("a fresh passing check did not satisfy the requirement")
	}

	// The author commits again. A new candidate, and the old result
	// does not follow it.
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { return a + b }\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "again")
	c2, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	st := c2.Verified(required)
	if st.Satisfied() {
		t.Error("a check that passed on the previous commit satisfied the new one")
	}
	if len(st.MissingRequired) != 1 {
		t.Errorf("missing = %v", st.MissingRequired)
	}
}

// §12: no amount of approval erases a failing required check.
func TestApprovalDoesNotEraseAFailingRequiredCheck(t *testing.T) {
	s, _, c := captured(t)
	failed := Verification{Head: c.Facts.Head, Name: "tests", Importance: Required,
		ExitCode: 1, Passed: false, StartedAt: time.Now(), FinishedAt: time.Now(),
		Excerpt: "--- FAIL: TestAdd"}
	if _, err := s.AttachVerification(c.ID, failed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: "a person"},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(c.ID)
	p := DefaultPolicy()
	p.Checks = []Check{{Name: "tests", Importance: Required}}
	d := Decide(got, p, DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Fatal("a human approval overrode a failing required check")
	}
	var blocked bool
	for _, b := range d.Blockers {
		if b.Kind == BlockVerification && strings.Contains(b.Detail, "failed") {
			blocked = true
		}
	}
	if !blocked {
		t.Errorf("nothing blocked on the failing check: %+v", d.Blockers)
	}
}

func TestAnOptionalFailureDoesNotBlock(t *testing.T) {
	s, _, c := captured(t)
	if _, err := s.AttachVerification(c.ID, Verification{
		Head: c.Facts.Head, Name: "lint", Importance: Optional, ExitCode: 1,
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachVerification(c.ID, passing("tests", c.Facts.Head)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachReview(c.ID, Review{Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()}}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(c.ID)
	p := DefaultPolicy()
	p.Checks = []Check{{Name: "tests", Importance: Required}, {Name: "lint", Importance: Optional}}
	d := Decide(got, p, DriftReport{Drift: DriftNone})
	if !d.Ready {
		t.Errorf("an optional failure blocked: %s", d.Describe())
	}
}

// §15: the author cannot review its own work.
func TestASessionCannotReviewItsOwnWork(t *testing.T) {
	s, _, c := captured(t)
	_, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: author()},
	})
	if !errors.Is(err, ErrNotIndependent) {
		t.Fatalf("the author reviewed its own work: %v", err)
	}
}

func TestADifferentSessionOfTheSameProviderIsIndependent(t *testing.T) {
	s, _, c := captured(t)
	// Same provider as the author, different session. That IS
	// independent: two Claude sessions are two conversations.
	other := provider.SessionRef{Provider: provider.Claude, ID: "another-session"}
	if _, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: other},
	}); err != nil {
		t.Fatalf("a different session of the same provider was refused: %v", err)
	}
	got, _ := s.Get(c.ID)
	if got.Reviewed().Independent() != 1 {
		t.Error("it was not counted as independent")
	}
}

// §16: a human is not a fake session.
func TestAHumanReviewIsNotGivenAFakeSession(t *testing.T) {
	s, _, c := captured(t)
	got, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: "yatish"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := got.Reviews[0]
	if r.Reviewer.Session.ID != "" {
		t.Errorf("a human review was given session %v", r.Reviewer.Session)
	}
	if got.Reviewed().Independent() != 1 {
		t.Error("a human approval was not counted")
	}
}

// §4: a review of another commit cannot attach, and does not count.
func TestAReviewFromAnotherCommitIsRefused(t *testing.T) {
	s, _, c := captured(t)
	_, err := s.AttachReview(c.ID, Review{
		Head: "0000000000000000000000000000000000000000", Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: "p"},
	})
	if err == nil {
		t.Fatal("a review of a different commit was attached")
	}
}

func TestAReviewDoesNotFollowTheWorkToANewCommit(t *testing.T) {
	s, r, c := captured(t)
	if _, err := s.AttachVerification(c.ID, passing("tests", c.Facts.Head)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachReview(c.ID, Review{Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: "p"}}); err != nil {
		t.Fatal(err)
	}
	p := DefaultPolicy()
	p.Checks = []Check{{Name: "tests", Importance: Required}}

	got, _ := s.Get(c.ID)
	if !Decide(got, p, DriftReport{Drift: DriftNone}).Ready {
		t.Fatal("the reviewed and verified candidate is not ready")
	}

	// New work on the same branch.
	r.write("app.go", "package app\n\nfunc Add(a, b int) int { panic(\"surprise\") }\n")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "surprise")
	c2, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	d := Decide(c2, p, DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Fatal("a review and a check from the previous commit made new, unreviewed " +
			"code ready to propose")
	}
	if len(c2.Reviewed().Fresh) != 0 {
		t.Error("the earlier review counted as fresh")
	}
}

// §23: requesting changes does not mutate the candidate.
func TestRequestingChangesLeavesTheCandidateAsItWas(t *testing.T) {
	s, _, c := captured(t)
	head := c.Facts.Head
	got, err := s.AttachReview(c.ID, Review{
		Head: head, Verdict: RequestChanges,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()},
		Findings: []Finding{{Severity: SeverityBlocking, Path: "app.go", Line: 3,
			Summary: "Add now subtracts", Category: "correctness", Checkable: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Facts.Head != head {
		t.Error("the candidate's commit changed")
	}
	if got.Stage != StageChangesRequested {
		t.Errorf("stage = %s", got.Stage)
	}
	if !got.Matches() {
		t.Error("the candidate no longer matches its own facts")
	}
	d := Decide(got, DefaultPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("a candidate with changes requested is ready")
	}
}

// §10: Run fills the exit code from a process, not from a caller.
func TestVerificationRecordsWhatAProcessActuallyDid(t *testing.T) {
	dir := t.TempDir()
	ok, err := Run(context.Background(), dir,
		Check{Name: "true", Argv: []string{"true"}, Importance: Required}, "cand-x", "abc")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !ok.Passed || ok.ExitCode != 0 {
		t.Errorf("a successful command reported %+v", ok)
	}
	if ok.Excerpt != "" {
		t.Error("a passing check kept output nobody needs")
	}

	bad, err := Run(context.Background(), dir,
		Check{Name: "false", Argv: []string{"false"}, Importance: Required}, "cand-x", "abc")
	if err != nil {
		t.Fatalf("Run on a failing command returned an error; a failing check is the "+
			"answer, not a malfunction: %v", err)
	}
	if bad.Passed || bad.ExitCode == 0 {
		t.Errorf("a failing command reported %+v", bad)
	}

	// A command that cannot start IS an error: cux failed to ask.
	if _, err := Run(context.Background(), dir,
		Check{Name: "nope", Argv: []string{"definitely-not-a-real-binary-xyzzy"}}, "c", "h"); err == nil {
		t.Error("a command that could not be started was reported as a check result")
	}
	// And a check with no command verifies nothing.
	if _, err := Run(context.Background(), dir, Check{Name: "empty"}, "c", "h"); !errors.Is(err, ErrNoCommand) {
		t.Errorf("a check with no command: %v", err)
	}
	// A result must know which commit it is about.
	if _, err := Run(context.Background(), dir,
		Check{Name: "true", Argv: []string{"true"}}, "", ""); err == nil {
		t.Error("a verification was produced with no candidate or commit; it could be " +
			"attached to anything")
	}
}

func TestAFailingCheckKeepsTheTailOfItsOutput(t *testing.T) {
	dir := t.TempDir()
	v, err := Run(context.Background(), dir, Check{
		Name: "noisy", Argv: []string{"sh", "-c", "echo first; echo LAST_LINE_MATTERS; exit 3"},
		Importance: Required,
	}, "cand", "head")
	if err != nil {
		t.Fatal(err)
	}
	if v.ExitCode != 3 {
		t.Errorf("exit code = %d", v.ExitCode)
	}
	if !strings.Contains(v.Excerpt, "LAST_LINE_MATTERS") {
		t.Errorf("the excerpt does not include the end of the output: %q", v.Excerpt)
	}
}

func TestATimeoutIsNotAFailure(t *testing.T) {
	dir := t.TempDir()
	v, err := Run(context.Background(), dir, Check{
		Name: "slow", Argv: []string{"sleep", "5"}, Importance: Required,
		Timeout: 200 * time.Millisecond,
	}, "cand", "head")
	if err != nil {
		t.Fatal(err)
	}
	if !v.TimedOut {
		t.Error("a killed check was not marked as timed out")
	}
	if v.Passed {
		t.Error("a timed-out check reported as passed")
	}
}

// Found by running `cux review status` against a real failing test.
//
// The project had no configured policy, Decide consulted only the
// policy's list of checks, and a candidate whose tests demonstrably
// failed was declared ready to propose -- while the summary line, which
// counted results rather than passes, said "1 passed".
func TestARecordedFailureBlocksEvenWhenThePolicyDoesNotNameIt(t *testing.T) {
	s, _, c := captured(t)
	failed := Verification{
		Head: c.Facts.Head, Name: "tests", Importance: Required,
		ExitCode: 1, Passed: false,
		StartedAt: time.Now(), FinishedAt: time.Now(),
		Excerpt: "--- FAIL: TestAdd",
	}
	if _, err := s.AttachVerification(c.ID, failed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachReview(c.ID, Review{Head: c.Facts.Head, Verdict: Approve,
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: "somebody"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(c.ID)

	// The empty policy: no checks named at all.
	d := Decide(got, DefaultPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Fatal("a candidate whose tests failed was declared ready, because the policy " +
			"did not happen to name the check. A policy says what must RUN; it does " +
			"not get to un-know a failure that already happened.")
	}
	var blocked bool
	for _, b := range d.Blockers {
		if b.Kind == BlockVerification && strings.Contains(b.Detail, "tests") {
			blocked = true
		}
	}
	if !blocked {
		t.Errorf("nothing blocked on the failure: %+v", d.Blockers)
	}
	// And the rendering must not claim it passed.
	text := d.Describe()
	if strings.Contains(text, "1 passed") {
		t.Errorf("the summary counted a failure as a pass:\n%s", text)
	}
}

func TestTheSummaryCountsPassesNotResults(t *testing.T) {
	s, _, c := captured(t)
	if _, err := s.AttachVerification(c.ID, passing("build", c.Facts.Head)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AttachVerification(c.ID, Verification{
		Head: c.Facts.Head, Name: "lint", Importance: Optional, ExitCode: 1,
		StartedAt: time.Now(), FinishedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(c.ID)
	st := got.Verified(nil)
	if st.Passed() != 1 {
		t.Errorf("Passed() = %d with one pass and one failure", st.Passed())
	}
	if st.Failed() != 1 {
		t.Errorf("Failed() = %d", st.Failed())
	}
}

// A reviewer reads source code, which is the single most likely place
// for a credential to be quoted back at cux.
func TestACredentialInAReviewIsRefused(t *testing.T) {
	s, _, c := captured(t)
	const token = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	_, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: RequestChanges,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()},
		Summary:  "the hardcoded " + token + " should not be here",
	})
	if !errors.Is(err, ErrCredential) {
		t.Fatalf("a credential in a review summary was stored: %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("the refusal quoted the credential: %v", err)
	}

	// And in a finding, which is the more likely place: a reviewer
	// pointing at the line it found.
	_, err = s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: RequestChanges,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()},
		Summary:  "one problem",
		Findings: []Finding{{Severity: SeverityBlocking, Path: "app.go",
			Summary: "remove " + token}},
	})
	if !errors.Is(err, ErrCredential) {
		t.Fatalf("a credential in a finding was stored: %v", err)
	}

	// Talking ABOUT credentials must still work, or the screen would
	// eat the most useful review a security reviewer can write.
	if _, err := s.AttachReview(c.ID, Review{
		Head: c.Facts.Head, Verdict: RequestChanges,
		Reviewer: Reviewer{Kind: ReviewerModel, Session: reviewerSession()},
		Summary:  "this logs the Authorization header value into an error string",
	}); err != nil {
		t.Errorf("a review discussing credentials was refused: %v", err)
	}
}
