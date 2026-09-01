package remote

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The capabilities an integration needs, and no more.
//
// Narrow on purpose. §58's Reviewer C asks whether cux can bypass
// protections, overwrite unknown remote state or leak credentials
// through remote operations -- and the smaller this surface is, the
// more answerable that question is. There is no "do arbitrary API call"
// here, and nothing returns a raw response body.
//
// Split into READS and WRITES because they are different risks and §50
// wants the adapter fakeable: a test that needs only reads can supply a
// Reader and be structurally incapable of mutating anything.

// Reader is everything cux can learn without changing the remote.
type Reader interface {
	// Repository describes the repository.
	Repository(ctx context.Context, slug string) (Repo, error)

	// Branch reads one branch. A branch that does not exist is a
	// BranchRef with no SHA and a nil error -- absence is an answer.
	Branch(ctx context.Context, slug, name string) (BranchRef, error)

	// PullRequestFor finds an open pull request for a head branch.
	// Absence is a nil PullRequest and a nil error.
	PullRequestFor(ctx context.Context, slug, headRef string) (*PullRequest, error)

	// PullRequest reads one by number.
	PullRequest(ctx context.Context, slug string, number int) (PullRequest, error)

	// ChecksFor reads the checks for one exact commit.
	ChecksFor(ctx context.Context, slug, sha string) (Checks, error)
}

// Writer is everything that changes the remote.
//
// Three methods, one per boundary. §-core: push, propose and merge are
// not bundled, because they have different preconditions and different
// failure semantics -- and because each needs its own approval.
type Writer interface {
	// PushBranch publishes a commit to a branch.
	PushBranch(ctx context.Context, p PushRequest) (BranchRef, error)

	// CreatePullRequest opens a proposal.
	CreatePullRequest(ctx context.Context, p PRRequest) (PullRequest, error)

	// Merge combines a pull request into its base.
	Merge(ctx context.Context, m MergeRequest) (PullRequest, error)
}

// PushRequest is one branch publication.
type PushRequest struct {
	Slug string

	// Dir is a local checkout that HAS the commit.
	Dir string

	// Branch is the remote branch to write.
	Branch string

	// SHA is the exact commit to publish. Not "HEAD", not a branch
	// name: the caller has already decided which commit this is about
	// and passing a symbolic name would let it move in between.
	SHA string

	// ExpectedOld is the remote SHA the caller believes the branch has.
	//
	// Empty means the caller believes the branch DOES NOT EXIST, and
	// the push is create-only. That is the default and the safe one
	// (§4): a branch that turned up unexpectedly is a stop, not
	// something to write over.
	ExpectedOld string

	// Protected are branch names that must never be pushed to.
	//
	// Carried on the request rather than read from config inside,
	// because §5 is a hard rule and a rule enforced where the decision
	// is made is one a caller can forget. See guardPush.
	Protected []string
}

// PRRequest is one proposal.
type PRRequest struct {
	Slug    string
	Title   string
	Body    string
	HeadRef string
	BaseRef string
	Draft   bool
}

// MergeRequest is one merge.
type MergeRequest struct {
	Slug   string
	Number int
	Method MergeMethod

	// ExpectedHead is the commit the caller approved.
	//
	// Passed so the adapter can require the remote to agree at the
	// moment of merging. Without it, everything cux checked describes a
	// commit that may have been replaced while the user was reading the
	// preview.
	ExpectedHead string

	// DeleteBranch asks the remote to remove the head branch.
	//
	// Only meaningful for a branch cux created. §40: cux does not
	// delete branches it does not own, and the caller decides.
	DeleteBranch bool
}

// How long verification waits for a just-created ref to become visible.
//
// Small and bounded: this covers propagation, not a broken push. If the
// branch is not there after this, cux says so rather than waiting.
var (
	pushVerifyAttempts = 5
	pushVerifyDelay    = 400 * time.Millisecond
)

// DefaultProtected are the branch names cux refuses to push to when a
// caller does not say otherwise.
//
// # Why this is cux's job
//
// The 16A audit found that branch protection is unreadable on this
// repository -- the API returns 403 on a private repository on this
// plan -- and the authenticated user is ADMIN. Nothing on the remote
// would refuse a push to main, or a force-push over it.
//
// So the rule cannot lean on the remote enforcing it. This list, and
// guardPush below, are the enforcement.
var DefaultProtected = []string{"main", "master", "trunk", "release", "production"}

// ErrProtectedTarget means a push aimed at a branch cux will not write.
var ErrProtectedTarget = errors.New("remote: refusing to push to a protected branch")

// guardPush refuses a request that must not be attempted.
//
// Called by every Writer implementation before anything leaves the
// process, and by the caller before it asks for approval -- so a
// preview cannot show a push that would then be refused.
func guardPush(p PushRequest) error {
	if p.Slug == "" || p.Branch == "" || p.SHA == "" {
		return errors.New("remote: a push needs a repository, a branch and an exact commit")
	}
	if len(p.SHA) < 7 || strings.ContainsAny(p.SHA, "/ \t") {
		// A branch name where a commit belongs is the mistake that
		// makes every downstream SHA comparison meaningless.
		return fmt.Errorf("remote: %q is not a commit; a push must name the exact "+
			"commit being published, never a branch", p.SHA)
	}
	protected := p.Protected
	if protected == nil {
		protected = DefaultProtected
	}
	for _, b := range protected {
		if strings.EqualFold(strings.TrimSpace(b), p.Branch) {
			return fmt.Errorf("%w: %s. A candidate goes to its own branch and reaches "+
				"the target through a pull request", ErrProtectedTarget, p.Branch)
		}
	}
	return nil
}

// GuardPush is guardPush, exported so a caller can refuse before it
// asks a human to approve something that cannot happen.
func GuardPush(p PushRequest) error { return guardPush(p) }

// PushOutcome is what a push did, after verification.
type PushOutcome struct {
	Branch BranchRef

	// Created says the branch did not exist before.
	Created bool

	// Verified says cux read the ref back and it matches.
	//
	// §8: an exit code is not evidence. A push that reported success
	// and left the branch elsewhere is exactly the case this field
	// exists to make visible, and Push refuses to return without it.
	Verified bool

	At time.Time
}

// Push publishes a commit and then proves it landed.
//
// # Why this is a function and not just the Writer method
//
// Because the sequence is the safety property. Read the branch, decide
// create-or-update, refuse anything unexpected, push, then READ IT BACK
// and compare. A Writer implementation could skip the last step and
// nothing in its signature would say so.
func Push(ctx context.Context, r Reader, w Writer, p PushRequest) (PushOutcome, error) {
	if err := guardPush(p); err != nil {
		return PushOutcome{}, err
	}
	before, err := r.Branch(ctx, p.Slug, p.Branch)
	if err != nil {
		return PushOutcome{}, fmt.Errorf("reading %s before pushing: %w", p.Branch, err)
	}

	switch {
	case before.Exists() && before.SHA == p.SHA:
		// Already exactly what we would push. Checked FIRST, before
		// the create-only refusal, because otherwise retrying after a
		// partial failure is impossible: the branch is there, cux did
		// not record creating it, and the only safe-looking answer
		// would be to refuse forever.
		//
		// Safe because the content is identical -- there is nothing to
		// overwrite and nothing to lose.
		return PushOutcome{Branch: before, Created: false, Verified: true, At: time.Now().UTC()}, nil
	case !before.Exists() && p.ExpectedOld != "":
		return PushOutcome{}, fmt.Errorf("%w: %s expected the branch at %s but it does "+
			"not exist", ErrMoved, p.Branch, short(p.ExpectedOld))
	case before.Exists() && p.ExpectedOld == "":
		// The create-only path met a branch that is already there.
		// Somebody else's, or a leftover; either way cux does not own
		// it and will not write over it.
		return PushOutcome{}, fmt.Errorf("%w: %s already exists at %s and cux did not "+
			"create it. Choose another branch, or say which commit you expect it to have",
			ErrMoved, p.Branch, short(before.SHA))
	case before.Exists() && before.SHA != p.ExpectedOld:
		return PushOutcome{}, fmt.Errorf("%w: %s is at %s, not the %s you expected. "+
			"Somebody pushed since you looked", ErrMoved, p.Branch,
			short(before.SHA), short(p.ExpectedOld))
	}

	pushed, err := w.PushBranch(ctx, p)
	if err != nil {
		return PushOutcome{}, err
	}

	// The verification. Read it back from the remote rather than
	// trusting what the push reported.
	//
	// # Why absence is retried and a mismatch is not
	//
	// The first live push landed correctly and cux reported failure:
	// the ref API returned nothing for a branch that git had just
	// created, and answered correctly a second later. GitHub's ref
	// endpoint is eventually consistent immediately after a push.
	//
	// So the two cases are separated. A ref holding a DIFFERENT commit
	// is a hard stop -- that is the property this check exists for, and
	// retrying it would only give a race more chances to look fine. A
	// ref that is not visible YET is a propagation delay, and is
	// retried a few times before being believed.
	//
	// Getting this backwards in either direction is bad: retrying a
	// mismatch would paper over the exact failure being guarded, and
	// not retrying absence makes every correct push report a failure.
	var after BranchRef
	for attempt := 0; ; attempt++ {
		after, err = r.Branch(ctx, p.Slug, p.Branch)
		if err != nil {
			return PushOutcome{}, fmt.Errorf("the push reported success but %s could not "+
				"be read back, so cux cannot say what is there: %w", p.Branch, err)
		}
		if after.Exists() || attempt >= pushVerifyAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return PushOutcome{}, ctx.Err()
		case <-time.After(pushVerifyDelay):
		}
	}
	if !after.Exists() {
		return PushOutcome{}, fmt.Errorf("%w: pushed %s to %s but the remote still does "+
			"not report the branch. Integration stops here",
			ErrMoved, short(p.SHA), p.Branch)
	}
	if after.SHA != p.SHA {
		return PushOutcome{}, fmt.Errorf("%w: pushed %s to %s but the remote now has %s. "+
			"Integration stops here", ErrMoved, short(p.SHA), p.Branch, short(after.SHA))
	}
	_ = pushed
	return PushOutcome{
		Branch: after, Created: !before.Exists(), Verified: true, At: time.Now().UTC(),
	}, nil
}
