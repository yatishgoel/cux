// Package codexlive holds cux's own view of what a Codex runtime is
// doing right now.
//
// Operational state, not conversation memory. It keeps identifiers,
// statuses and timestamps; it never keeps a prompt, a model reply, a
// reasoning summary or an approval payload. Those pass through the
// event stream and are dropped, because knowing that a turn is running
// does not require knowing what it says.
//
// Everything here is MEMORY-ONLY. Phase 10 found nothing whose value
// survives a restart: a runtime cux started is gone when cux is gone,
// and the durable facts -- which slot, which thread -- already live in
// the store and in Codex's own rollouts. Persisting live state would
// mean writing a file whose every entry is stale the moment it is read.
package codexlive

import (
	"sync"
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/provider"
)

// TurnPhase is cux's model of where a turn is.
//
// Distinct from codexevents.TurnStatus, which is the protocol's own
// value: this one has states the protocol has no word for, because they
// are things CUX knows and Codex does not -- that a turn was requested
// but nothing has confirmed it started, and that a turn is blocked on a
// person.
type TurnPhase string

const (
	// PhaseUnknown is the zero value. A turn cux has heard of and knows
	// nothing about.
	PhaseUnknown TurnPhase = ""

	// PhaseStarting: cux sent turn/start and has had no turn/started.
	// Not "running": the request may still be refused.
	PhaseStarting TurnPhase = "starting"

	// PhaseRunning: turn/started arrived.
	PhaseRunning TurnPhase = "running"

	// PhaseAwaitingHuman: the thread reported waitingOnApproval or
	// waitingOnUserInput, or a server request is outstanding.
	//
	// Its own phase and not a flag on running, because the two differ in
	// exactly the way that matters to a watchdog: no progress while
	// running is suspicious, and no progress while awaiting a human is
	// the expected behaviour of a correct system.
	PhaseAwaitingHuman TurnPhase = "awaiting-human"

	// The three terminal phases, kept apart. Interrupted is neither of
	// the others: it is what cux asked for.
	PhaseCompleted   TurnPhase = "completed"
	PhaseFailed      TurnPhase = "failed"
	PhaseInterrupted TurnPhase = "interrupted"
)

// Terminal reports a phase no further event can leave.
func (p TurnPhase) Terminal() bool {
	return p == PhaseCompleted || p == PhaseFailed || p == PhaseInterrupted
}

// TurnState is one turn.
type TurnState struct {
	ID       string
	ThreadID string
	Phase    TurnPhase

	StartedAt      time.Time
	LastProgressAt time.Time
	EndedAt        time.Time

	// HumanReason names what is being asked, when the protocol says.
	HumanReason string

	// ErrClass and RawErrClass describe a failure. Empty on a turn that
	// has not failed, and on one whose failure carried no class.
	ErrClass    codexevents.ErrorClass
	RawErrClass string

	// Tokens is the last per-turn reading. NOT account quota.
	Tokens codexevents.TokenUsage
}

// ThreadState is one thread.
type ThreadState struct {
	Ref         provider.SessionRef
	CurrentTurn string
	Parent      string
	Children    []string
	UpdatedAt   time.Time

	// Closed records that the thread ended. A thread outliving its
	// turns is normal (8G), so this is not implied by a terminal turn.
	Closed bool
}

// State is cux's view of one runtime.
//
// Guarded by a mutex because the event loop writes it and a status
// reader reads it, from different goroutines, and a torn read of a
// state machine is a state that never existed.
type State struct {
	mu sync.RWMutex

	provider  provider.ID
	runtimeID string
	threads   map[string]*ThreadState
	turns     map[string]*TurnState

	// lastFrameAt is when ANY frame last arrived, including ones with
	// no meaning. It is liveness evidence about the transport, and it
	// is deliberately separate from per-turn progress: a server sending
	// reasoning deltas is alive, and a server sending nothing during an
	// approval wait is also alive.
	lastFrameAt time.Time

	// drops counts events the delivery queue could not take. Counted
	// rather than logged and forgotten, because a watchdog reasoning
	// from an incomplete stream should be able to say so.
	drops int
}

// New returns an empty view of one runtime.
func New(p provider.ID, runtimeID string) *State {
	return &State{
		provider: p, runtimeID: runtimeID,
		threads: map[string]*ThreadState{},
		turns:   map[string]*TurnState{},
	}
}

// RuntimeID and Provider identify what this state describes.
func (s *State) RuntimeID() string     { return s.runtimeID }
func (s *State) Provider() provider.ID { return s.provider }
