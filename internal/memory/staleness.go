package memory

import (
	"sort"
	"strings"
)

// Freshness is how much a reader should trust an entry right now.
//
// # Why this is derived and never stored
//
// Because it is a fact about the entry AND the repository as it is at
// this moment, and only one of those is in the file. A stored
// freshness would be correct when written and wrong by the next commit,
// with nothing to notice -- and an entry that says "current" while the
// code it describes has moved is exactly the failure §36 is about: a
// receiver told something is definitely true when it is not.
//
// Deriving it costs one git call and cannot go stale by construction.
type Freshness string

const (
	// FreshCurrent: nothing suggests this has stopped holding.
	FreshCurrent Freshness = "current"

	// FreshPossiblyStale: the code this was observed against has moved.
	//
	// POSSIBLY. cux does not know whether the change mattered, and
	// saying so is the honest answer -- §15 is explicit that confidence
	// cannot be perfectly inferred and that the uncertainty should be
	// surfaced rather than resolved by guessing.
	FreshPossiblyStale Freshness = "possibly-stale"

	// FreshSuperseded and FreshInvalidated mirror the entry's status,
	// so one call answers "should I act on this" completely.
	FreshSuperseded  Freshness = "superseded"
	FreshInvalidated Freshness = "invalidated"

	// FreshProposed: not project knowledge yet.
	FreshProposed Freshness = "proposed"

	// FreshOtherWorktree: observed somewhere else in this project.
	//
	// §54's other half. Decisions and constraints are shared across a
	// repository's worktrees because they are true of the project. An
	// anchored OBSERVATION is not: "TestFoo fails" was seen on one
	// branch, and whether it holds here is a question nobody asked.
	//
	// Its own status rather than folding into possibly-stale, because
	// the two mean different things to a reader. Possibly-stale says
	// the ground moved under a claim that was checked here.
	// Other-worktree says the claim was never checked here at all.
	FreshOtherWorktree Freshness = "other-worktree"
)

// Usable reports whether an entry at this freshness is something a
// session should act on without qualification.
func (f Freshness) Usable() bool { return f == FreshCurrent }

// RepoState is the repository as it is now, for judging staleness.
//
// Supplied by the caller rather than read here, so this package runs no
// commands and a test can describe any tree it likes without a fixture
// repository.
type RepoState struct {
	// Head is the current commit.
	Head string

	// Worktree is which checkout the reader is standing in, "" for the
	// main one. An anchored observation made in a different one is
	// reported as FreshOtherWorktree rather than judged.
	Worktree string

	// ChangedSince reports which of the given paths have changed
	// between an anchor's commit and now.
	//
	// A function rather than a set, because the answer depends on the
	// anchor: two entries anchored at different commits get different
	// answers about the same file, and a precomputed set could only be
	// right for one of them.
	//
	// Nil means the question cannot be answered -- no git, or a commit
	// that is not in this repository -- and an entry is then left
	// FreshCurrent rather than being marked stale on the strength of a
	// failed lookup. Marking knowledge doubtful because a lookup failed
	// teaches a reader to ignore the marker.
	ChangedSince func(head string, paths []string) []string
}

// Freshness judges one entry against the repository.
func (e Entry) Freshness(repo RepoState) Freshness {
	switch e.Status {
	case StatusProposed:
		return FreshProposed
	case StatusSuperseded:
		return FreshSuperseded
	case StatusInvalidated:
		return FreshInvalidated
	}
	if !e.Kind.StaleWithCode() {
		// A decision or a constraint is a choice, not an observation.
		// It stays current until somebody supersedes it, however much
		// the code moves, and wherever in the project it was made --
		// see Kind.StaleWithCode and work.ProjectID.
		return FreshCurrent
	}
	if !e.Anchor.Empty() && e.Provenance.Worktree != repo.Worktree {
		// An anchored observation from another checkout. Not judged
		// here: its commit and its files belong to a different branch,
		// and answering "is it stale" against this tree would produce
		// a verdict about a question nobody asked.
		return FreshOtherWorktree
	}
	if e.Anchor.Empty() || repo.ChangedSince == nil {
		return FreshCurrent
	}
	if e.Anchor.Head != "" && repo.Head != "" && e.Anchor.Head == repo.Head {
		// Same commit: nothing can have moved.
		return FreshCurrent
	}
	if len(e.Anchor.Paths) == 0 {
		// Anchored to a commit but naming no files. The observation
		// does not say what it depends on, so a later commit tells us
		// nothing -- and guessing "everything" would mark every such
		// entry stale on the first commit after it was written.
		return FreshCurrent
	}
	if len(repo.ChangedSince(e.Anchor.Head, e.Anchor.Paths)) > 0 {
		return FreshPossiblyStale
	}
	return FreshCurrent
}

// StalePaths returns which of an entry's anchored paths have moved.
//
// So a user asking why something is marked possibly-stale gets the
// files rather than a bare label.
func (e Entry) StalePaths(repo RepoState) []string {
	if repo.ChangedSince == nil || e.Anchor.Empty() || len(e.Anchor.Paths) == 0 {
		return nil
	}
	if e.Anchor.Head != "" && repo.Head != "" && e.Anchor.Head == repo.Head {
		return nil
	}
	out := append([]string(nil), repo.ChangedSince(e.Anchor.Head, e.Anchor.Paths)...)
	sort.Strings(out)
	return out
}

// Describe renders a freshness for a human, in words that carry the
// uncertainty rather than hiding it.
func (f Freshness) Describe() string {
	switch f {
	case FreshCurrent:
		return "current"
	case FreshPossiblyStale:
		return "possibly stale — the code it was observed against has changed"
	case FreshSuperseded:
		return "superseded"
	case FreshInvalidated:
		return "no longer holds"
	case FreshProposed:
		return "proposed, not accepted"
	case FreshOtherWorktree:
		return "observed in another worktree of this project, and not checked here"
	}
	return "unknown"
}

// NormalisePaths cleans anchor paths: trimmed, deduplicated, sorted,
// and with any empty ones dropped.
//
// Sorted so two captures of the same set produce the same anchor, which
// is what lets a duplicate check compare them at all.
func NormalisePaths(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
