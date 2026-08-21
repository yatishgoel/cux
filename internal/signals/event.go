package signals

import (
	"time"

	"github.com/inulute/cux/internal/provider"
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
//     CapacityExhausted with EmitInferred, so a consumer knows it is
//     being told a judgement.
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
// Returns false for a signal with no neutral meaning. There are none
// today; the case exists so adding a signal does not silently produce a
// zero-valued event.
func ToEvent(name Name, body []byte, ctx EventContext) (provider.Event, bool) {
	kind, ok := eventKindFor[name]
	if !ok {
		return provider.Event{}, false
	}

	at, _ := timestampOf(name, body)
	e, err := provider.NewEvent(provider.Claude, kind, at, "signal:"+string(name))
	if err != nil {
		// Only reachable if the Claude emission table and this mapping
		// disagree about what Claude can produce, which a test pins.
		return provider.Event{}, false
	}
	return e.WithSession(ctx.Session).WithAccount(ctx.Account), true
}

// timestampOf pulls the hook's own timestamp out of a payload.
func timestampOf(name Name, body []byte) (t time.Time, ok bool) {
	switch name {
	case SessionStarted:
		if p, err := DecodeSessionStarted(body); err == nil {
			return p.Timestamp, true
		}
	case Stopped:
		if p, err := DecodeStopped(body); err == nil {
			return p.Timestamp, true
		}
	case RateLimited:
		if p, err := DecodeRateLimited(body); err == nil {
			return p.Timestamp, true
		}
	case SwitchRequested:
		if p, err := DecodeSwitchRequested(body); err == nil {
			return p.Timestamp, true
		}
	case TurnFailed:
		if p, err := DecodeTurnFailed(body); err == nil {
			return p.Timestamp, true
		}
	case PromptSubmitted:
		if p, err := DecodePromptSubmitted(body); err == nil {
			return p.Timestamp, true
		}
	}
	return t, false
}
