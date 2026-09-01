package integrate

import (
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Freshness and independence, tested on the functions directly.
//
// # Why not through the store
//
// AttachVerification and AttachReview REFUSE a result whose head does
// not match, so through the public path a stale record cannot exist.
// That is the right behaviour and it makes these functions unreachable
// with bad input -- which meant sabotaging them left the suite green.
//
// The logic is still load-bearing. It is what a hand-edited store, a
// future importer, or a file restored from a backup meets, and it is
// what makes Stale reportable at all. So it is tested as a function,
// against values a caller could not produce today and a file on disk
// certainly could.

func candidateWith(head string, vs []Verification, rs []Review, author provider.SessionRef) Candidate {
	c := Candidate{
		ID: "cand-x", TaskID: "t-1", Author: author,
		Facts:         GitFacts{Head: head, Target: "main"},
		Verifications: vs, Reviews: rs,
	}
	return c
}

func TestAResultFromAnotherCommitIsNeverCounted(t *testing.T) {
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const other = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	c := candidateWith(head, []Verification{
		{Head: other, Name: "tests", Importance: Required, Passed: true,
			StartedAt: time.Now(), FinishedAt: time.Now()},
	}, nil, provider.SessionRef{})

	st := c.Verified([]Check{{Name: "tests", Importance: Required}})
	if st.Satisfied() {
		t.Fatal("a passing check from a DIFFERENT commit satisfied the requirement. " +
			"That is 'reuse the result from the wrong SHA', and it is the whole " +
			"reason a verification records the head it ran against.")
	}
	if len(st.Fresh) != 0 {
		t.Errorf("%d results counted as fresh", len(st.Fresh))
	}
	if len(st.Stale) != 1 {
		t.Errorf("%d results reported as stale; they must be shown, not discarded", len(st.Stale))
	}
	if len(st.MissingRequired) != 1 {
		t.Errorf("missing = %v", st.MissingRequired)
	}
}

func TestAReviewOfAnotherCommitIsNeverCounted(t *testing.T) {
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const other = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	c := candidateWith(head, nil, []Review{
		{Head: other, Verdict: Approve, Reviewer: Reviewer{Kind: ReviewerHuman, Name: "p"}},
	}, provider.SessionRef{})

	rs := c.Reviewed()
	if rs.Independent() != 0 {
		t.Fatal("an approval of a DIFFERENT commit counted as an approval of this one")
	}
	if len(rs.Stale) != 1 {
		t.Errorf("%d reviews reported as stale", len(rs.Stale))
	}
	if len(rs.Fresh) != 0 {
		t.Errorf("%d reviews counted as fresh", len(rs.Fresh))
	}
}

// A review with no head at all must not be treated as current.
func TestAReviewWithNoCommitIsNotAnApproval(t *testing.T) {
	c := candidateWith("aaaa", nil, []Review{
		{Verdict: Approve, Reviewer: Reviewer{Kind: ReviewerHuman, Name: "p"}},
	}, provider.SessionRef{})
	if c.Reviewed().Independent() != 0 {
		t.Error("a review that names no commit counted as an approval; it approves " +
			"whatever the candidate happens to point at")
	}
}

// §15, at the counting layer as well as the attach layer.
func TestTheAuthorsOwnApprovalIsNotCounted(t *testing.T) {
	authorSession := provider.SessionRef{Provider: provider.Claude, ID: "author-1"}
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	c := candidateWith(head, nil, []Review{
		{Head: head, Verdict: Approve,
			Reviewer: Reviewer{Kind: ReviewerModel, Session: authorSession}},
	}, authorSession)

	rs := c.Reviewed()
	if rs.Independent() != 0 {
		t.Fatal("the session that wrote the work counted as an independent approval. " +
			"One conversation grading itself is not review.")
	}
	if len(rs.Fresh) != 1 {
		t.Errorf("the review was discarded rather than shown: %d fresh", len(rs.Fresh))
	}
	d := Decide(c, Policy{Approvals: 1}, DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("a candidate approved only by its own author was declared ready")
	}
}

func TestADifferentSessionCounts(t *testing.T) {
	authorSession := provider.SessionRef{Provider: provider.Claude, ID: "author-1"}
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	c := candidateWith(head, nil, []Review{
		{Head: head, Verdict: Approve, Reviewer: Reviewer{Kind: ReviewerModel,
			Session: provider.SessionRef{Provider: provider.Claude, ID: "someone-else"}}},
	}, authorSession)
	if c.Reviewed().Independent() != 1 {
		t.Error("a different session was not counted as independent")
	}
}

// §2: capture records what git says and nothing more. A candidate that
// arrived verified would mean the author's word was taken for it.
func TestAFreshlyCapturedCandidateIsNotVerified(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n")
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{
		TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main",
		Summary: "everything passes, I checked",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Stage != StageCaptured {
		t.Fatalf("a freshly captured candidate is %s. Capture reads git; it does not "+
			"check anything, and a stage that says otherwise takes the author's word "+
			"for it.", c.Stage)
	}
	if len(c.Verifications) != 0 || len(c.Reviews) != 0 {
		t.Error("a freshly captured candidate arrived with evidence attached")
	}
	d := Decide(c, Policy{Approvals: 1}, DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("a freshly captured candidate was ready to propose")
	}
}
