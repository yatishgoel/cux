// Package memory is cux's durable record of what is known about a
// workspace: decisions made, constraints that hold, facts observed,
// approaches that failed, questions nobody has settled, and what to do
// next.
//
// # What this is not
//
// Not a transcript, not a scratchpad, and not hidden model memory.
// There are no prompts here, no tool output, and no chain of thought --
// the last is a hard architectural rule (§38) and not a default that a
// later phase may relax: cux cannot ask a model for its reasoning and
// cannot store it if offered.
//
// Not native provider memory either. A Claude session and a Codex
// thread each remember their own conversation and neither can read the
// other's. What cux owns is a separate, smaller thing -- the project's
// knowledge -- and handing it to a new session is giving that session
// context, not continuing a conversation. internal/work.Kind fixed that
// vocabulary in Phase 12 and this package inherits it.
//
// # The distinction that runs through every type here
//
// VERIFIED means cux established it from the machine. ASSERTED means
// somebody said it. A model repeating a fact does not promote it, and
// the two never merge into one field, because a receiver that cannot
// tell them apart trusts a recollection of a commit hash exactly as
// much as git's answer.
package memory

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Kind is what sort of knowledge an entry holds.
//
// # Why these are not one generic "note"
//
// Because they behave differently and a reader needs to know which they
// are looking at. A decision is a choice that stays true until somebody
// changes it. A fact is an observation that can go stale when the code
// moves under it. A constraint bounds every future decision. Negative
// knowledge is the most valuable and the first thing lost in an
// unstructured summary -- a receiver who does not know approach X failed
// will try approach X.
//
// Collapsing them into free text would save a field and lose all of
// that, including the ability to say "this fact may be stale" without
// also casting doubt on the decision next to it.
type Kind string

const (
	KindUnknown Kind = ""

	// Fact is an observation about the world or the code.
	// "The API returns 409 when a duplicate id is sent."
	KindFact Kind = "fact"

	// Decision is a choice the project made.
	// "We will treat 409 as idempotent success."
	KindDecision Kind = "decision"

	// Constraint bounds what future work may do.
	// "Must preserve compatibility with the existing CLI."
	KindConstraint Kind = "constraint"

	// NegativeKnowledge is what was tried and did not work, and why it
	// should not be tried again.
	KindNegative Kind = "negative-knowledge"

	// OpenQuestion is something nobody has settled.
	KindOpenQuestion Kind = "open-question"

	// NextAction is what to do next.
	KindNextAction Kind = "next-action"
)

// Kinds is every kind, in the order a summary should present them.
//
// Decisions and constraints first because they bound everything else;
// negative knowledge before open questions because it is the more
// expensive thing to rediscover.
var Kinds = []Kind{KindDecision, KindConstraint, KindFact, KindNegative, KindOpenQuestion, KindNextAction}

func (k Kind) Valid() bool {
	for _, v := range Kinds {
		if k == v {
			return true
		}
	}
	return false
}

// Describe renders a kind for a human.
func (k Kind) Describe() string {
	switch k {
	case KindFact:
		return "fact"
	case KindDecision:
		return "decision"
	case KindConstraint:
		return "constraint"
	case KindNegative:
		return "does not work"
	case KindOpenQuestion:
		return "open question"
	case KindNextAction:
		return "next action"
	}
	return "unknown"
}

// StaleWithCode reports whether this kind is an observation that the
// repository can invalidate underneath it.
//
// A fact about code goes stale when the code moves. A decision does
// not: "we chose Postgres" stays true across every commit until
// somebody decides otherwise, and marking it possibly-stale because a
// file changed would teach a reader to ignore the staleness marker
// entirely. §15 says as much -- a decision remains current until
// superseded.
//
// Negative knowledge sits with the facts: "this approach failed" was an
// observation of a particular tree, and the tree is exactly what might
// have changed.
func (k Kind) StaleWithCode() bool {
	return k == KindFact || k == KindNegative
}

// Status is where an entry is in its life.
//
// # Why proposal and supersession are one axis
//
// §8 wants active/superseded/invalidated; §46 wants
// proposed/accepted/superseded so a model cannot silently rewrite
// architectural policy. Those are the same axis, and splitting them
// into two fields creates states nobody meant -- a proposed entry that
// is also superseded, an invalidated entry that is somehow still
// pending acceptance.
//
// One lifecycle: proposed -> active -> superseded | invalidated.
// Everything a model suggests enters at proposed and needs a human to
// move it. Everything cux verified for itself, and everything a human
// typed, enters at active.
type Status string

const (
	StatusUnknown Status = ""

	// StatusProposed is suggested but not adopted. It is NOT project
	// knowledge yet and never reaches a memory pack.
	StatusProposed Status = "proposed"

	// StatusActive is current project knowledge.
	StatusActive Status = "active"

	// StatusSuperseded means a later entry replaced it. Kept, because
	// knowing what the project used to believe is how a reader
	// understands why the current answer is what it is.
	StatusSuperseded Status = "superseded"

	// StatusInvalidated means it was wrong, or is no longer relevant.
	// Distinct from superseded: nothing replaced it.
	StatusInvalidated Status = "invalidated"
)

// Statuses is every status.
var Statuses = []Status{StatusProposed, StatusActive, StatusSuperseded, StatusInvalidated}

func (s Status) Valid() bool {
	for _, v := range Statuses {
		if s == v {
			return true
		}
	}
	return false
}

// Current reports whether this entry is knowledge the project holds now.
func (s Status) Current() bool { return s == StatusActive }

// Source is who produced an entry.
type Source string

const (
	SourceUnknown Source = ""

	// SourceHuman is a person, typing. The highest-trust asserted
	// source, and still asserted.
	SourceHuman Source = "human"

	// SourceMachine is cux itself, recording something it established.
	// The ONLY source that may be verified.
	SourceMachine Source = "machine"

	// SourceClaude and SourceCodex are model-derived, via an explicit
	// structured contract -- never scraped from a transcript.
	SourceClaude Source = "claude-session"
	SourceCodex  Source = "codex-session"

	// SourceHandoff is context carried in a handoff envelope.
	SourceHandoff Source = "handoff"

	// SourceImported is structured data a user supplied deliberately.
	SourceImported Source = "imported"
)

// Sources is every source.
var Sources = []Source{SourceHuman, SourceMachine, SourceClaude, SourceCodex, SourceHandoff, SourceImported}

func (s Source) Valid() bool {
	for _, v := range Sources {
		if s == v {
			return true
		}
	}
	return false
}

// Model reports whether a source is a model rather than a person or the
// machine. Model-derived knowledge needs explicit acceptance (§23).
func (s Source) Model() bool { return s == SourceClaude || s == SourceCodex || s == SourceHandoff }

// Provenance says where an entry came from.
//
// # Why it is self-describing
//
// The 13A audit found that internal/registry deletes a session's entry
// when its PID goes away, so cux keeps no durable record that a session
// ever existed. A provenance that were merely a key into that table
// would dangle within the hour. So it carries the provider, the id and
// the time inline: unresolvable later, but still readable, which is
// what a human asking "where did this come from" actually needs.
type Provenance struct {
	Source Source `json:"source"`

	// Verified means cux established this from the machine rather than
	// being told it. Only SourceMachine may set it -- see Entry.check.
	Verified bool `json:"verified"`

	// Session is the native session that produced this, when one did.
	// It may name a session nothing can resolve any more.
	Session provider.SessionRef `json:"session,omitempty"`

	// WorkID names the work item this was learned during.
	//
	// Provenance, deliberately, and NOT the thing memory hangs from:
	// §26's last line forbids trapping knowledge inside one work item,
	// and the 13A audit found there is no work store to hang it from
	// anyway. Memory belongs to the workspace and outlives every item
	// in it.
	WorkID string `json:"workId,omitempty"`

	// EnvelopeID names the handoff this arrived in, when it did.
	EnvelopeID string `json:"envelopeId,omitempty"`

	// Worktree is which checkout this was learned in, "" for the main
	// one.
	//
	// Not part of identity -- the store is keyed by project, so two
	// worktrees share decisions. This scopes EVIDENCE: an observation
	// anchored to files and a commit was made on one branch, and
	// carrying its staleness verdict over to another worktree would be
	// asserting something nobody checked.
	Worktree string `json:"worktree,omitempty"`

	// At is when it was learned.
	At time.Time `json:"at"`
}

// Anchor ties an observation to the repository state it was made
// against, so staleness is detectable rather than guessed at.
//
// Optional. An entry with no anchor makes no claim about a particular
// tree and never goes stale on its own -- which is the right default
// for a decision and the wrong one for "function X is broken".
type Anchor struct {
	// Head is the commit the observation was made at.
	Head string `json:"head,omitempty"`

	// Branch is where that commit was, for a human reading it.
	Branch string `json:"branch,omitempty"`

	// Paths are the files the observation depends on, relative to the
	// workspace root. Paths only -- never contents.
	Paths []string `json:"paths,omitempty"`
}

// Empty reports whether this anchor claims anything.
func (a Anchor) Empty() bool { return a.Head == "" && a.Branch == "" && len(a.Paths) == 0 }

// Entry is one piece of durable project knowledge.
//
// Deliberately small, and bounded field by field. Without limits the
// Because field becomes the place somebody pastes the discussion that
// produced the decision, and then cux is storing conversation content
// it promised not to -- the same argument work.MaxObjective makes, and
// it applies with more force here because these records never expire.
type Entry struct {
	// ID is stable and independent of the wording.
	//
	// NOT a content hash: §7 requires an id that survives an edit, and
	// a hash of the text changes the identity every time somebody fixes
	// a typo -- which would make supersession impossible to express.
	ID string `json:"id"`

	Kind   Kind   `json:"kind"`
	Status Status `json:"status"`

	// Text is the statement itself, in one line.
	Text string `json:"text"`

	// Because is the short reason: why a decision was made, what was
	// observed when an approach failed. A summary, never a transcript
	// and never reasoning a model was asked to expose.
	Because string `json:"because,omitempty"`

	Provenance Provenance `json:"provenance"`
	Anchor     Anchor     `json:"anchor,omitempty"`

	// Supersedes and SupersededBy link an entry to what it replaced and
	// what replaced it. One step each way, not a chain to walk: the
	// history is in the store, in order, and a reader who wants the
	// whole lineage reads it there.
	Supersedes   string `json:"supersedes,omitempty"`
	SupersededBy string `json:"supersededBy,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Bounds. Every one of them exists to stop this becoming a document
// store; see the note on Entry.
const (
	// MaxText is one line of statement.
	MaxText = 500

	// MaxBecause is a short rationale. Larger than MaxText because
	// "what was observed" legitimately needs a sentence or two, and
	// small enough that a stack trace does not fit.
	MaxBecause = 1000

	// MaxPaths bounds an anchor. An observation that depends on forty
	// files is not an observation, it is a description of the project.
	MaxPaths = 20

	// MaxPathLength bounds one path.
	MaxPathLength = 300

	// MaxEntries bounds a workspace's store.
	//
	// Generous, because durable knowledge accumulating IS the feature
	// and a project that has made two thousand decisions has earned
	// them. It is a backstop against a loop writing entries, not a
	// curation policy.
	MaxEntries = 2000
)

var (
	// ErrTooLarge means a field exceeded its bound.
	ErrTooLarge = errors.New("memory: field exceeds its bound")

	// ErrNotVerifiable means something asserted claimed to be verified.
	ErrNotVerifiable = errors.New("memory: only cux itself may record a verified entry")

	// ErrEmpty means an entry says nothing.
	ErrEmpty = errors.New("memory: an entry with no text is not knowledge")
)

// check validates an entry that is about to be stored.
//
// Called by the store rather than by the caller, so there is no path
// into the file that skips it.
func (e Entry) check() error {
	if !e.Kind.Valid() {
		return fmt.Errorf("memory: %q is not a kind of knowledge cux stores", string(e.Kind))
	}
	if !e.Status.Valid() {
		return fmt.Errorf("memory: %q is not a status", string(e.Status))
	}
	if !e.Provenance.Source.Valid() {
		return fmt.Errorf("memory: %q is not a source", string(e.Provenance.Source))
	}
	if strings.TrimSpace(e.Text) == "" {
		return ErrEmpty
	}
	// The rule the whole verified/asserted split rests on. A model
	// cannot promote its own recollection by setting a flag, and a
	// human cannot either: verified means cux went and looked.
	if e.Provenance.Verified && e.Provenance.Source != SourceMachine {
		return fmt.Errorf("%w: source is %q", ErrNotVerifiable, string(e.Provenance.Source))
	}
	if n := len(e.Text); n > MaxText {
		return fmt.Errorf("%w: text is %d characters, limit %d", ErrTooLarge, n, MaxText)
	}
	if n := len(e.Because); n > MaxBecause {
		return fmt.Errorf("%w: because is %d characters, limit %d", ErrTooLarge, n, MaxBecause)
	}
	if n := len(e.Anchor.Paths); n > MaxPaths {
		return fmt.Errorf("%w: anchor names %d paths, limit %d", ErrTooLarge, n, MaxPaths)
	}
	for _, p := range e.Anchor.Paths {
		if len(p) > MaxPathLength {
			return fmt.Errorf("%w: an anchored path is %d characters, limit %d", ErrTooLarge, len(p), MaxPathLength)
		}
	}
	return nil
}
