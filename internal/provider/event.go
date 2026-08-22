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
// cux produces six of the fifteen kinds named here for Claude. Two of
// those six are judgements rather than observations, and one is not a
// Claude event at all — cux writing to itself. The other nine cux does
// not produce, and Emission records which is which, so a consumer
// degrades knowingly instead of trusting a value that was guessed.
//
// Two of the nine deserve naming, because they are absent for a reason
// that could change tomorrow rather than a structural one: Claude Code
// has SessionEnd and SubagentStop hooks, and cux does not register
// them. That is a registration gap, not a capability gap, and recording
// them as producible would have been recording an intention.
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

	// EmitOriginated: cux itself produced this. The provider neither
	// reported it nor implied it; the event is attributed to the
	// provider only because it concerns that provider's session.
	//
	// Distinct from Inferred, which is cux reading the provider's own
	// output and drawing a conclusion. Nothing is being read here.
	// SwitchRequested is the case: all five of its producers are cux
	// writing to itself, and one of them is a SEPARATE PROCESS
	// (`cux force-switch`) signalling a wrapper while the wrapped
	// runtime sits idle. Calling that an observation would attribute to
	// the provider something it had no part in — the exact fabrication
	// this model exists to refuse.
	EmitOriginated

	// EmitInferred: cux synthesises this from the provider's own output.
	// It is a judgement, and it can be wrong.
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
	case EmitOriginated:
		return "originated"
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

	// Target names the account a control request is asking for, when the
	// event is one. Empty otherwise.
	//
	// Carried rather than discarded because it is the entire content of
	// a switch request — without it the event says only that somebody
	// wants a switch — and because an account identifier is not
	// provider-specific detail, it is the thing this vocabulary exists
	// to make portable.
	Target string

	// Detail is the provider's own text behind an inferred event: the
	// prose a judgement was read from.
	//
	// Dropping it would defeat the point of marking events inferred. A
	// consumer told "this is a judgement" and denied the evidence cannot
	// weigh it, which is the whole use of the distinction.
	Detail string

	// Resumed distinguishes a session that was picked up again from one
	// that started fresh. Both providers make this distinction and the
	// kind name alone cannot express it.
	Resumed bool

	// ResumePrompt is text the requester wants delivered as the first
	// prompt after work resumes.
	//
	// Carried, after Phase 4 deliberately dropped it as "a cux-minted
	// string chosen at consumption time". That was wrong about where it
	// is chosen: it is minted by the hook that intercepts a prompt
	// before a threshold swap and travels in the signal, and it is the
	// entire difference between "the user asked to switch" and "cux took
	// the user's prompt away and owes it back". Dropping it deletes the
	// prompt the user typed.
	//
	// Not folded into Detail. Detail is prose a judgement was read from,
	// shown to a human; this is input to replay into a model. A consumer
	// that confused them would either print a prompt as a reason or
	// replay a reason as a prompt.
	ResumePrompt string

	// Dispatched records that a submitted prompt was passed to the
	// runtime rather than handled by cux itself.
	//
	// This is the StartsTurn flag, carried under a name that says what
	// it knows. It must never be read as "a turn started" — that is the
	// promotion TurnBoundaries exists to refuse — but it is real
	// information about the prompt, and it is the only input to idle
	// migration, so discarding it would delete a behavior rather than
	// avoid a mistake.
	Dispatched bool
}

// Emission reports how this provider produces this kind.
//
// A method rather than a field. As a field it carried no information not
// already in (Provider, Kind), it could be set to anything by a struct
// literal, and Valid had to defend against that — which meant the
// fabrication was DETECTED when someone remembered to validate, rather
// than impossible. It also made an event's validity depend on a mutable
// package-level table, so a stored event would silently become invalid
// the day a classification changed.
func (e Event) Emission() Emission { return Emits(e.Provider, e.Kind) }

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

	// The Stop hook fires only on success, so this covers half the
	// turn-outcome space. A turn that fails reports through a different
	// hook, and one that is interrupted reports through neither.
	// Observed describes the PROVENANCE — Claude's own hook, relayed —
	// not the coverage of the kind.
	TurnCompleted: EmitObserved,

	// Reconstructed by matching prose in an error message against a
	// tiered substring list. Conservative, but a judgement.
	TurnFailed:        EmitInferred,
	CapacityExhausted: EmitInferred,

	// cux writing to itself. Every producer is a cux code path — an
	// intercepted slash command, an unconfirmed in-place swap, or
	// `cux force-switch` from a different process entirely. Claude
	// reports nothing.
	SwitchRequested: EmitOriginated,
}

// codexEmissions is empty, and that is the honest answer.
//
// Emits asks what cux CAN PRODUCE, and cux has no Codex event source at
// all — no subscription, no reader, nothing. An earlier version listed
// every kind as EmitObserved on the grounds that Codex's protocol
// reports them, which contradicted the capability model fifty lines
// away: it deliberately marks the same things RuntimeProbed rather than
// Supported, because whether a given build exposes a given notification
// is unknown until something asks. A consumer would have got opposite
// answers from Capabilities and from Emits.
//
// What Codex's protocol offers belongs in the capability model, which is
// where a probe would resolve it. This table records production, and cux
// produces nothing.
var codexEmissions = map[EventKind]Emission{}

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
	if e.Kind == "" {
		return fmt.Errorf("event: event has no kind")
	}
	if !e.Provider.Known() {
		return fmt.Errorf("event: %s event names no known provider", e.Kind)
	}
	// A provider that cannot produce a kind has not produced one. With
	// Emission derived rather than stored, this is the only fabrication
	// left to refuse.
	if e.Emission() == EmitNever {
		return fmt.Errorf("event: %s cannot emit %s", e.Provider, e.Kind)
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
	if source == "" {
		return Event{}, fmt.Errorf("event: %s %s has no source", id, kind)
	}
	if at.IsZero() {
		// A zero time is not "unknown", it is the year 1. Any consumer
		// computing an age from it gets two millennia, which fires every
		// staleness and idle threshold at once — the opposite of the
		// codebase's rule that an unverifiable reading means do nothing.
		return Event{}, fmt.Errorf("event: %s %s has no timestamp", id, kind)
	}
	e := Event{Kind: kind, Provider: id, At: at, Source: source}
	if err := e.Valid(); err != nil {
		return Event{}, err
	}
	return e, nil
}

// WithSession returns a copy carrying a session reference.
func (e Event) WithSession(s SessionRef) Event { e.Session = s; return e }

// WithAccount returns a copy carrying an account reference.
func (e Event) WithAccount(a AccountRef) Event { e.Account = a; return e }
