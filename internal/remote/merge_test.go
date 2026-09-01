package remote

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// openPR sets up a fake with a candidate branch and an open PR.
func openPR(t *testing.T) (*fakeRemote, PullRequest) {
	t.Helper()
	f := newFake()
	f.setBranch("cux/candidate", candSHA)
	f.setChecks(candSHA, passing(candSHA, "Go", "Build (linux/arm64)"))
	pr, err := f.CreatePullRequest(context.Background(), PRRequest{
		Slug: "acme/demo", HeadRef: "cux/candidate", BaseRef: "main",
		Title: "t", Body: "b",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.writes = nil
	return f, pr
}

func preview(t *testing.T, f *fakeRemote, n int) MergePreview {
	t.Helper()
	p, err := BuildMergePreview(context.Background(), f, "acme/demo", n, Squash, false)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Matches() {
		t.Fatal("a fresh preview does not match its own fingerprint")
	}
	return p
}

// §29: the approval is bound to everything the decision rested on.
func TestApprovalIsInvalidatedByEveryFactItRestedOn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *fakeRemote, pr PullRequest)
		expect string
	}{
		{"the PR head moves", func(f *fakeRemote, pr PullRequest) {
			f.mu.Lock()
			f.prs[pr.Number].HeadSHA = otherSHA
			f.mu.Unlock()
			f.setChecks(otherSHA, passing(otherSHA, "Go", "Build (linux/arm64)"))
		}, "head"},
		{"the target moves", func(f *fakeRemote, _ PullRequest) {
			f.setBranch("main", "moved1111111111111111111111111111111111111")
		}, "target"},
		{"a check goes red", func(f *fakeRemote, _ PullRequest) {
			c := passing(candSHA, "Go")
			c.Runs = append(c.Runs, Check{Name: "Build (linux/arm64)", SHA: candSHA,
				Conclusion: CheckFailure})
			f.setChecks(candSHA, c)
		}, "checks"},
		{"a check appears", func(f *fakeRemote, _ PullRequest) {
			f.setChecks(candSHA, passing(candSHA, "Go", "Build (linux/arm64)", "New Check"))
		}, "check set"},
		{"required checks become knowable", func(f *fakeRemote, _ PullRequest) {
			c := passing(candSHA, "Go", "Build (linux/arm64)")
			c.RequirementsKnown = true
			c.Required = []string{"Go"}
			f.setChecks(candSHA, c)
		}, "required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, pr := openPR(t)
			approved := preview(t, f, pr.Number)
			tc.change(f, pr)

			_, err := Merge(context.Background(), f, f, approved)
			if err == nil {
				t.Fatalf("the merge went ahead after %s", tc.name)
			}
			if !errors.Is(err, ErrMoved) {
				t.Errorf("err = %v, want it to say the remote changed", err)
			}
			if !strings.Contains(err.Error(), tc.expect) {
				t.Errorf("the refusal does not name what changed (%q):\n%v", tc.expect, err)
			}
			if !strings.Contains(err.Error(), "Nothing was merged") {
				t.Errorf("the refusal does not say nothing happened: %v", err)
			}
			if w := f.wrote(); len(w) != 0 {
				t.Errorf("a refused merge wrote to the remote: %v", w)
			}
		})
	}
}

func TestAnUnchangedRemoteMergesCleanly(t *testing.T) {
	f, pr := openPR(t)
	approved := preview(t, f, pr.Number)

	out, err := Merge(context.Background(), f, f, approved)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !out.Verified {
		t.Error("the merge was not verified")
	}
	if out.HeadSHA != candSHA {
		t.Errorf("merged %s", out.HeadSHA)
	}
	if out.TargetBefore == out.TargetAfter {
		t.Error("the target did not move")
	}
	// §33: a squash produces a NEW commit. Demanding equality would
	// fail every correct squash.
	if out.TargetAfter == candSHA {
		t.Error("the squash result equals the candidate; the fake is not modelling squash")
	}
	if out.MergeCommitSHA != out.TargetAfter {
		t.Errorf("merge commit %s but target %s", out.MergeCommitSHA, out.TargetAfter)
	}
}

func TestAMergeWithoutAnApprovedPreviewIsRefused(t *testing.T) {
	f, pr := openPR(t)
	_, err := Merge(context.Background(), f, f, MergePreview{Repo: "acme/demo", Number: pr.Number})
	if err == nil {
		t.Fatal("a merge with no approved preview was performed")
	}
	if !strings.Contains(err.Error(), "nothing to check the remote against") {
		t.Errorf("err = %v", err)
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("it wrote anyway: %v", w)
	}
}

func TestATamperedPreviewIsRefused(t *testing.T) {
	f, pr := openPR(t)
	approved := preview(t, f, pr.Number)
	// Somebody edits the approved object rather than the remote.
	approved.HeadSHA = otherSHA

	_, err := Merge(context.Background(), f, f, approved)
	if err == nil {
		t.Fatal("a preview altered after approval was accepted")
	}
	if !strings.Contains(err.Error(), "altered after approval") {
		t.Errorf("err = %v", err)
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("it wrote anyway: %v", w)
	}
}

// §37, §41: a PR that is no longer open is not merged.
func TestAClosedPullRequestIsNotMerged(t *testing.T) {
	f, pr := openPR(t)
	approved := preview(t, f, pr.Number)
	f.mu.Lock()
	f.prs[pr.Number].State = PRClosed
	f.mu.Unlock()

	_, err := Merge(context.Background(), f, f, approved)
	if err == nil {
		t.Fatal("a closed pull request was merged")
	}
	if !strings.Contains(err.Error(), "not open") {
		t.Errorf("err = %v", err)
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("it wrote anyway: %v", w)
	}
}

// §48: the head moves between the fingerprint check and the merge.
func TestAHeadThatMovesAtTheLastInstantIsCaught(t *testing.T) {
	f, pr := openPR(t)
	approved := preview(t, f, pr.Number)
	// Everything still matches when the fingerprint is recomputed;
	// the head moves inside the merge call itself.
	f.beforeMerge = func(fr *fakeRemote) {
		fr.mu.Lock()
		fr.prs[pr.Number].HeadSHA = otherSHA
		fr.mu.Unlock()
	}
	_, err := Merge(context.Background(), f, f, approved)
	if err == nil {
		t.Fatal("the head moved during the merge and it went ahead")
	}
	if !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v", err)
	}
}

// §32: an API result is not integration.
type unmergedRemote struct{ *fakeRemote }

func (u *unmergedRemote) Merge(ctx context.Context, m MergeRequest) (PullRequest, error) {
	pr, err := u.fakeRemote.Merge(ctx, m)
	if err != nil {
		return pr, err
	}
	// The API says fine; the PR does not report merged.
	pr.Merged, pr.State = false, PROpen
	return pr, nil
}

func TestAnApiSuccessDoesNotCountAsIntegration(t *testing.T) {
	base, pr := openPR(t)
	u := &unmergedRemote{fakeRemote: base}
	approved := preview(t, base, pr.Number)

	out, err := Merge(context.Background(), u, u, approved)
	if err == nil {
		t.Fatal("a merge that the PR does not report as merged was accepted")
	}
	if out.Verified {
		t.Error("it was marked verified")
	}
	if !strings.Contains(err.Error(), "not integration") {
		t.Errorf("err = %v", err)
	}
}

// A target that ends up somewhere other than the merge result.
type divergentRemote struct{ *fakeRemote }

func (d *divergentRemote) Merge(ctx context.Context, m MergeRequest) (PullRequest, error) {
	pr, err := d.fakeRemote.Merge(ctx, m)
	if err != nil {
		return pr, err
	}
	// Something else lands on main between the merge and the read.
	d.setBranch(pr.BaseRef, "someoneelse11111111111111111111111111111")
	return pr, nil
}

func TestAWrongResultingTargetIsRefused(t *testing.T) {
	base, pr := openPR(t)
	d := &divergentRemote{fakeRemote: base}
	approved := preview(t, base, pr.Number)

	out, err := Merge(context.Background(), d, d, approved)
	if err == nil {
		t.Fatal("the target holds something other than the merge result and it passed")
	}
	if out.Verified {
		t.Error("it was marked verified")
	}
	if !strings.Contains(err.Error(), "landed in between") {
		t.Errorf("err = %v", err)
	}
}

func TestAMergeCommitKeepsTheHeadReachable(t *testing.T) {
	f := newFake()
	f.setBranch("cux/candidate", candSHA)
	f.setChecks(candSHA, passing(candSHA, "Go"))
	pr, _ := f.CreatePullRequest(context.Background(), PRRequest{
		Slug: "acme/demo", HeadRef: "cux/candidate", BaseRef: "main", Title: "t", Body: "b"})
	p, err := BuildMergePreview(context.Background(), f, "acme/demo", pr.Number, MergeCommit, false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Merge(context.Background(), f, f, p)
	if err != nil {
		t.Fatalf("a merge-commit merge failed: %v", err)
	}
	if out.TargetAfter != candSHA {
		t.Errorf("a merge commit did not leave the head on the target: %s", out.TargetAfter)
	}
	if !MergeCommit.PreservesHeadSHA() || Squash.PreservesHeadSHA() || Rebase.PreservesHeadSHA() {
		t.Error("PreservesHeadSHA is wrong about which methods keep the head")
	}
}

func TestTheFingerprintIgnoresWhenItWasBuilt(t *testing.T) {
	f, pr := openPR(t)
	a := preview(t, f, pr.Number)
	b := preview(t, f, pr.Number)
	if a.Fingerprint != b.Fingerprint {
		t.Fatal("two previews of identical remote state have different fingerprints; " +
			"an approval could never survive the time it takes to read it")
	}
}

// The window the fingerprint cannot cover.
//
// BuildMergePreview reads the pull request, and Merge reads it again
// just before writing. Between those two reads the head can move, and
// the recomputed fingerprint -- built from the FIRST read -- would still
// match. The second read is the only thing that sees it.
type headMovesAfterPreview struct {
	*fakeRemote
	reads int
	moved string
}

func (h *headMovesAfterPreview) PullRequest(ctx context.Context, slug string, n int) (PullRequest, error) {
	pr, err := h.fakeRemote.PullRequest(ctx, slug, n)
	if err != nil {
		return pr, err
	}
	h.reads++
	// The first read inside Merge is BuildMergePreview's. The second is
	// the pre-write check.
	if h.reads > 1 {
		pr.HeadSHA = h.moved
	}
	return pr, nil
}

func TestAHeadThatMovesBetweenTheFingerprintAndTheWriteIsCaught(t *testing.T) {
	base, pr := openPR(t)
	h := &headMovesAfterPreview{fakeRemote: base, moved: otherSHA}
	approved := preview(t, base, pr.Number)
	h.reads = 0

	_, err := Merge(context.Background(), h, h, approved)
	if err == nil {
		t.Fatal("the head moved between the fingerprint check and the write, and the " +
			"merge went ahead. Everything reviewed was about a different commit.")
	}
	if !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "you approved") {
		t.Errorf("the refusal does not say what was approved: %v", err)
	}
	if w := base.wrote(); len(w) != 0 {
		t.Errorf("it merged anyway: %v", w)
	}
}

// A merge the remote accepts that leaves the target where it was.
type inertRemote struct{ *fakeRemote }

func (i *inertRemote) Merge(ctx context.Context, m MergeRequest) (PullRequest, error) {
	i.mu.Lock()
	before := i.branches["main"]
	i.mu.Unlock()
	pr, err := i.fakeRemote.Merge(ctx, m)
	if err != nil {
		return pr, err
	}
	// The API reports a merge; the branch did not move.
	i.setBranch("main", before)
	return pr, nil
}

func TestATargetThatDidNotMoveIsNotAnIntegration(t *testing.T) {
	base, pr := openPR(t)
	i := &inertRemote{fakeRemote: base}
	approved := preview(t, base, pr.Number)

	out, err := Merge(context.Background(), i, i, approved)
	if err == nil {
		t.Fatal("the pull request reported itself merged, the target never moved, and " +
			"cux called it integrated")
	}
	if out.Verified {
		t.Error("it was marked verified")
	}
	if !strings.Contains(err.Error(), "nothing landed") {
		t.Errorf("the refusal does not say what is wrong: %v", err)
	}
}
