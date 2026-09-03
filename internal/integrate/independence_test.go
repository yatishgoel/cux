package integrate

import (
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

func reviewCandidate(head string, author provider.SessionRef, reviews ...Review) Candidate {
	c := Candidate{Author: author}
	c.Facts.Head = head
	c.Reviews = reviews
	return c
}

func human(name string, v Verdict, head string) Review {
	return Review{Head: head, Verdict: v, At: time.Now(),
		Reviewer: Reviewer{Kind: ReviewerHuman, Name: name}}
}

func model(sess provider.SessionRef, v Verdict, head string) Review {
	return Review{Head: head, Verdict: v, At: time.Now(),
		Reviewer: Reviewer{Kind: ReviewerModel, Session: sess}}
}

// One reviewer is one approval, however many times they approve.
//
// The product reproduction this pins: `cux review approve <c> --as bob`
// three times reported "3 independent approval(s)" and moved the
// candidate to ready. Three calls from bob are one person's opinion
// stated three times.
func TestRepeatedApprovalsFromOneReviewerAreOneApproval(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		human("bob", Approve, head),
		human("bob", Approve, head),
		human("bob", Approve, head))

	st := c.Reviewed()
	if got := st.Independent(); got != 1 {
		t.Fatalf("bob approving 3 times counted as %d independent approvals, want 1", got)
	}
	if st.Repeated != 2 {
		t.Errorf("Repeated = %d, want 2 — a reader must be able to see what was folded", st.Repeated)
	}
}

// Distinct reviewers are distinct approvals, so a two-approval policy is
// still reachable.
func TestDistinctReviewersEachCount(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		human("bob", Approve, head),
		human("bob", Approve, head),
		human("alice", Approve, head),
		human("alice", Approve, head))

	if got := c.Reviewed().Independent(); got != 2 {
		t.Fatalf("bob and alice counted as %d, want 2", got)
	}
}

// Identity is the person, not the spelling.
func TestReviewerIdentityIgnoresCaseAndSurroundingSpace(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		human("bob", Approve, head),
		human("  BOB ", Approve, head),
		human("Bob", Approve, head))

	if got := c.Reviewed().Independent(); got != 1 {
		t.Fatalf("bob spelled three ways counted as %d, want 1", got)
	}
}

// cux cannot tell two unnamed people apart, so it must not count them as
// two. Collapsing them is the honest reading.
func TestAnonymousHumansCollapseToOneIdentity(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		human("", Approve, head),
		human("", Approve, head))

	if got := c.Reviewed().Independent(); got != 1 {
		t.Fatalf("two anonymous approvals counted as %d, want 1", got)
	}
}

// The author reviewing their own work is not independent review.
func TestTheAuthorCannotApproveTheirOwnWork(t *testing.T) {
	const head = "abc123"
	author := provider.SessionRef{Provider: provider.Codex, ID: "thread-1"}
	c := reviewCandidate(head, author,
		model(author, Approve, head),
		model(provider.SessionRef{Provider: provider.Codex, ID: "thread-2"}, Approve, head))

	st := c.Reviewed()
	if got := st.Independent(); got != 1 {
		t.Fatalf("counted %d approvals; the author's own must not count", got)
	}
	if st.Approvals[0].Reviewer.Session == author {
		t.Fatal("the counted approval is the author's")
	}
}

// A model reviewer with no author to compare against cannot be SHOWN to
// be independent, so it is not counted -- and the state says why rather
// than dropping it silently.
//
// Every candidate captured from the CLI is in this position: ownership is
// taken by sessions, and nothing claimed the task.
func TestAModelApprovalIsNotIndependentWhenTheAuthorIsUnknown(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		model(provider.SessionRef{Provider: provider.Codex, ID: "thread-9"}, Approve, head))

	st := c.Reviewed()
	if got := st.Independent(); got != 0 {
		t.Fatalf("counted %d; cux cannot show a model is not the author it never recorded", got)
	}
	if st.UnprovenIndependence != 1 {
		t.Errorf("UnprovenIndependence = %d, want 1", st.UnprovenIndependence)
	}
}

// A human is provable without an author: a person is not a provider
// session, and an author is always a session or nothing.
func TestAHumanApprovalCountsWhenTheAuthorIsUnknown(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{}, human("bob", Approve, head))
	if got := c.Reviewed().Independent(); got != 1 {
		t.Fatalf("a human approval counted as %d, want 1", got)
	}
}

// Approvals remain bound to the exact commit.
func TestApprovalsDoNotSurviveTheHeadMoving(t *testing.T) {
	c := reviewCandidate("newhead", provider.SessionRef{},
		human("bob", Approve, "oldhead"),
		human("alice", Approve, "oldhead"))

	st := c.Reviewed()
	if got := st.Independent(); got != 0 {
		t.Fatalf("approvals of an earlier commit counted as %d, want 0", got)
	}
	if len(st.Stale) != 2 {
		t.Errorf("Stale = %d, want 2", len(st.Stale))
	}
}

// Blocking is unchanged: any fresh blocking review blocks, and
// de-duplication must not have quietly weakened that.
func TestBlockingIsUnaffectedByDeduplication(t *testing.T) {
	const head = "abc123"
	c := reviewCandidate(head, provider.SessionRef{},
		human("bob", Approve, head),
		human("bob", RequestChanges, head))

	st := c.Reviewed()
	if !st.Blocked() {
		t.Fatal("a fresh request-changes did not block")
	}
	if st.Independent() != 1 {
		t.Errorf("Independent = %d; bob's approval still stands as one", st.Independent())
	}
}
