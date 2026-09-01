// Package task is cux's record of what work exists, who owns it, and
// whether anybody else may safely pick it up.
//
// # The one principle
//
// TASK OWNERSHIP IS EXPLICIT. Two live agents must never have to infer
// "I suppose nobody else is working on this." Every task either names an
// owner or says, in a typed way, that it does not know -- and "does not
// know" is a state cux acts conservatively on rather than a gap it fills
// with a guess.
//
// # What a task is not
//
// Not a memory entry. Shared memory records what the project KNOWS; a
// task records what is HAPPENING. §13: ownership is operational truth,
// and storing it as a remembered fact would make it something anything
// may write with no compare-and-swap behind it.
//
// Not a work item. internal/work.Item is the lineage of one objective
// through a series of native sessions -- a description, not a claim.
// A task adds the thing no existing type has: an operation two
// processes can race where exactly one wins.
//
// Not a session. A task outlives its owner and may be served by several
// native sessions in turn, from different providers. The sessions stay
// separate; the task's identity does not move.
//
// Not a scheduler. Nothing here starts a provider, and nothing here
// merges anything.
package task

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// State is where a task is.
//
// Deliberately few. A workflow engine's worth of states is a workflow
// engine, and §2 is explicit that this is not one. Each of these
// changes what cux or a person may do next; anything that did not was
// left out.
type State string

const (
	StateUnknown State = ""

	// StateReady: nobody owns it and nothing blocks it.
	StateReady State = "ready"

	// StateClaimed: an owner has taken it but has not reported starting.
	//
	// Distinct from running because a claim that never progresses is a
	// different problem from a turn that stalled, and the lease has to
	// tell them apart.
	StateClaimed State = "claimed"

	// StateRunning: the owner is working on it.
	StateRunning State = "running"

	// StateBlocked: owned, but cannot proceed. See Blocker.
	StateBlocked State = "blocked"

	// StateDone: finished. See Result for whether cux checked.
	StateDone State = "done"

	// StateFailed: finished, unsuccessfully.
	StateFailed State = "failed"

	// StateCancelled: abandoned on purpose.
	StateCancelled State = "cancelled"
)

// States is every state.
var States = []State{StateReady, StateClaimed, StateRunning, StateBlocked,
	StateDone, StateFailed, StateCancelled}

func (s State) Valid() bool {
	for _, v := range States {
		if s == v {
			return true
		}
	}
	return false
}

// Owned reports whether this state implies somebody holds the task.
func (s State) Owned() bool {
	return s == StateClaimed || s == StateRunning || s == StateBlocked
}

// Terminal reports whether the task is finished, whatever the outcome.
func (s State) Terminal() bool {
	return s == StateDone || s == StateFailed || s == StateCancelled
}

func (s State) Describe() string {
	switch s {
	case StateReady:
		return "ready"
	case StateClaimed:
		return "claimed"
	case StateRunning:
		return "running"
	case StateBlocked:
		return "blocked"
	case StateDone:
		return "done"
	case StateFailed:
		return "failed"
	case StateCancelled:
		return "cancelled"
	}
	return "unknown"
}

// Blocker says why a blocked task cannot proceed.
//
// Typed, because orchestration branches on it (§33). "waiting for a
// person" and "the account is out of quota" want different responses,
// and a free-form string forces every caller to parse prose somebody
// else wrote.
type Blocker string

const (
	BlockNone Blocker = ""

	// BlockAwaitingHuman: the runtime is asking a person something.
	// The task is STILL OWNED -- see Owner.Health.
	BlockAwaitingHuman Blocker = "awaiting-human"

	// BlockDependency: a task this one depends on is not done.
	BlockDependency Blocker = "dependency"

	// BlockQuota: the owning account has nothing left.
	BlockQuota Blocker = "quota"

	// BlockProvider: the provider is unavailable.
	BlockProvider Blocker = "provider-unavailable"

	// BlockApproval: something needs a person to approve it.
	BlockApproval Blocker = "approval-required"

	// BlockWorkspace: the execution workspace is held by another task.
	BlockWorkspace Blocker = "workspace-busy"

	// BlockExternal: waiting on something outside cux.
	BlockExternal Blocker = "external"
)

var Blockers = []Blocker{BlockAwaitingHuman, BlockDependency, BlockQuota,
	BlockProvider, BlockApproval, BlockWorkspace, BlockExternal}

func (b Blocker) Valid() bool {
	if b == BlockNone {
		return true
	}
	for _, v := range Blockers {
		if b == v {
			return true
		}
	}
	return false
}

func (b Blocker) Describe() string {
	switch b {
	case BlockAwaitingHuman:
		return "waiting for you"
	case BlockDependency:
		return "waiting on another task"
	case BlockQuota:
		return "the account has no quota left"
	case BlockProvider:
		return "the provider is unavailable"
	case BlockApproval:
		return "needs approval"
	case BlockWorkspace:
		return "another task holds the workspace"
	case BlockExternal:
		return "waiting on something outside cux"
	}
	return ""
}

// Intent is what a task will do to the execution workspace.
//
// §28: multiple readers of one checkout are safe; two autonomous
// writers are not. Declaring intent is what lets cux allow the first
// and refuse the second, and the default is the conservative one --
// an undeclared intent is treated as a write.
type Intent string

const (
	// IntentWrite is the zero value ON PURPOSE.
	//
	// A task that forgot to say what it does must not be assumed
	// harmless. Getting this backwards would let an unmarked task share
	// a checkout with a writer, which is precisely the collision §27
	// refuses.
	IntentWrite Intent = ""

	// IntentReadOnly: inspects, does not modify.
	IntentReadOnly Intent = "read-only"
)

func (i Intent) Writes() bool { return i != IntentReadOnly }

// Owner is who holds a task.
//
// # Why the session is the identity
//
// §3. A provider is not an owner -- two Claude sessions are two
// different agents. An account is not an owner -- one account runs many
// sessions. A PID is not an owner -- it is reused, and a Codex thread
// outlives the process that started it. A free-form name is not an
// owner because nothing mints it uniquely.
//
// provider.SessionRef is the execution identity: minted by the runtime,
// unique within its provider, and carrying the provider alongside so
// two providers' ids cannot be confused for one another.
type Owner struct {
	// Session is the authoritative identity. Empty means unowned.
	Session provider.SessionRef `json:"session"`

	// Account says whose quota is being spent. Informational: two
	// sessions of one account are still two owners.
	Account provider.AccountRef `json:"account,omitempty"`

	// PID is the cux process that made the claim, when there was one.
	//
	// NOT identity -- it is evidence, used to notice that a claimant
	// has died. A recycled pid must never be read as a live owner, so
	// nothing decides ownership from this alone.
	PID int `json:"pid,omitempty"`

	// Workspace is the execution workspace the owner is running in:
	// the worktree path, or the checkout root. §26.
	Workspace string `json:"workspace,omitempty"`

	ClaimedAt time.Time `json:"claimedAt"`

	// LeaseUntil is when this claim stops being self-evidently live.
	//
	// Expiry does NOT mean the task is free (§5). It means the claim
	// can no longer vouch for itself and something must go and look.
	LeaseUntil time.Time `json:"leaseUntil"`

	// LastHeartbeat is when the owner last confirmed it was there.
	LastHeartbeat time.Time `json:"lastHeartbeat,omitempty"`
}

// Held reports whether anybody is named.
func (o Owner) Held() bool { return o.Session.ID != "" }

// Describe renders an owner for a human.
func (o Owner) Describe() string {
	if !o.Held() {
		return "unassigned"
	}
	id := o.Session.ID
	if len(id) > 12 {
		id = id[:12]
	}
	if o.Session.Provider != provider.Unknown {
		return fmt.Sprintf("%s %s", o.Session.Provider, id)
	}
	return id
}

// Result is what a finished task produced.
//
// Bounded and machine-shaped (§31). No transcript, no tool output, no
// model prose beyond one summary line.
type Result struct {
	// Verified says CUX checked, rather than the agent asserting.
	//
	// §32's whole point. A model saying "done" is a claim; a captured
	// HEAD and a changed-file list are evidence. The two are never one
	// field, for the same reason handoff keeps verified and asserted
	// apart.
	Verified bool `json:"verified"`

	// Summary is one line, from whoever finished it.
	Summary string `json:"summary,omitempty"`

	// Branch, Head, Dirty and ChangedFiles are captured by cux, not
	// reported. Paths only, never contents.
	Branch       string   `json:"branch,omitempty"`
	Head         string   `json:"head,omitempty"`
	Dirty        bool     `json:"dirty"`
	ChangedFiles []string `json:"changedFiles,omitempty"`

	// FinishedBy is the session that finished it.
	FinishedBy provider.SessionRef `json:"finishedBy,omitempty"`

	At time.Time `json:"at,omitempty"`
}

// Task is one unit of coordinated execution.
type Task struct {
	ID string `json:"id"`

	// Project is the workspace this belongs to, and the key its store
	// is filed under.
	Project work.ProjectKey `json:"project"`

	// WorkID groups tasks that serve one objective.
	//
	// A grouping STRING, not a foreign key: there is no work store, and
	// inventing one so this could point at it would be adding storage
	// nobody asked for. §10's hierarchy holds either way.
	WorkID string `json:"workId,omitempty"`

	// Title is what the task is, in a line.
	Title string `json:"title"`

	// Detail is optional context. Bounded, and never a transcript.
	Detail string `json:"detail,omitempty"`

	State   State   `json:"state"`
	Blocker Blocker `json:"blocker,omitempty"`

	// BlockerDetail is a short human note beside the typed blocker.
	BlockerDetail string `json:"blockerDetail,omitempty"`

	Owner Owner `json:"owner"`

	// Intent is what this task does to its execution workspace.
	Intent Intent `json:"intent,omitempty"`

	// Workspace is the execution workspace this task must run in, when
	// it is pinned to one. Empty means the project root.
	Workspace string `json:"workspace,omitempty"`

	// DependsOn are tasks that must be done first. §11: enough to stop
	// unsafe parallel execution, and no DAG scheduler.
	DependsOn []string `json:"dependsOn,omitempty"`

	// FromMemory records the NextAction this was promoted from, by id.
	//
	// §39: completion may close that entry BECAUSE OF THIS LINK, never
	// because the titles look alike.
	FromMemory string `json:"fromMemory,omitempty"`

	// Suggested is a policy recommendation, and it is NOT ownership.
	// §20 keeps them separate so nobody reads a suggestion as a claim.
	Suggested *Suggestion `json:"suggested,omitempty"`

	Result *Result `json:"result,omitempty"`

	// Lineage is the native sessions that have served this task.
	//
	// work.Transition, reused rather than redefined: Phase 12 already
	// decided what a handoff is and what it is not, and a parallel enum
	// would let the two vocabularies drift until one of them claimed
	// continuity the other denies.
	Lineage []work.Transition `json:"lineage,omitempty"`

	// Events is a bounded audit trail. Identifiers and timestamps only.
	Events []Event `json:"events,omitempty"`

	// Version is the compare-and-swap generation.
	//
	// Every mutation requires the version the caller last saw and
	// increments it. §56: a claim built on a stale read FAILS rather
	// than overwriting whatever happened in between -- which is the
	// difference between an atomic claim and last-write-wins.
	Version int `json:"version"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Suggestion is a policy recommendation about who should take a task.
type Suggestion struct {
	Provider provider.ID         `json:"provider,omitempty"`
	Account  provider.AccountRef `json:"account,omitempty"`
	Reason   string              `json:"reason,omitempty"`

	// RequiresApproval says a person must agree before this is acted on.
	RequiresApproval bool `json:"requiresApproval,omitempty"`

	At time.Time `json:"at,omitempty"`
}

// Bounds. A task record is an index, not a document -- the same
// argument work.MaxObjective makes, and it applies harder here because
// these records are written by agents.
const (
	MaxTitle         = 200
	MaxDetail        = 2000
	MaxBlockerDetail = 300
	MaxSummary       = 500
	MaxDependencies  = 20
	MaxChangedFiles  = 200
	MaxEvents        = 100
	MaxLineage       = 50
	MaxTasks         = 2000
)

var (
	ErrTooLarge = errors.New("task: field exceeds its bound")
	ErrEmpty    = errors.New("task: a task with no title is not a task")
)

// check validates a task about to be stored.
func (t Task) check() error {
	if t.ID == "" {
		return errors.New("task: no id")
	}
	if t.Project == "" {
		return errors.New("task: no project")
	}
	if strings.TrimSpace(t.Title) == "" {
		return ErrEmpty
	}
	if !t.State.Valid() {
		return fmt.Errorf("task: %q is not a state", string(t.State))
	}
	if !t.Blocker.Valid() {
		return fmt.Errorf("task: %q is not a blocker", string(t.Blocker))
	}
	if t.State == StateBlocked && t.Blocker == BlockNone {
		// A blocked task with no typed reason is one nothing can act
		// on, which makes the state useless to the thing it exists for.
		return errors.New("task: a blocked task must say what is blocking it")
	}
	// An owned state and no owner is the contradiction that would let a
	// second agent read "running" and still find the task free.
	if t.State.Owned() && !t.Owner.Held() {
		return fmt.Errorf("task: state is %s but nobody owns it", t.State)
	}
	if n := len(t.Title); n > MaxTitle {
		return fmt.Errorf("%w: title is %d characters, limit %d", ErrTooLarge, n, MaxTitle)
	}
	if n := len(t.Detail); n > MaxDetail {
		return fmt.Errorf("%w: detail is %d characters, limit %d", ErrTooLarge, n, MaxDetail)
	}
	if n := len(t.BlockerDetail); n > MaxBlockerDetail {
		return fmt.Errorf("%w: blocker detail is %d characters, limit %d", ErrTooLarge, n, MaxBlockerDetail)
	}
	if n := len(t.DependsOn); n > MaxDependencies {
		return fmt.Errorf("%w: %d dependencies, limit %d", ErrTooLarge, n, MaxDependencies)
	}
	for _, d := range t.DependsOn {
		if d == t.ID {
			return errors.New("task: a task cannot depend on itself")
		}
	}
	if t.Result != nil {
		if n := len(t.Result.Summary); n > MaxSummary {
			return fmt.Errorf("%w: summary is %d characters, limit %d", ErrTooLarge, n, MaxSummary)
		}
	}
	return nil
}

// Event is one bounded audit record.
//
// Identifiers and timestamps. §55 rules out session content, and the
// type has nowhere to put any.
type Event struct {
	Kind EventKind `json:"kind"`
	At   time.Time `json:"at"`

	// Session is who did it, when a session did.
	Session provider.SessionRef `json:"session,omitempty"`

	// Note is a short machine-ish reason: a selector reason, a blocker,
	// a state. Never prose from a model.
	Note string `json:"note,omitempty"`
}

// EventKind is what happened.
type EventKind string

const (
	EventCreated         EventKind = "created"
	EventClaimed         EventKind = "claimed"
	EventStarted         EventKind = "started"
	EventBlocked         EventKind = "blocked"
	EventUnblocked       EventKind = "unblocked"
	EventReleased        EventKind = "released"
	EventHandoffPrepared EventKind = "handoff-prepared"
	EventTransferred     EventKind = "ownership-transferred"
	EventOwnerLost       EventKind = "owner-lost"
	EventCompleted       EventKind = "completed"
	EventFailed          EventKind = "failed"
	EventCancelled       EventKind = "cancelled"
	EventSuggested       EventKind = "assignment-suggested"
)

func (t *Task) record(k EventKind, sess provider.SessionRef, note string, at time.Time) {
	t.Events = append(t.Events, Event{Kind: k, At: at, Session: sess, Note: note})
	if len(t.Events) > MaxEvents {
		// Oldest dropped: "what happened recently" is the question a
		// human asking about a task actually has.
		t.Events = t.Events[len(t.Events)-MaxEvents:]
	}
}
