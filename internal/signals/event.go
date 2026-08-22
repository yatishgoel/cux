package signals

import (
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Conversion from Claude's file-based signals to neutral events.
//
// This is the Claude half of the neutral event vocabulary. It changes no
// transport: hooks still write files and the wrapper still polls them.
// What it adds is a way to describe what happened without the
// description being shaped like a filesystem.
//
// Nothing consumes it yet. Phase 5 owns migrating the wrapper's poll
// loop; this phase establishes the types and proves the mapping is
// honest.
//
// # The mapping is not one-to-one, in either direction
//
// Six signals map to six kinds, but not the same six they are named
// after, and two neutral kinds Claude can produce have no signal at all
// (CapacityWarning is derived from polled usage; SessionEnded from the
// child process exiting). Meanwhile seven neutral kinds have no Claude
// source of any sort.
//
// The near-misses are the reason this file exists rather than a switch
// statement inline somewhere:
//
//   - PromptSubmitted carries a StartsTurn flag, and TurnStarted is
//     sitting right there in the vocabulary. It must not be used. The
//     flag means "the hook did not handle this prompt itself" — cux's
//     prediction, made before the model sees anything, falsified by a
//     permission denial or an escape keypress and never corrected.
//   - RateLimited is a classification of prose in an error message, not
//     a report from Claude that a limit was hit. It becomes
//     CapacityExhausted with EmitInferred, and carries the prose it was
//     read from — a consumer told "this is a judgement" and denied the
//     evidence cannot weigh it.
//   - SwitchRequested is cux writing to itself from five different code
//     paths, one of them a separate process. It is EmitOriginated, not
//     observed: Claude has no part in it.
//   - Stopped covers only the success half of a turn's outcome space. It
//     is TurnCompleted and nothing else; a failed turn arrives through a
//     different signal and an aborted one through none.

// eventKindFor maps a signal name to the neutral kind it means.
//
// Deliberately a table rather than logic: the pairs are not obvious from
// the names, and a reader checking whether the mapping is right should be
// able to see all of it at once.
var eventKindFor = map[Name]provider.EventKind{
	SessionStarted:  provider.SessionStarted,
	PromptSubmitted: provider.PromptSubmitted,
	SwitchRequested: provider.SwitchRequested,

	// Not "Stopped" in the neutral vocabulary, because stopping is not
	// what it reports — the hook fires when a turn finished cleanly.
	Stopped: provider.TurnCompleted,

	// Both are cux's reading of an error message rather than a report.
	// The emission carried on the resulting event says so.
	RateLimited: provider.CapacityExhausted,
	TurnFailed:  provider.TurnFailed,
}

// EventContext supplies the identity a signal payload does not carry.
//
// No signal carries an account, and four of the six carry no session
// either, so both come from the consumer — which knows them at the
// moment it reads the file. That instant is not the instant the hook
// fired, and a consumer should not pretend otherwise: the account it
// supplies is the account live NOW, which a concurrent swap may already
// have changed.
type EventContext struct {
	Session provider.SessionRef
	Account provider.AccountRef
}

// ToEvent converts one consumed signal into a neutral event.
//
// The timestamp comes from the payload where the payload has one — every
// signal carries the moment its hook fired, and today nothing reads it,
// so the neutral event is the first thing that does.
//
// The session comes from the payload where the payload has one, and from
// the context otherwise. That direction matters and Phase 4 had it
// backwards: two of the six signals carry a session id, and at the
// moment the supervisor consumes them the id is precisely what it does
// NOT know — it is learning it. Taking the consumer's session there
// would overwrite what was just learned with what was already believed,
// and every swap would relaunch into a fresh session, discarding the
// conversation.
//
// Returns false for a signal with no neutral meaning. There are none
// today; the case exists so adding a signal does not silently produce a
// zero-valued event.
func ToEvent(name Name, body []byte, ctx EventContext) (provider.Event, bool) {
	kind, ok := eventKindFor[name]
	if !ok {
		return provider.Event{}, false
	}

	at, fields, ok := decode(name, body)
	if !ok {
		// A payload that will not decode is not converted. The earlier
		// version discarded this and fell through with a zero time,
		// which is the year 1 — any consumer computing an age from it
		// gets two millennia and fires every staleness and idle
		// threshold at once. The codebase's rule elsewhere is that an
		// unverifiable reading means do nothing.
		return provider.Event{}, false
	}

	e, err := provider.NewEvent(provider.Claude, kind, at, "signal:"+string(name))
	if err != nil {
		return provider.Event{}, false
	}
	e.Target = fields.target
	e.Detail = fields.detail
	e.ResumePrompt = fields.resumePrompt
	e.Resumed = fields.resumed
	e.Dispatched = fields.dispatched

	session := ctx.Session
	if fields.session != "" {
		session = provider.SessionRef{Provider: provider.Claude, ID: fields.session}
	}
	return e.WithSession(session).WithAccount(ctx.Account), true
}

// ToObservation converts one consumed signal into something the
// supervisor can act on, whether or not its payload parsed.
//
// A signal's presence and its payload are different facts. The
// supervisor records that a turn ended from the presence of a stop,
// before any decoding, and falls back to a default message when a
// rate-limit payload will not parse rather than ignoring the rate limit.
// ToEvent alone cannot express that: it returns false for an
// undecodable payload, so a corrupt stop file — which today still proves
// a turn happened — would vanish.
//
// Returns false only for a signal with no neutral meaning at all.
func ToObservation(name Name, body []byte, ctx EventContext) (provider.Observation, bool) {
	kind, ok := eventKindFor[name]
	if !ok {
		return provider.Observation{}, false
	}
	e, ok := ToEvent(name, body, ctx)
	if !ok {
		return provider.Unreadable(kind), true
	}
	return provider.Observed(e), true
}

// payloadFields is what a signal carries beyond its timestamp that the
// neutral event needs.
//
// Deliberately not everything. CWD is dropped because the consumer knows
// its own working directory and the payload's is never read;
// ResumeMessage is dropped because it is a cux-minted string chosen at
// consumption time rather than a property of the event. Both are
// recorded here so the omission is a decision rather than an oversight.
type payloadFields struct {
	session      string
	target       string
	detail       string
	resumePrompt string
	resumed      bool
	dispatched   bool
}

// decode reads one payload, returning false if it will not parse.
func decode(name Name, body []byte) (at time.Time, f payloadFields, ok bool) {
	switch name {
	case SessionStarted:
		p, err := DecodeSessionStarted(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{session: p.SessionID, resumed: p.Source == "resume"}, true
	case Stopped:
		p, err := DecodeStopped(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{session: p.SessionID}, true
	case RateLimited:
		p, err := DecodeRateLimited(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{detail: p.Message}, true
	case SwitchRequested:
		p, err := DecodeSwitchRequested(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{target: p.Target, resumePrompt: p.ResumeMessage}, true
	case TurnFailed:
		p, err := DecodeTurnFailed(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{detail: p.Message}, true
	case PromptSubmitted:
		p, err := DecodePromptSubmitted(body)
		if err != nil {
			return at, f, false
		}
		return p.Timestamp, payloadFields{dispatched: p.StartsTurn}, true
	}
	return at, f, false
}
