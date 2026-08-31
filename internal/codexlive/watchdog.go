package codexlive

import (
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
)

// Health is what the watchdog concluded.
//
// A CONCLUSION, and the type exists so nobody mistakes it for
// something Codex said. Every value below except Healthy is cux
// reading evidence and drawing an inference that can be wrong.
type Health string

const (
	// Unknown is the zero value: not enough evidence yet. A watchdog
	// that has seen nothing has concluded nothing, and the zero value
	// must not read as "fine".
	Unknown Health = ""

	// Healthy: the runtime is doing something, or has nothing to do.
	Healthy Health = "healthy"

	// AwaitingHuman: blocked on a person, by the thread's own report.
	//
	// Its own value rather than a kind of stall, because it is the
	// expected behaviour of a correct system and the elapsed time means
	// nothing. A person goes to lunch.
	AwaitingHuman Health = "awaiting-human"

	// SuspectedStall: a turn is RUNNING and nothing has arrived for
	// longer than a running turn should be silent.
	//
	// "Suspected" is the whole word. There is no heartbeat in this
	// protocol, so silence is never proof: a long tool call and a dead
	// runtime look identical from here. Nothing acts on this in Phase
	// 10 -- it is reported, and a later phase decides policy.
	SuspectedStall Health = "suspected-stall"

	// TransportLost: the connection is gone. Observed, not inferred.
	TransportLost Health = "transport-lost"

	// RuntimeExited: the process cux started is gone. Observed.
	RuntimeExited Health = "runtime-exited"

	// TerminalError: the last turn failed with a class that will not
	// resolve by waiting.
	TerminalError Health = "terminal-error"
)

// Assessment is a health conclusion with its reasoning attached.
//
// The reason travels with the verdict because a bare "suspected-stall"
// is unactionable and, worse, unarguable: a user told WHICH turn and
// HOW LONG can see immediately whether cux is wrong.
type Assessment struct {
	Health Health

	// Reason is a short human sentence. Never a prompt, never model
	// output, never a token.
	Reason string

	// ThreadID and TurnID name what the verdict is about, when it is
	// about something in particular.
	ThreadID string
	TurnID   string

	// Silence is how long since the relevant evidence, for the verdicts
	// where that is the evidence.
	Silence time.Duration

	// ErrClass is set for TerminalError.
	ErrClass codexevents.ErrorClass

	// Recovery is a SUGGESTION and nothing more. Phase 10 executes no
	// recovery: it does not swap accounts, kill runtimes or retry
	// turns. A later phase owns policy; this is the input to it.
	Recovery Recovery
}

// Recovery is what a later phase might consider. Advisory only.
type Recovery string

const (
	RecoveryNone Recovery = ""
	// RecoveryWait: the condition may resolve on its own.
	RecoveryWait Recovery = "wait"
	// RecoveryAnotherAccount: this account is out of capacity. NOT
	// executed here, and #19 -- whether a resumed thread adopts a new
	// account -- remains unrun, so even a later phase cannot act on
	// this without answering that first.
	RecoveryAnotherAccount Recovery = "another-account"
	// RecoveryReauthenticate: the credential was refused.
	RecoveryReauthenticate Recovery = "reauthenticate"
	// RecoveryHumanNeeded: only a person can move this forward.
	RecoveryHumanNeeded Recovery = "human-needed"
)

// Limits are the watchdog's thresholds.
type Limits struct {
	// RunningSilence is how long a RUNNING turn may produce nothing
	// before cux suspects a stall.
	//
	// Generous on purpose. A model reasoning about a hard problem, a
	// long build, a slow network call: all of them are silent, and the
	// cost of calling one a stall is higher than the cost of noticing a
	// real stall late, because nothing here acts and everything here is
	// reported to a person.
	RunningSilence time.Duration

	// TransportSilence is how long the whole connection may be silent.
	// Only consulted when a turn is running; an idle runtime is
	// legitimately silent for ever.
	TransportSilence time.Duration
}

// DefaultLimits are deliberately loose. See Limits.
func DefaultLimits() Limits {
	return Limits{RunningSilence: 5 * time.Minute, TransportSilence: 10 * time.Minute}
}

// Transport is what the watchdog knows about the connection, supplied
// by the caller because the state machine cannot observe it.
type Transport struct {
	Connected bool
	// ProcessAlive is meaningful only for a runtime cux started. A
	// caller with an adopted runtime leaves it true: cux does not know,
	// and guessing "dead" about somebody else's process is worse than
	// admitting ignorance.
	ProcessAlive bool
}

// Assess classifies a runtime's health from evidence.
//
// The ORDER is the design. Observed facts beat inferences: a dead
// process and a lost transport are things cux knows, and they must not
// be reported as a stall, which is a guess. And AwaitingHuman is
// checked before any silence threshold, because a turn waiting on a
// person is silent by definition and calling that a stall is the
// mistake that kills correct systems.
func (s *State) Assess(t Transport, lim Limits, now time.Time) Assessment {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if !t.ProcessAlive {
		return Assessment{Health: RuntimeExited, Reason: "the app-server cux started is no longer running"}
	}
	if !t.Connected {
		return Assessment{Health: TransportLost, Reason: "the connection to the app-server is gone"}
	}

	var running, waiting *TurnState
	var failed *TurnState
	for _, turn := range s.turns {
		switch turn.Phase {
		case PhaseAwaitingHuman:
			if waiting == nil || turn.LastProgressAt.After(waiting.LastProgressAt) {
				waiting = turn
			}
		case PhaseRunning, PhaseStarting:
			if running == nil || turn.LastProgressAt.After(running.LastProgressAt) {
				running = turn
			}
		case PhaseFailed:
			if failed == nil || turn.EndedAt.After(failed.EndedAt) {
				failed = turn
			}
		}
	}

	// Before any threshold. A person is being asked something, and how
	// long they take is not evidence about the runtime.
	if waiting != nil {
		return Assessment{
			Health: AwaitingHuman, ThreadID: waiting.ThreadID, TurnID: waiting.ID,
			Reason:   "the runtime is waiting on a person: " + waiting.HumanReason,
			Silence:  now.Sub(waiting.LastProgressAt),
			Recovery: RecoveryHumanNeeded,
		}
	}

	if running != nil {
		silence := now.Sub(running.LastProgressAt)
		if silence > lim.RunningSilence {
			return Assessment{
				Health: SuspectedStall, ThreadID: running.ThreadID, TurnID: running.ID,
				Reason:   "a running turn has produced nothing for longer than expected",
				Silence:  silence,
				Recovery: RecoveryWait,
			}
		}
		return Assessment{
			Health: Healthy, ThreadID: running.ThreadID, TurnID: running.ID,
			Reason: "a turn is running and producing events", Silence: silence,
		}
	}

	// No turn running. A failed one is worth reporting; an idle runtime
	// is healthy, and its silence means nothing.
	if failed != nil {
		return Assessment{
			Health: TerminalError, ThreadID: failed.ThreadID, TurnID: failed.ID,
			Reason:   "the last turn failed",
			ErrClass: failed.ErrClass,
			Recovery: recoveryFor(failed.ErrClass),
		}
	}
	return Assessment{Health: Healthy, Reason: "no turn is running"}
}

// recoveryFor suggests, and only suggests.
func recoveryFor(c codexevents.ErrorClass) Recovery {
	switch {
	case c.IsQuota():
		return RecoveryAnotherAccount
	case c.IsAuth():
		return RecoveryReauthenticate
	case c.IsTransport():
		return RecoveryWait
	}
	return RecoveryNone
}

// Report is the whole of a runtime's live state, flattened for a
// reader.
//
// Deliberately small, and deliberately without content: it carries
// identifiers, phases, timestamps and a token count. No prompt, no
// model output, no approval payload, no token value. A status command
// that printed any of those would be a status command that leaked.
type Report struct {
	RuntimeID  string
	Assessment Assessment
	Threads    []ThreadReport
	Drops      int
}

// ThreadReport is one thread's line.
type ThreadReport struct {
	ThreadID    string
	Parent      string
	Children    []string
	Closed      bool
	TurnID      string
	Phase       TurnPhase
	HumanReason string
	ErrClass    codexevents.ErrorClass
	Tokens      int64
	UpdatedAt   time.Time
}

// Report renders the state for a reader.
func (s *State) Report(t Transport, lim Limits, now time.Time) Report {
	a := s.Assess(t, lim, now)

	s.mu.RLock()
	defer s.mu.RUnlock()
	out := Report{RuntimeID: s.runtimeID, Assessment: a, Drops: s.drops}
	for id, th := range s.threads {
		r := ThreadReport{
			ThreadID: id, Parent: th.Parent, Closed: th.Closed,
			Children:  append([]string(nil), th.Children...),
			UpdatedAt: th.UpdatedAt,
		}
		if turn, ok := s.turns[th.CurrentTurn]; ok {
			r.TurnID = turn.ID
			r.Phase = turn.Phase
			r.HumanReason = turn.HumanReason
			r.ErrClass = turn.ErrClass
			r.Tokens = turn.Tokens.Total.TotalTokens
		}
		out.Threads = append(out.Threads, r)
	}
	return out
}
