package integrate

import (
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/work"
)

// Has the ground moved since somebody looked?
//
// §8. A review of a candidate against yesterday's main is not a review
// of merging it into today's main. The reviewer read a diff that no
// longer describes what would land.
//
// This does not decide anything. It reports what changed, and the
// integration decision weighs it -- because "the target moved" is
// sometimes irrelevant (a docs commit) and sometimes total (a rewrite
// of the file under review), and cux cannot tell those apart.

// Drift is how far the target has moved.
type Drift string

const (
	// DriftNone: the target is exactly where it was.
	DriftNone Drift = "none"

	// DriftAhead: the target moved, and the candidate still merges
	// cleanly. Whether the REVIEW still applies is a policy question,
	// not a git one.
	DriftAhead Drift = "ahead"

	// DriftConflict: the candidate no longer merges cleanly.
	DriftConflict Drift = "conflict"

	// DriftUnknown: cux could not tell.
	//
	// A real answer, and the conservative one. A shallow clone, a
	// commit that has been garbage-collected, no git at all -- reporting
	// any of those as "none" would let a candidate look ready on the
	// strength of a failed lookup.
	DriftUnknown Drift = "unknown"
)

// Blocks reports whether this drift stops integration on its own.
func (d Drift) Blocks() bool { return d == DriftConflict || d == DriftUnknown }

func (d Drift) Describe() string {
	switch d {
	case DriftNone:
		return "the target has not moved"
	case DriftAhead:
		return "the target has moved ahead"
	case DriftConflict:
		return "the candidate conflicts with the target"
	case DriftUnknown:
		return "cux cannot tell whether the target has moved"
	}
	return "unknown"
}

// DriftReport is what changed under a candidate.
type DriftReport struct {
	Drift Drift `json:"drift"`

	// TargetWas and TargetNow are the target's commit then and now.
	TargetWas string `json:"targetWas,omitempty"`
	TargetNow string `json:"targetNow,omitempty"`

	// NewCommits is how many commits the target gained.
	NewCommits int `json:"newCommits,omitempty"`

	// OverlappingPaths are files this candidate changed that the target
	// has ALSO changed since. The ones that make a stale review
	// dangerous rather than merely old.
	OverlappingPaths []string `json:"overlappingPaths,omitempty"`

	At time.Time `json:"at"`
}

// Describe renders drift for a human, naming the files that matter.
func (r DriftReport) Describe() string {
	s := r.Drift.Describe()
	if r.NewCommits > 0 {
		s += fmt.Sprintf(" (%d new commit(s))", r.NewCommits)
	}
	if n := len(r.OverlappingPaths); n > 0 {
		s += fmt.Sprintf("; %d of the candidate's file(s) also changed on the target", n)
	}
	return s
}

// CheckDrift compares a candidate's captured target against the
// repository now.
//
// mergeable is supplied by the caller because testing it means creating
// a temporary worktree, which this function must not do: a pure
// comparison is testable without a repository, and the expensive part
// belongs behind its own call. nil means "not tested", which produces
// DriftUnknown rather than an assumption.
func CheckDrift(dir string, c Candidate, mergeable *bool) DriftReport {
	r := DriftReport{Drift: DriftUnknown, TargetWas: c.Facts.TargetAt, At: time.Now().UTC()}
	if c.Facts.Target == "" {
		return r
	}
	now := work.RevParse(dir, c.Facts.Target)
	if now == "" {
		// The target does not resolve here. Not "no drift" -- cux
		// cannot see the branch it would be merging into.
		return r
	}
	r.TargetNow = now
	if r.TargetWas == "" {
		// Nothing to compare against. The candidate was captured
		// without a target reading, so drift is unanswerable rather
		// than absent.
		return r
	}
	if now == r.TargetWas {
		r.Drift = DriftNone
		return r
	}
	if !work.HasCommit(dir, r.TargetWas) {
		// The old target is gone from this clone -- rebased away, or
		// never fetched. The comparison cannot be made.
		return r
	}
	r.NewCommits = len(work.CommitsBetween(dir, r.TargetWas, now))

	// The paths that matter: files this candidate touched that the
	// target has also touched since. A target that moved somewhere
	// else entirely is drift a reviewer can usually ignore.
	targetChanged := map[string]bool{}
	for _, p := range work.ChangedBetween(dir, r.TargetWas, now) {
		targetChanged[p] = true
	}
	for _, p := range c.Facts.ChangedFiles {
		if targetChanged[p] {
			r.OverlappingPaths = append(r.OverlappingPaths, p)
		}
	}
	r.OverlappingPaths = sortedCopy(r.OverlappingPaths)

	switch {
	case mergeable == nil:
		// Moved, and nobody tested whether it still merges. Ahead is
		// the honest floor: the conflict question was not asked.
		r.Drift = DriftAhead
	case *mergeable:
		r.Drift = DriftAhead
	default:
		r.Drift = DriftConflict
	}
	return r
}
