package integrate

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/redact"
)

// Review: somebody looked at a specific commit and said what they think.
//
// # Bound to a SHA, never to a branch
//
// §4. A review of `feature/auth` is a review of whatever that name
// pointed at when somebody read it, and names move. So a Review carries
// the head it was of, and Candidate.Reviewed compares it -- a review of
// an earlier commit is shown and never counted.
//
// # A reviewer is not the author
//
// §15. Two calls to the same session are not independent review, and
// the only way to enforce that is to record who wrote the work and who
// read it. Both are provider.SessionRef, or a human.
//
// # Findings are structured and bounded
//
// §22. A reviewer's prose is asserted analysis, and a review record is
// not the place a transcript accumulates.

// Verdict is what a reviewer concluded.
type Verdict string

const (
	// Approve: no blocking issue found.
	//
	// NOT "merge this". §26: a reviewer says what they see; the
	// integration decision also weighs verification, drift, conflicts
	// and remote state, none of which a reviewer looked at.
	Approve Verdict = "approve"

	// RequestChanges: something must change before this is integrated.
	RequestChanges Verdict = "request-changes"

	// Reject: this should not be integrated at all.
	Reject Verdict = "reject"

	// Comment: findings, no verdict. A reviewer who is not qualified to
	// approve can still say something useful.
	Comment Verdict = "comment"
)

var Verdicts = []Verdict{Approve, RequestChanges, Reject, Comment}

func (v Verdict) Valid() bool {
	for _, x := range Verdicts {
		if v == x {
			return true
		}
	}
	return false
}

// Blocking reports whether this verdict stops integration.
func (v Verdict) Blocking() bool { return v == RequestChanges || v == Reject }

// ReviewerKind says what sort of reviewer this was.
//
// §16: a human review is first-class and must not be translated into a
// fake provider session. A model review is asserted analysis (§17).
type ReviewerKind string

const (
	ReviewerHuman ReviewerKind = "human"
	ReviewerModel ReviewerKind = "model"
	ReviewerCux   ReviewerKind = "cux"
)

// Reviewer is who looked.
type Reviewer struct {
	Kind ReviewerKind `json:"kind"`

	// Session identifies a model reviewer. Empty for a human, and that
	// emptiness is the point -- a person is not a session and inventing
	// one for them would make "reviewer != author" checkable by
	// accident rather than by meaning.
	Session provider.SessionRef `json:"session,omitempty"`

	// Name is a human's own identifier, when a human reviewed.
	Name string `json:"name,omitempty"`
}

// Identity is what makes two reviews the same reviewer.
//
// One identity is one approval, however many times it approves. Before
// V1 closure nothing compared reviewers at all: Reviewed appended every
// fresh approving review, so `cux review approve <c> --as bob` three
// times reported "3 independent approval(s)" and moved the candidate to
// ready. Three calls from bob are one person's opinion stated three
// times.
//
// A human with no name collapses to a single anonymous identity, which
// is the honest reading: cux cannot tell two unnamed people apart, so it
// must not count them as two.
func (r Reviewer) Identity() string {
	switch r.Kind {
	case ReviewerHuman:
		return "human:" + strings.ToLower(strings.TrimSpace(r.Name))
	case ReviewerCux:
		return "cux"
	}
	return "model:" + string(r.Session.Provider) + ":" + r.Session.ID
}

func (r Reviewer) Describe() string {
	switch r.Kind {
	case ReviewerHuman:
		if r.Name != "" {
			return r.Name
		}
		return "a person"
	case ReviewerCux:
		return "cux"
	}
	id := r.Session.ID
	if len(id) > 12 {
		id = id[:12]
	}
	if r.Session.Provider != provider.Unknown {
		return string(r.Session.Provider) + " " + id
	}
	return "a model"
}

// Severity ranks a finding.
type Severity string

const (
	SeverityBlocking Severity = "blocking"
	SeverityMajor    Severity = "major"
	SeverityMinor    Severity = "minor"
	SeverityNote     Severity = "note"
)

// Finding is one thing a reviewer noticed.
type Finding struct {
	Severity Severity `json:"severity"`

	// Path and Line locate it. Paths only -- a finding does not quote
	// the code, because the reviewer and the reader are looking at the
	// same commit and can both see it.
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`

	// Summary is one sentence.
	Summary string `json:"summary"`

	// Category is a short slug: correctness, security, tests.
	Category string `json:"category,omitempty"`

	// Checkable says the finding makes a claim cux could test itself.
	//
	// §17: a reviewer saying "TestFoo fails" is asserted analysis, and
	// cux can go and run TestFoo. Marking it lets a caller do that
	// instead of taking the claim on trust.
	Checkable bool `json:"checkable,omitempty"`
}

// Review is one reviewer's verdict on one commit.
type Review struct {
	CandidateID string `json:"candidateId"`

	// Head is the commit reviewed. The binding §4 requires.
	Head string `json:"head"`

	Reviewer Reviewer `json:"reviewer"`
	Verdict  Verdict  `json:"verdict"`

	// Summary is the reviewer's own account. Asserted.
	Summary string `json:"summary,omitempty"`

	Findings []Finding `json:"findings,omitempty"`

	// Scope says what the reviewer actually looked at, so an approval
	// of "the diff, without running anything" is not read as an
	// approval of the whole change.
	Scope string `json:"scope,omitempty"`

	At time.Time `json:"at"`
}

// Bounds.
const (
	MaxFindings      = 50
	MaxFindingText   = 500
	MaxReviewSummary = 2000
)

var (
	ErrNotIndependent = errors.New("integrate: a session cannot review its own work")
	ErrCredential     = errors.New("integrate: refusing to store a credential")
)

func (r Review) check(authorSession provider.SessionRef) error {
	if r.Head == "" {
		return errors.New("integrate: a review must name the commit it is of")
	}
	if !r.Verdict.Valid() {
		return fmt.Errorf("integrate: %q is not a verdict", string(r.Verdict))
	}
	switch r.Reviewer.Kind {
	case ReviewerHuman, ReviewerModel, ReviewerCux:
	default:
		return fmt.Errorf("integrate: %q is not a kind of reviewer", string(r.Reviewer.Kind))
	}
	if r.Reviewer.Kind == ReviewerModel && r.Reviewer.Session.ID == "" {
		return errors.New("integrate: a model review must name the session that made it, " +
			"or nothing can tell it apart from the author")
	}
	// The rule §15 exists for. Checked here rather than by the caller,
	// because a caller that forgot would produce a review that LOOKS
	// independent in every rendering.
	if r.Reviewer.Kind == ReviewerModel && authorSession.ID != "" &&
		r.Reviewer.Session == authorSession {
		return fmt.Errorf("%w: %s wrote this", ErrNotIndependent, r.Reviewer.Describe())
	}
	if n := len(r.Summary); n > MaxReviewSummary {
		return fmt.Errorf("%w: review summary is %d characters, limit %d", ErrTooLarge, n, MaxReviewSummary)
	}
	if n := len(r.Findings); n > MaxFindings {
		return fmt.Errorf("%w: %d findings, limit %d", ErrTooLarge, n, MaxFindings)
	}
	for _, f := range r.Findings {
		if n := len(f.Summary); n > MaxFindingText {
			return fmt.Errorf("%w: a finding is %d characters, limit %d", ErrTooLarge, n, MaxFindingText)
		}
	}
	// Same fail-closed screen as memory and tasks. A review is written
	// by a model reading source code, which is the single most likely
	// place for a credential to be quoted back.
	if found := redact.ScanJoin(r.Summary); found != "" {
		return fmt.Errorf("%w: the review summary looks like it contains %s", ErrCredential, found)
	}
	for _, f := range r.Findings {
		if found := redact.ScanJoin(f.Summary); found != "" {
			return fmt.Errorf("%w: a finding looks like it contains %s", ErrCredential, found)
		}
	}
	return nil
}

// ReviewState summarises what is known about a candidate's reviews.
type ReviewState struct {
	// Fresh are reviews of the candidate's current head.
	Fresh []Review

	// Stale are reviews of a different commit. Shown, never counted.
	Stale []Review

	// Approvals are fresh, independent, approving reviews -- at most one
	// per reviewer identity.
	Approvals []Review

	// Repeated is how many additional approvals were folded into
	// Approvals because they came from an identity that had already
	// approved. Reported so a reader can see that cux counted three
	// approvals from bob as one, rather than silently dropping two.
	Repeated int

	// UnprovenIndependence is set when a fresh approval could not be
	// shown to be independent, because the candidate records no author.
	// The approval is not counted.
	UnprovenIndependence int

	// Blocking are fresh reviews asking for changes or rejecting.
	Blocking []Review
}

// Independent reports how many independent approvals exist.
func (s ReviewState) Independent() int { return len(s.Approvals) }

// Blocked reports whether any fresh review blocks.
func (s ReviewState) Blocked() bool { return len(s.Blocking) > 0 }

// Reviewed summarises a candidate's reviews.
//
// Freshness by SHA, exactly as for verification: a review of an earlier
// commit is history, not an approval of this one.
func (c Candidate) Reviewed() ReviewState {
	var st ReviewState
	approved := map[string]bool{}
	for _, r := range c.Reviews {
		if r.Head != c.Facts.Head || r.Head == "" {
			st.Stale = append(st.Stale, r)
			continue
		}
		st.Fresh = append(st.Fresh, r)
		switch {
		case r.Verdict.Blocking():
			// Blocking is unchanged: any fresh blocking review blocks,
			// however many there are and whoever wrote them.
			st.Blocking = append(st.Blocking, r)
		case r.Verdict == Approve:
			switch {
			case !independentOf(r, c.Author):
				// The author reviewing their own work.
			case !provableIndependence(r, c.Author):
				st.UnprovenIndependence++
			case approved[r.Reviewer.Identity()]:
				st.Repeated++
			default:
				approved[r.Reviewer.Identity()] = true
				st.Approvals = append(st.Approvals, r)
			}
		}
	}
	sort.SliceStable(st.Fresh, func(i, j int) bool { return st.Fresh[i].At.Before(st.Fresh[j].At) })
	return st
}

// independentOf reports whether a review came from somebody other than
// the author.
//
// A human is always independent of a model author: a person reading a
// diff is exactly the review this is trying to guarantee. A model is
// independent only if it is a different session -- not a different
// account, not a different provider, a different SESSION, because the
// same session reviewing its own work is one conversation grading
// itself.
func independentOf(r Review, author provider.SessionRef) bool {
	if r.Reviewer.Kind != ReviewerModel {
		return true
	}
	return r.Reviewer.Session != author
}

// provableIndependence reports whether cux can SHOW that this reviewer is
// not the author, rather than merely failing to show that they are.
//
// A model reviewer needs an author to be compared against. When the
// candidate records none -- which is every candidate captured from the
// CLI, because ownership is taken by sessions and nothing claimed the
// task -- there is nothing to compare, and "independent" would be a
// label cux cannot justify. It is not counted, and ReviewState reports
// why.
//
// A human is provable without an author: a person is not a provider
// session, and Candidate.Author is always a session or nothing. That is
// the one case where absence of an author still permits the claim.
func provableIndependence(r Review, author provider.SessionRef) bool {
	if r.Reviewer.Kind != ReviewerModel {
		return true
	}
	return author.ID != ""
}

// Describe renders a review for a human.
func (r Review) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", r.Reviewer.Describe(), r.Verdict)
	if r.Scope != "" {
		fmt.Fprintf(&b, " (%s)", r.Scope)
	}
	if r.Summary != "" {
		fmt.Fprintf(&b, "\n  %s", r.Summary)
	}
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "\n  [%s] ", f.Severity)
		if f.Path != "" {
			fmt.Fprintf(&b, "%s", f.Path)
			if f.Line > 0 {
				fmt.Fprintf(&b, ":%d", f.Line)
			}
			b.WriteString(" — ")
		}
		b.WriteString(f.Summary)
		if f.Checkable {
			b.WriteString(" (checkable)")
		}
	}
	return b.String()
}
