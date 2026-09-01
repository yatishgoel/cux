// Package remote is cux's view of a code-hosting remote: branches,
// pull requests, checks and merges.
//
// # What it is not
//
// Not the core domain. A repository with no remote still has
// candidates, verification, review and an integration decision --
// everything in internal/integrate works without any of this, and
// §54 keeps that true by putting the vocabulary here and nowhere else.
//
// Not a provider concern either. §53: GitHub is not an AI provider, and
// nothing in internal/providers, codexruntime or the Claude wrapper
// knows this package exists.
//
// Not a GitHub client. The types below are what an INTEGRATION needs to
// know; the GitHub-shaped part is one adapter behind them.
//
// # Everything here is about one exact commit
//
// The invariant the whole phase turns on:
//
//	the SHA reviewed
//	  = the SHA pushed
//	  = the PR head
//	  = the SHA whose CI passed
//	  = the SHA approved for merge
//
// A branch name appears in these types only as a location. It is never
// an identity, because a name can point somewhere else a second later
// and every guarantee attached to it would follow.
package remote

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Repo names a repository on a remote.
type Repo struct {
	// Host is the remote's host, for a human. "github.com".
	Host string `json:"host,omitempty"`

	// Owner and Name identify it.
	Owner string `json:"owner"`
	Name  string `json:"name"`

	// DefaultBranch is what it merges into by default.
	DefaultBranch string `json:"defaultBranch,omitempty"`

	// Squash, MergeCommit and Rebase say which methods the remote
	// permits. Recorded rather than assumed: §30 warns against
	// universalising this project's squash convention.
	Squash      bool `json:"squash"`
	MergeCommit bool `json:"mergeCommit"`
	Rebase      bool `json:"rebase"`

	// DeleteBranchOnMerge says the remote removes the head branch
	// itself. When true, cux does not need to and must not.
	DeleteBranchOnMerge bool `json:"deleteBranchOnMerge"`

	// Private and Fork are context for a human reading a preview.
	Private bool `json:"private"`
	Fork    bool `json:"fork"`
}

func (r Repo) Slug() string { return r.Owner + "/" + r.Name }

// BranchRef is a branch and the commit it points at, at a moment.
//
// Both, always. A branch name on its own is a question, not an answer:
// "does origin/feature match what I reviewed" cannot be asked without
// the SHA, and every remote-safety property here is that question.
type BranchRef struct {
	Name string `json:"name"`

	// SHA is where it pointed when this was read. Empty means the
	// branch does not exist -- which is a normal and useful answer,
	// distinct from an error.
	SHA string `json:"sha,omitempty"`

	ReadAt time.Time `json:"readAt"`
}

// Exists reports whether the branch was there.
func (b BranchRef) Exists() bool { return b.SHA != "" }

// PullRequest is a proposal on the remote.
type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`

	// HeadSHA is the commit the REMOTE believes is being proposed.
	//
	// The single most important field in this package. Everything cux
	// verified and everybody who reviewed did so against a specific
	// commit; if a push moved the branch afterwards, this is what says
	// so.
	HeadSHA string `json:"headSha"`

	// HeadRef and BaseRef are names, for a human and for creating the
	// thing. Never identity.
	HeadRef string `json:"headRef"`
	BaseRef string `json:"baseRef"`

	// BaseSHA is where the base pointed when this was read.
	BaseSHA string `json:"baseSha,omitempty"`

	State PRState `json:"state"`
	Draft bool    `json:"draft,omitempty"`

	// Merged and MergeCommitSHA describe the outcome.
	//
	// MergeCommitSHA is what actually landed. For a squash it is NOT
	// the head -- observed on this repository, where PR #162's head was
	// aa331fb and main became 3024104. §33: verifying a squash by SHA
	// equality would fail every time.
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"mergeCommitSha,omitempty"`

	// Mergeable is the remote's own assessment. nil means it did not
	// say, which happens while GitHub is still computing it -- and is
	// not the same as "no".
	Mergeable *bool `json:"mergeable,omitempty"`

	ReadAt time.Time `json:"readAt"`
}

// PRState is where a pull request is.
type PRState string

const (
	PRUnknown PRState = ""
	PROpen    PRState = "open"
	PRClosed  PRState = "closed"
	PRMerged  PRState = "merged"
)

// Open reports whether the PR can still be merged.
func (s PRState) Open() bool { return s == PROpen }

// CheckConclusion is how one check ended.
type CheckConclusion string

const (
	// CheckPending: started or queued, no verdict yet. NOT a failure,
	// and NOT merge-ready (§20).
	CheckPending CheckConclusion = "pending"

	CheckSuccess   CheckConclusion = "success"
	CheckFailure   CheckConclusion = "failure"
	CheckCancelled CheckConclusion = "cancelled"
	CheckSkipped   CheckConclusion = "skipped"
	CheckNeutral   CheckConclusion = "neutral"
)

// Blocking reports whether this conclusion should stop a merge.
//
// Cancelled counts. A cancelled check did not pass, and treating it as
// neutral is how a merge proceeds on a run somebody stopped.
func (c CheckConclusion) Blocking() bool {
	return c == CheckFailure || c == CheckCancelled
}

// Check is one CI check against one commit.
type Check struct {
	Name string `json:"name"`

	// SHA is the commit this check ran against.
	//
	// Carried on every check, because that is what makes "CI passed
	// yesterday" detectable rather than plausible.
	SHA string `json:"sha"`

	Conclusion CheckConclusion `json:"conclusion"`

	// App is what produced it -- "github-actions". For a human reading
	// a preview, and for telling apart two checks with one name.
	App string `json:"app,omitempty"`

	// URL points at the run, so a failure can be investigated without
	// cux storing logs (§21).
	URL string `json:"url,omitempty"`

	CompletedAt time.Time `json:"completedAt,omitempty"`
}

// Checks is what the remote reports for one commit.
type Checks struct {
	// SHA is the commit these are about.
	SHA string `json:"sha"`

	Runs []Check `json:"runs,omitempty"`

	// Required names the checks branch protection demands, when cux
	// could read them.
	Required []string `json:"required,omitempty"`

	// RequirementsKnown says whether Required is an answer.
	//
	// FALSE is the normal case on this repository: the protection and
	// ruleset endpoints return 403 on a private repository on this
	// plan, so cux cannot know what is required.
	//
	// §19: unknown must not be read as "nothing is required", because
	// then whatever checks happen to be green would satisfy a
	// requirement nobody verified. The zero value is false, which is
	// the conservative one.
	RequirementsKnown bool `json:"requirementsKnown"`

	ReadAt time.Time `json:"readAt"`
}

// Pending reports whether anything has not finished.
func (c Checks) Pending() bool {
	for _, r := range c.Runs {
		if r.Conclusion == CheckPending {
			return true
		}
	}
	return false
}

// Failed returns the checks that ended badly.
func (c Checks) Failed() []Check {
	var out []Check
	for _, r := range c.Runs {
		if r.Conclusion.Blocking() {
			out = append(out, r)
		}
	}
	return out
}

// Names returns every check's name, sorted.
func (c Checks) Names() []string {
	out := make([]string, 0, len(c.Runs))
	for _, r := range c.Runs {
		out = append(out, r.Name)
	}
	sort.Strings(out)
	return out
}

// FreshFor reports whether these checks are about a given commit.
//
// Every consumer must call this. A Checks whose SHA differs describes
// different code, and the whole of §17 is that comparison.
//
// # Why the runs are checked too
//
// Checks.SHA is set by an adapter from the commit it ASKED about, so on
// its own it says "I requested this", not "these results are about
// this". A test that built a Checks whose container SHA was right and
// whose runs were all about another commit found it reporting itself
// fresh -- and while the GitHub adapter cannot produce that today, a
// future one, a cached result or a hand-built fixture can.
//
// So every run that names a commit must name the same one. A run with
// no SHA is not evidence against, because some sources do not report
// it; a run naming a DIFFERENT commit is.
func (c Checks) FreshFor(sha string) bool {
	if sha == "" || c.SHA != sha {
		return false
	}
	for _, r := range c.Runs {
		if r.SHA != "" && r.SHA != sha {
			return false
		}
	}
	return true
}

// Describe renders check state for a human.
func (c Checks) Describe() string {
	if len(c.Runs) == 0 {
		return "no checks reported for " + short(c.SHA)
	}
	var pass, fail, pend int
	for _, r := range c.Runs {
		switch {
		case r.Conclusion == CheckPending:
			pend++
		case r.Conclusion.Blocking():
			fail++
		default:
			pass++
		}
	}
	s := fmt.Sprintf("%d passed, %d failed, %d pending against %s", pass, fail, pend, short(c.SHA))
	if !c.RequirementsKnown {
		s += " (which of these are REQUIRED is unknown)"
	}
	return s
}

// MergeMethod is how a pull request is combined into its base.
type MergeMethod string

const (
	Squash      MergeMethod = "squash"
	MergeCommit MergeMethod = "merge"
	Rebase      MergeMethod = "rebase"
)

func (m MergeMethod) Valid() bool {
	return m == Squash || m == MergeCommit || m == Rebase
}

// PreservesHeadSHA reports whether the merged commit is the head.
//
// Only a merge commit keeps it reachable as its own object; squash and
// rebase both produce new commits. A caller that verified integration
// by SHA equality would be right for one method and wrong for two.
func (m MergeMethod) PreservesHeadSHA() bool { return m == MergeCommit }

// Errors, classified.
//
// §41: "GitHub failed" is not a diagnosis. A caller responds
// differently to being unauthenticated, being forbidden, being rate
// limited, and the remote having moved -- and only the last is
// something cux might retry differently.
var (
	ErrAuth        = errors.New("remote: not authenticated")
	ErrPermission  = errors.New("remote: not permitted")
	ErrNetwork     = errors.New("remote: could not reach the remote")
	ErrRateLimit   = errors.New("remote: rate limited")
	ErrProtected   = errors.New("remote: the branch is protected")
	ErrMoved       = errors.New("remote: the remote changed under us")
	ErrNotFound    = errors.New("remote: no such thing")
	ErrConflict    = errors.New("remote: the change conflicts")
	ErrUnsupported = errors.New("remote: this remote does not support that")
)

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	if sha == "" {
		return "(none)"
	}
	return sha
}

// trim is used by the adapter for tidying command output.
func trim(s string) string { return strings.TrimSpace(s) }
