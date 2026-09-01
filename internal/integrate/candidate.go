// Package integrate turns finished execution into something reviewable,
// and refuses to turn it into a merge.
//
// # The distinction the whole package exists to hold
//
//	TASK COMPLETE  ≠  CODE READY TO MERGE
//
// Phase 14 established that an agent may finish a task. This one
// establishes that finishing is the FIRST of four states, not the last:
//
//	execution → verification → review → integration
//
// They are separate because they fail separately. An agent can finish
// honestly while the tests fail, while the base has moved under it,
// while the branch conflicts, and while nobody has looked at the diff.
// Collapsing any two of them means one of those failures stops being
// visible.
//
// # Nothing here merges anything
//
// The package can say a candidate is ready. It cannot push, cannot
// merge, and cannot rebase to make a check pass -- §30, and the reason
// is that each of those produces a DIFFERENT commit from the one
// somebody reviewed.
package integrate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// Stage is where a candidate is on the way to being integrated.
//
// Deliberately few, and each one is a place work can STOP. A state that
// nothing can block at is a state that does not need to exist.
type Stage string

const (
	StageUnknown Stage = ""

	// StageCaptured: cux has read the git facts. Nothing has been
	// checked and nobody has looked.
	StageCaptured Stage = "captured"

	// StageVerified: every required check passed, at this exact SHA.
	StageVerified Stage = "verified"

	// StageReviewed: an approving review exists, at this exact SHA.
	StageReviewed Stage = "reviewed"

	// StageChangesRequested: a reviewer asked for changes. The
	// candidate stays exactly as it is -- a new one supersedes it.
	StageChangesRequested Stage = "changes-requested"

	// StageRejected: a reviewer refused it outright.
	StageRejected Stage = "rejected"

	// StageReady: verified, reviewed, no drift, no conflict. Ready to
	// be PROPOSED, which is not the same as merged.
	StageReady Stage = "ready"

	// StageProposed: a pull request exists for this exact SHA.
	StageProposed Stage = "proposed"

	// StageIntegrated: the target now contains this work, confirmed by
	// FETCHING it rather than by an API returning 200.
	StageIntegrated Stage = "integrated"

	// StageSuperseded: a later candidate for the same task replaced it.
	StageSuperseded Stage = "superseded"

	// StageAbandoned: nobody is pursuing it.
	StageAbandoned Stage = "abandoned"
)

var Stages = []Stage{StageCaptured, StageVerified, StageReviewed,
	StageChangesRequested, StageRejected, StageReady, StageProposed,
	StageIntegrated, StageSuperseded, StageAbandoned}

func (s Stage) Valid() bool {
	for _, v := range Stages {
		if s == v {
			return true
		}
	}
	return false
}

// Closed reports whether this candidate is finished with, one way or
// another.
func (s Stage) Closed() bool {
	return s == StageIntegrated || s == StageSuperseded || s == StageAbandoned || s == StageRejected
}

func (s Stage) Describe() string {
	switch s {
	case StageCaptured:
		return "captured, not yet checked"
	case StageVerified:
		return "checks passed"
	case StageReviewed:
		return "reviewed"
	case StageChangesRequested:
		return "changes requested"
	case StageRejected:
		return "rejected"
	case StageReady:
		return "ready to propose"
	case StageProposed:
		return "proposed"
	case StageIntegrated:
		return "integrated"
	case StageSuperseded:
		return "superseded by a later candidate"
	case StageAbandoned:
		return "abandoned"
	}
	return "unknown"
}

// GitFacts is what cux read from the repository.
//
// # Why the caller cannot supply this
//
// The Phase 15A audit found that task.Result's factual fields were
// whatever the caller passed, including a Verified boolean it could set
// itself. A session could report a HEAD it invented and every reader
// downstream -- including a UI that prints "verified by cux" -- would
// believe it.
//
// So this struct is produced by Capture and by nothing else. There is
// no exported constructor that takes these values, which is what makes
// "cux read this" a property of the type rather than a comment on it.
type GitFacts struct {
	// Base is the commit the work started from.
	Base string `json:"base"`

	// Head is the commit the work produced. The candidate's identity.
	Head string `json:"head"`

	// Target is the branch this is meant to be integrated into.
	Target string `json:"target"`

	// TargetAt is where the target was when this was captured. Drift is
	// measured against it.
	TargetAt string `json:"targetAt,omitempty"`

	// MergeBase is the common ancestor of Head and the target.
	MergeBase string `json:"mergeBase,omitempty"`

	// Branch is the branch Head was on, when it was on one. Recorded
	// for a human, and NEVER used as identity -- branches move, and
	// §4 exists because a review bound to a name would silently follow
	// it to a commit nobody read.
	Branch string `json:"branch,omitempty"`

	// Worktree is where the work happened.
	Worktree string `json:"worktree,omitempty"`

	// Dirty says the worktree had uncommitted changes at capture.
	Dirty bool `json:"dirty"`

	// DirtyPaths are the paths that were uncommitted. Paths only.
	DirtyPaths []string `json:"dirtyPaths,omitempty"`

	// ChangedFiles are the paths that differ between MergeBase and
	// Head. Paths only, never contents.
	ChangedFiles []string `json:"changedFiles,omitempty"`

	// Commits are the commits Head adds over the merge base.
	Commits []string `json:"commits,omitempty"`

	CapturedAt time.Time `json:"capturedAt"`
}

// Complete reports whether the facts are usable for integration.
//
// A candidate captured from a directory with no git, or with no commits
// yet, is a real record of what happened and is not something anybody
// can integrate.
func (g GitFacts) Complete() bool { return g.Head != "" && g.Target != "" }

// Candidate is one immutable proposal to integrate some work.
//
// # Immutable in the way that matters
//
// Its ID is derived from the git facts, so changing them changes the
// identity. Verification and review attach BY id, and therefore cannot
// survive the work changing underneath them -- §13 and §4 as a
// structural property rather than a rule somebody has to remember.
//
// What does change on a candidate is its stage and the evidence
// attached to it. What never changes is which commit it is about.
type Candidate struct {
	// ID is derived from the facts below. Not random: two captures of
	// the same work are the same candidate, and a capture of different
	// work cannot masquerade as an earlier review.
	ID string `json:"id"`

	Project work.ProjectKey `json:"project"`

	// TaskID is the task that produced this.
	//
	// One task may produce many candidates (§43) -- v1 rejected, v2
	// approved -- so this is a reference, not a key.
	TaskID string `json:"taskId"`

	// Generation counts candidates for this task, oldest first.
	Generation int `json:"generation"`

	// Supersedes is the candidate this one replaces, when it replaces
	// one. The rejected v1 stays exactly as it was.
	Supersedes string `json:"supersedes,omitempty"`

	// Author is the session that produced the work.
	//
	// Load-bearing: §15 requires a reviewer to be somebody else, and
	// "somebody else" is only checkable if this is recorded.
	Author provider.SessionRef `json:"author"`

	// Facts are what cux read. Never supplied by a caller.
	Facts GitFacts `json:"facts"`

	// Summary is the author's own account, and it is ASSERTED.
	//
	// Kept beside the facts and never merged with them, for the reason
	// Phase 12 established: a receiver that cannot tell them apart
	// trusts a model's recollection of a commit hash as much as git's.
	Summary string `json:"summary,omitempty"`

	Stage Stage `json:"stage"`

	// Verifications are the checks that have run against THIS SHA.
	Verifications []Verification `json:"verifications,omitempty"`

	// Reviews are the reviews of THIS SHA.
	Reviews []Review `json:"reviews,omitempty"`

	// Remote is the pull request's state, when there is one.
	Remote *RemoteState `json:"remote,omitempty"`

	// Events is a bounded audit trail.
	Events []Event `json:"events,omitempty"`

	// Version is the compare-and-swap generation, as for tasks.
	Version int `json:"version"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Bounds. Same argument as everywhere else in cux: these records are
// written by agents and outlive them.
const (
	MaxSummary       = 1000
	MaxChangedFiles  = 500
	MaxCommits       = 200
	MaxDirtyPaths    = 200
	MaxVerifications = 50
	MaxReviews       = 20
	MaxEvents        = 100
	MaxCandidates    = 500
)

var (
	ErrTooLarge  = errors.New("integrate: field exceeds its bound")
	ErrIncapable = errors.New("integrate: these git facts cannot support integration")
)

// computeID derives a candidate's identity from git facts.
//
// # Why not a random id
//
// Because identity has to answer "is this the same work?", and a random
// id answers "is this the same record?". Two captures of one commit are
// one candidate; a capture of a different commit must be a different
// one even if it is for the same task on the same branch. §4: the
// branch name is deliberately NOT in the hash, because a name that
// moved would otherwise carry a review with it.
func computeID(project work.ProjectKey, taskID string, f GitFacts) string {
	h := sha256.New()
	fmt.Fprintf(h, "candidate\x00%s\x00%s\x00%s\x00%s\x00%s\x00",
		project, taskID, f.Base, f.Head, f.Target)
	return "cand-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// Matches reports whether a candidate still has the identity its facts
// imply.
//
// The guard against a record edited after the fact: a candidate whose
// stored facts no longer hash to its id is one somebody changed, and
// every review attached to it was of something else.
func (c Candidate) Matches() bool {
	return c.ID == computeID(c.Project, c.TaskID, c.Facts)
}

func (c Candidate) check() error {
	if c.ID == "" {
		return errors.New("integrate: no id")
	}
	if c.TaskID == "" {
		return errors.New("integrate: a candidate must name the task that produced it")
	}
	if !c.Stage.Valid() {
		return fmt.Errorf("integrate: %q is not a stage", string(c.Stage))
	}
	if !c.Matches() {
		return fmt.Errorf("integrate: candidate %s does not match its own git facts; "+
			"it has been edited since capture and any review of it was of different work", c.ID)
	}
	if n := len(c.Summary); n > MaxSummary {
		return fmt.Errorf("%w: summary is %d characters, limit %d", ErrTooLarge, n, MaxSummary)
	}
	if n := len(c.Verifications); n > MaxVerifications {
		return fmt.Errorf("%w: %d verification runs, limit %d", ErrTooLarge, n, MaxVerifications)
	}
	if n := len(c.Reviews); n > MaxReviews {
		return fmt.Errorf("%w: %d reviews, limit %d", ErrTooLarge, n, MaxReviews)
	}
	return nil
}

// Event is one bounded audit record.
type Event struct {
	Kind EventKind           `json:"kind"`
	At   time.Time           `json:"at"`
	By   provider.SessionRef `json:"by,omitempty"`
	Note string              `json:"note,omitempty"`
}

type EventKind string

const (
	EventCaptured         EventKind = "captured"
	EventVerified         EventKind = "verified"
	EventVerificationFail EventKind = "verification-failed"
	EventReviewed         EventKind = "reviewed"
	EventChangesRequested EventKind = "changes-requested"
	EventRejected         EventKind = "rejected"
	EventReady            EventKind = "ready"
	EventProposed         EventKind = "proposed"
	EventIntegrated       EventKind = "integrated"
	EventSuperseded       EventKind = "superseded"
	EventAbandoned        EventKind = "abandoned"
	EventDrift            EventKind = "drift-detected"
)

func (c *Candidate) record(k EventKind, by provider.SessionRef, note string, at time.Time) {
	c.Events = append(c.Events, Event{Kind: k, At: at, By: by, Note: note})
	if len(c.Events) > MaxEvents {
		c.Events = c.Events[len(c.Events)-MaxEvents:]
	}
}

// bound trims a slice and reports whether it did.
func bound(in []string, max int) []string {
	if len(in) <= max {
		return in
	}
	return in[:max]
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func trim(s string) string { return strings.TrimSpace(s) }
