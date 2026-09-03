package integrate

import (
	"fmt"
	"strings"
	"time"
)

// Is this safe to propose?
//
// # Why a reviewer's approval is not the answer
//
// §26. "Approve" means *I see no blocking issue in this diff*. It does
// not mean *merge now*, and it cannot: the reviewer did not look at
// whether the tests pass, whether the target moved under them, whether
// the branch still merges, or whether the remote is proposing the same
// commit they read.
//
// So the decision is assembled from every piece of evidence separately,
// and every missing piece is a named reason rather than a false.
//
// # Why it produces reasons and not a boolean
//
// §51. "status = false" tells a user nothing they can act on. Each
// blocker here says what is missing and, where cux knows, what to do.

// Policy is what this project requires before proposing.
//
// Data, not code: §11 and §38 both say cux must work for repositories
// that are not this one, and a hardcoded rule set makes that false.
type Policy struct {
	// Checks are the commands that must or may run.
	Checks []Check `json:"checks"`

	// Approvals is how many independent approving reviews are needed.
	//
	// One is the sensible floor for autonomous work. §25 warns against
	// hardcoding two, so it is a number.
	Approvals int `json:"approvals"`

	// RequireHumanReview demands that at least one approval come from a
	// person, for changes a model should not sign off alone.
	RequireHumanReview bool `json:"requireHumanReview,omitempty"`

	// ProtectedPaths are prefixes that raise the bar (§47).
	//
	// A path list, not a classifier. §46 is explicit that a simple
	// policy is enough, and a hidden AI judgement about what counts as
	// security-sensitive would be the opposite of inspectable.
	ProtectedPaths []string `json:"protectedPaths,omitempty"`

	// ProtectedApprovals is how many approvals a protected change needs.
	ProtectedApprovals int `json:"protectedApprovals,omitempty"`

	// RequireCleanWorktree refuses a candidate captured from a dirty
	// tree. §6's conservative default.
	RequireCleanWorktree bool `json:"requireCleanWorktree"`

	// RequireRemoteCI demands the remote's own checks, in addition to
	// local verification. §36: they answer different questions.
	RequireRemoteCI bool `json:"requireRemoteCI,omitempty"`
}

// DefaultPolicy is the conservative one.
//
// No checks: this package does not know what a repository builds with,
// and inventing `go test ./...` for a Python project would be worse
// than requiring the user to say. Everything else defaults to the
// cautious answer.
func DefaultPolicy() Policy {
	return Policy{
		Approvals:            1,
		RequireCleanWorktree: true,
	}
}

// Decision is whether a candidate may be proposed, and why.
type Decision struct {
	CandidateID string    `json:"candidateId"`
	Head        string    `json:"head"`
	Target      string    `json:"target"`
	At          time.Time `json:"at"`

	// Ready is the answer. False is never the whole answer -- see
	// Blockers.
	Ready bool `json:"ready"`

	// Blockers are the reasons, in the order they were found.
	Blockers []Blocker `json:"blockers,omitempty"`

	// Evidence records what was weighed, so a decision can be argued
	// with rather than merely disbelieved.
	Verification VerificationState `json:"-"`
	Reviews      ReviewState       `json:"-"`
	Drift        DriftReport       `json:"drift"`

	// Protected says the change touched a protected path.
	Protected bool     `json:"protected,omitempty"`
	Touched   []string `json:"touchedProtected,omitempty"`
}

// Blocker is one reason a candidate is not ready.
type Blocker struct {
	Kind   BlockerKind `json:"kind"`
	Detail string      `json:"detail"`
}

type BlockerKind string

const (
	BlockCandidate    BlockerKind = "candidate"
	BlockDirty        BlockerKind = "dirty-worktree"
	BlockVerification BlockerKind = "verification"
	BlockReview       BlockerKind = "review"
	BlockDrift        BlockerKind = "drift"
	BlockConflict     BlockerKind = "conflict"
	BlockRemote       BlockerKind = "remote"
	BlockCI           BlockerKind = "ci"
	BlockStage        BlockerKind = "stage"
)

// Decide weighs everything and says whether the candidate may be
// proposed.
//
// Reads only. It does not change the candidate's stage, because
// deciding and recording are different acts and a function that did
// both would make "cux checked" and "cux advanced it" the same event.
func Decide(c Candidate, p Policy, drift DriftReport) Decision {
	d := Decision{
		CandidateID: c.ID, Head: c.Facts.Head, Target: c.Facts.Target,
		At: time.Now().UTC(), Drift: drift,
	}
	add := func(k BlockerKind, format string, args ...any) {
		d.Blockers = append(d.Blockers, Blocker{Kind: k, Detail: fmt.Sprintf(format, args...)})
	}

	// The candidate itself has to be trustworthy before anything
	// attached to it means anything.
	if !c.Matches() {
		add(BlockCandidate, "the candidate record does not match its own git facts; "+
			"it was edited after capture, so every review of it was of different work")
		d.Ready = false
		return d
	}
	if !c.Facts.Complete() {
		add(BlockCandidate, "there is no commit and no target to integrate")
	}
	if c.Stage.Closed() {
		add(BlockStage, "the candidate is %s", c.Stage.Describe())
	}
	if p.RequireCleanWorktree && c.Facts.Dirty {
		add(BlockDirty, "the work was captured from a worktree with %d uncommitted "+
			"change(s); commit them so the proposal is reproducible", len(c.Facts.DirtyPaths))
	}

	// Verification, bound to this exact commit.
	d.Verification = c.Verified(p.Checks)
	for _, name := range d.Verification.MissingRequired {
		add(BlockVerification, "required check %q has not run against %s", name, short(c.Facts.Head))
	}
	for _, name := range d.Verification.FailedRequired {
		add(BlockVerification, "required check %q failed", name)
	}

	// Review, bound to this exact commit.
	d.Reviews = c.Reviewed()
	for _, r := range d.Reviews.Blocking {
		add(BlockReview, "%s: %s", r.Reviewer.Describe(), r.Verdict)
	}
	need := p.Approvals
	d.Protected, d.Touched = protectedTouch(c, p)
	if d.Protected && p.ProtectedApprovals > need {
		need = p.ProtectedApprovals
	}
	if got := d.Reviews.Independent(); got < need {
		what := "independent approval"
		if need > 1 {
			what = fmt.Sprintf("%d independent approvals", need)
		}
		detail := fmt.Sprintf("%d of %s so far, against %s", got, what, short(c.Facts.Head))
		if d.Protected {
			detail += fmt.Sprintf(" (protected paths: %s)", strings.Join(d.Touched, ", "))
		}
		add(BlockReview, "%s", detail)
	}
	if p.RequireHumanReview && !hasHumanApproval(d.Reviews) {
		add(BlockReview, "this change needs a person to approve it, not only a model")
	}

	// Drift and conflicts.
	switch drift.Drift {
	case DriftConflict:
		add(BlockConflict, "the candidate no longer merges into %s cleanly", c.Facts.Target)
	case DriftUnknown:
		add(BlockDrift, "cux cannot tell whether %s has moved since capture", c.Facts.Target)
	case DriftAhead:
		// Ahead alone does not block. It blocks when the target has
		// changed files this candidate also changed, because then the
		// reviewed diff is not the diff that would land.
		if len(drift.OverlappingPaths) > 0 {
			add(BlockDrift, "%s has changed %d file(s) this candidate also changes "+
				"(%s); the review was of a different diff",
				c.Facts.Target, len(drift.OverlappingPaths),
				strings.Join(bound(drift.OverlappingPaths, 5), ", "))
		}
	}

	// Remote, when there is one.
	if c.Remote != nil && c.Remote.Stage != RemoteNone {
		if !c.Remote.HeadMatches(c.Facts.Head) {
			add(BlockRemote, "the pull request proposes %s but the reviewed candidate "+
				"is %s", short(c.Remote.HeadSHA), short(c.Facts.Head))
		}
		if p.RequireRemoteCI {
			switch {
			case !c.Remote.CIFreshFor(c.Facts.Head):
				add(BlockCI, "the remote's checks are for %s, not %s",
					short(c.Remote.CISHA), short(c.Facts.Head))
			case c.Remote.CI == CIFailed:
				add(BlockCI, "the remote's checks failed")
			case c.Remote.CI != CIPassed:
				add(BlockCI, "the remote's checks are %s", c.Remote.CI)
			}
		}
	} else if p.RequireRemoteCI {
		add(BlockCI, "the remote's checks are required and there is no pull request yet")
	}

	d.Ready = len(d.Blockers) == 0
	return d
}

func hasHumanApproval(s ReviewState) bool {
	for _, r := range s.Approvals {
		if r.Reviewer.Kind == ReviewerHuman {
			return true
		}
	}
	return false
}

// protectedTouch reports whether a candidate changes a protected path.
func protectedTouch(c Candidate, p Policy) (bool, []string) {
	if len(p.ProtectedPaths) == 0 {
		return false, nil
	}
	var hit []string
	for _, f := range c.Facts.ChangedFiles {
		for _, prefix := range p.ProtectedPaths {
			if strings.HasPrefix(f, prefix) {
				hit = append(hit, f)
				break
			}
		}
	}
	return len(hit) > 0, sortedCopy(hit)
}

// reviewCaveat says why the approval count is not simply the number of
// approving reviews.
//
// Silence here would be the bug the count already had: three approvals
// from one reviewer used to read as three independent approvals, and a
// reader had no way to tell.
func reviewCaveat(s ReviewState) string {
	var parts []string
	if s.Repeated == 1 {
		parts = append(parts, "1 repeat approval from a reviewer who had already approved")
	} else if s.Repeated > 1 {
		parts = append(parts, fmt.Sprintf("%d repeat approvals from reviewers who had already approved", s.Repeated))
	}
	if s.UnprovenIndependence > 0 {
		parts = append(parts, fmt.Sprintf("%d approval(s) whose independence cux cannot show, "+
			"because this candidate records no author", s.UnprovenIndependence))
	}
	if len(parts) == 0 {
		return ""
	}
	return " — not counting " + strings.Join(parts, ", and ")
}

// Describe renders a decision the way §51 asks for: not "false".
func (d Decision) Describe() string {
	var b strings.Builder
	if d.Ready {
		fmt.Fprintf(&b, "%s is ready to propose into %s\n", short(d.Head), d.Target)
		fmt.Fprintf(&b, "  checks   %d passed against this commit\n", d.Verification.Passed())
		fmt.Fprintf(&b, "  reviews  %d independent approval(s)%s\n",
			d.Reviews.Independent(), reviewCaveat(d.Reviews))
		fmt.Fprintf(&b, "  target   %s\n", d.Drift.Describe())
		b.WriteString("\nReady to PROPOSE. Nothing has been pushed or merged.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%s is not ready to propose into %s\n\n", short(d.Head), d.Target)
	for _, x := range d.Blockers {
		fmt.Fprintf(&b, "  ✗ %s\n", x.Detail)
	}
	if c := reviewCaveat(d.Reviews); c != "" {
		fmt.Fprintf(&b, "\n  Approvals%s\n", c)
	}
	if n := len(d.Verification.Stale); n > 0 {
		fmt.Fprintf(&b, "\n  %d check result(s) are from an earlier commit and do not count.\n", n)
	}
	if n := len(d.Reviews.Stale); n > 0 {
		fmt.Fprintf(&b, "  %d review(s) are of an earlier commit and do not count.\n", n)
	}
	return b.String()
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	if sha == "" {
		return "(none)"
	}
	return sha
}
