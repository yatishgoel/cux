package provider

import (
	"fmt"
	"time"
)

// Neutral runtime events.
//
// cux's event model today IS its transport: six PID-namespaced files
// whose presence is the event, polled every 100 ms. A second provider
// pushes typed notifications over a socket. This vocabulary lets both be
// described without pretending they are the same, and it changes no
// transport — Claude keeps writing files.
//
// # The map is not onto, and saying so is the point
//
// The temptation is a complete-looking event list that every provider
// nominally supports, with the gaps filled by whatever is nearest. That
// is worse than an incomplete list, because a consumer cannot tell a
// real observation from a stand-in.
//
// Claude cannot produce seven of the events named here at all, and three
// more it produces only as a judgement rather than an observation. Both
// facts are recorded — see Emission — so a consumer degrades knowingly
// instead of trusting a value that was guessed.
//
// The near-misses are what make this necessary. cux tracks a StartsTurn
// flag, which is tempting to call TurnStarted; it actually means "the
// hook did not handle this prompt itself", a prediction made before the
// model sees anything, falsified by a permission denial or an escape
// keypress and never corrected. And cux measures idle time, which is
// tempting to call AwaitingHuman; it is clock arithmetic over the last
// prompt or turn end, and cannot distinguish a session parked at an
// empty prompt from one whose turn died without a Stop.
type EventKind string

const (
	// SessionStarted: a session began or was resumed.
	SessionStarted EventKind = "session_started"

	// PromptSubmitted: a person submitted a prompt. Says nothing about
	// whether the runtime acted on it.
	PromptSubmitted EventKind = "prompt_submitted"

	// TurnStarted: the model began working. Distinct from
	// PromptSubmitted, which precedes it and may not lead to it.
	TurnStarted EventKind = "turn_started"

	// TurnCompleted: a turn finished successfully.
	TurnCompleted EventKind = "turn_completed"

	// TurnFailed: a turn ended in failure.
	TurnFailed EventKind = "turn_failed"

	// CapacityWarning: the account is approaching a limit.
	CapacityWarning EventKind = "capacity_warning"

	// CapacityExhausted: the account has hit a limit.
	CapacityExhausted EventKind = "capacity_exhausted"

	// SessionEnded: the session is over.
	SessionEnded EventKind = "session_ended"

	// SwitchRequested: something asked cux to change accounts. Covers a
	// person typing /switch and cux escalating to itself; the Source
	// field distinguishes them.
	SwitchRequested EventKind = "switch_requested"

	// AwaitingHuman: the session is blocked on a person.
	AwaitingHuman EventKind = "awaiting_human"

	// TokenUsageUpdated: the runtime reported tokens as it spent them.
	TokenUsageUpdated EventKind = "token_usage_updated"

	// SubagentStarted / SubagentStopped: a child agent's lifecycle.
	SubagentStarted EventKind = "subagent_started"
	SubagentStopped EventKind = "subagent_stopped"

	// ApprovalRequested: the runtime is asking permission for an action.
	ApprovalRequested EventKind = "approval_requested"

	// ConnectionStalled: the runtime has stopped making progress without
	// reporting a failure.
	ConnectionStalled EventKind = "connection_stalled"
)

// Emission records how — or whether — a provider can produce an event.
type Emission int

const (
	// EmitNever is the zero value: this provider cannot produce this
	// event. Not "has not yet"; cannot.
	//
	// Zero-value-is-never means a kind nobody classified is treated as
	// unavailable, which is the safe direction: a consumer cannot come
	// to depend on an event by the model forgetting to mention it.
	EmitNever Emission = iota

	// EmitObserved: the provider reports this, and cux relays it.
	EmitObserved

	// EmitInferred: cux synthesises this from something else. It is a
	// judgement, and it can be wrong.
	//
	// A separate state because the difference is invisible at the point
	// of consumption and material to what a consumer may do. cux's
	// CapacityExhausted for Claude comes from matching prose in an error
	// message against a substring list — the same mechanism that once
	// matched "concurrent subagent limit reached" and restarted healthy
	// sessions. A consumer told that is a judgement can weigh it; one
	// told it is an observation cannot.
	EmitInferred
)

func (e Emission) String() string {
	switch e {
	case EmitObserved:
		return "observed"
	case EmitInferred:
		return "inferred"
	default:
		return "never"
	}
}

// Event is one thing that happened, attributed across providers.
type Event struct {
	Kind EventKind

	// Provider is who this came from. An event with no provider is not
	// attributable — a session id alone is meaningless across providers.
	Provider ID

	// Session is which session, when known. cux's current signals carry
	// a session id on only two of six payloads, so this is legitimately
	// zero much of the time.
	Session SessionRef

	// Account is which account, when known. No signal carries one today;
	// the wrapper re-derives it at consumption time, which is a
	// different instant from when the event occurred.
	Account AccountRef

	// At is when the event occurred, as reported by whatever produced
	// it — not when cux noticed.
	At time.Time

	// Source names the provider-specific origin, for diagnostics: which
	// hook, which notification, which internal path. Never parsed.
	//
	// Deliberately a string and not a payload. Provider-specific data
	// stays provider-specific; flattening a hook payload into a generic
	// map would produce a structure that is neither Claude's nor
	// Codex's and that nothing can validate.
	Source string

	// How this provider produces this kind. Carried on the event so a
	// consumer does not have to look it up to know whether it is being
	// told something or shown something.
	Emission Emission
}

// Emits reports how a provider produces an event kind.
//
// EmitNever for an unknown provider or an unknown kind: both are
// questions with the answer "it does not".
func Emits(id ID, kind EventKind) Emission {
	switch id {
	case Claude:
		return claudeEmissions[kind]
	case Codex:
		return codexEmissions[kind]
	default:
		return EmitNever
	}
}

// claudeEmissions is what cux can actually produce from Claude today.
//
// Everything absent is EmitNever by the zero value, and the absences are
// the informative part:
//
//	TurnStarted         no hook fires when the model begins
//	AwaitingHuman       only clock arithmetic exists
//	TokenUsageUpdated   usage arrives by polling, as percentages
//	SubagentStarted     no hook; the only trace of subagents anywhere
//	SubagentStopped     is a denylist string
//	ApprovalRequested   no permission hook is registered
//	ConnectionStalled   nothing detects a stall; the nearest thing is
//	                    post-mortem prose matching
var claudeEmissions = map[EventKind]Emission{
	SessionStarted:  EmitObserved,
	PromptSubmitted: EmitObserved,
	SwitchRequested: EmitObserved,

	// The Stop hook fires only on success, so this covers half the
	// turn-outcome space. A turn that fails reports through a different
	// hook, and one that is interrupted reports through neither.
	TurnCompleted: EmitObserved,

	// Reconstructed by matching prose in an error message. Tiered and
	// deliberately conservative, but a judgement.
	TurnFailed:        EmitInferred,
	CapacityExhausted: EmitInferred,

	// Not a Claude event at all: cux derives it by polling an HTTP
	// endpoint and comparing against the user's thresholds.
	CapacityWarning: EmitInferred,

	// No hook. cux infers it from the child process exiting, which a
	// crash bypasses entirely.
	SessionEnded: EmitInferred,
}

// codexEmissions is declarative metadata. No Codex event source exists.
//
// Every entry is EmitObserved because Codex's protocol reports these as
// typed notifications rather than leaving them to be reconstructed —
// that is the whole shape of the asymmetry, and the reason a shared
// event vocabulary is worth having. Whether a given build exposes a
// given notification is a capability question, answered by probing, not
// an event-model question.
//
// The two absences are as informative as Claude's: Codex has no
// mid-turn failure hook, so TurnFailed cannot be observed the way
// Claude's is; and nothing on either side detects a stalled connection.
var codexEmissions = map[EventKind]Emission{
	SessionStarted:    EmitObserved,
	PromptSubmitted:   EmitObserved,
	TurnStarted:       EmitObserved,
	TurnCompleted:     EmitObserved,
	CapacityWarning:   EmitObserved,
	CapacityExhausted: EmitObserved,
	SessionEnded:      EmitObserved,
	SwitchRequested:   EmitObserved,
	AwaitingHuman:     EmitObserved,
	TokenUsageUpdated: EmitObserved,
	SubagentStarted:   EmitObserved,
	SubagentStopped:   EmitObserved,
	ApprovalRequested: EmitObserved,
}

// AllEventKinds lists every kind cux names.
func AllEventKinds() []EventKind {
	return []EventKind{
		SessionStarted, PromptSubmitted, TurnStarted, TurnCompleted,
		TurnFailed, CapacityWarning, CapacityExhausted, SessionEnded,
		SwitchRequested, AwaitingHuman, TokenUsageUpdated,
		SubagentStarted, SubagentStopped, ApprovalRequested,
		ConnectionStalled,
	}
}

// Valid reports why an event cannot be used, or nil.
func (e Event) Valid() error {
	if !e.Provider.Known() {
		return fmt.Errorf("event: %s event names no known provider", e.Kind)
	}
	if e.Kind == "" {
		return fmt.Errorf("event: %s event has no kind", e.Provider)
	}
	// The emission is checked against the provider's own table, not
	// against what the event claims. Event has exported fields, so a
	// literal can assert EmitObserved on a kind the provider has no way
	// to observe — which is exactly the fabrication this model exists to
	// prevent, and checking the field against itself would not catch it.
	actual := Emits(e.Provider, e.Kind)
	if actual == EmitNever {
		return fmt.Errorf("event: %s cannot emit %s", e.Provider, e.Kind)
	}
	if e.Emission != actual {
		// Notably this refuses upgrading an inferred event to observed,
		// which is how a judgement would come to be trusted as a report.
		return fmt.Errorf("event: %s %s is %v, but the event claims %v",
			e.Provider, e.Kind, actual, e.Emission)
	}
	return nil
}

// NewEvent builds an event with its emission filled in from the
// provider's own table, and refuses kinds that provider cannot produce.
//
// The constructor exists because Event has exported fields and a literal
// can set Emission to anything — including EmitObserved on a kind the
// provider has no way to observe. Going through here means the emission
// is looked up rather than asserted.
func NewEvent(id ID, kind EventKind, at time.Time, source string) (Event, error) {
	e := Event{
		Kind:     kind,
		Provider: id,
		At:       at,
		Source:   source,
		Emission: Emits(id, kind),
	}
	if err := e.Valid(); err != nil {
		return Event{}, err
	}
	return e, nil
}

// WithSession returns a copy carrying a session reference.
func (e Event) WithSession(s SessionRef) Event { e.Session = s; return e }

// WithAccount returns a copy carrying an account reference.
func (e Event) WithAccount(a AccountRef) Event { e.Account = a; return e }
