package provider

import "sort"

// Capabilities.
//
// A capability answers "can this provider do X?". It does not do X, and
// it does not describe how. Behavior lives with the provider; this is
// vocabulary for asking.
//
// # Names are the whole design
//
// The temptation in a capability model is to give two providers a shared
// name for things that merely sound alike, and the result is worse than
// having no model: a caller written against one meaning issues the
// other. Two concrete cases cux already has to get right.
//
// Interrupt. Claude's is a SIGINT to a process — the turn dies because
// the process dies. Codex's is a turn-scoped request that leaves the
// session running. A caller written for the second issuing the first
// kills the session it meant to interrupt. So they are two capabilities,
// InterruptProcess and InterruptTurn, and nothing named plain
// "Interrupt" exists to be reached for.
//
// Steer. Claude's is raw bytes written into a PTY, blind, with no
// acknowledgement. Codex's is a message-level request guarded by a
// compare-and-swap on a turn id. One cannot fail on a race; the other
// exists to. InjectKeystrokes and SteerTurn.
//
// # Absence, not stubs
//
// A capability a provider lacks is absent from its set. There is no
// "supported but returns ErrUnsupported" state, because that is the
// lowest-common-denominator interface this design exists to avoid.
type Capability string

const (
	// UsagePolling: fetch rate-limit utilisation for an account over
	// plain HTTP, without a running session.
	UsagePolling Capability = "usage_polling"

	// InPlaceCredentialSwap: change the account a RUNNING session uses
	// by rewriting credentials, with no restart and no lost context.
	//
	// This is the strongest actuation cux has and it is not portable:
	// it requires a runtime that re-reads its credentials per request.
	// A runtime that caches auth at construction cannot offer it, and
	// pretending otherwise produces a swap that reports success while
	// every request still goes to the old account.
	InPlaceCredentialSwap Capability = "in_place_credential_swap"

	// RestartSwap: change accounts by stopping the runtime, rewriting
	// credentials, and starting it again.
	RestartSwap Capability = "restart_swap"

	// SessionResume: reattach to a previous session by its native id.
	SessionResume Capability = "session_resume"

	// SessionFork: branch a session, leaving the original intact.
	SessionFork Capability = "session_fork"

	// InterruptProcess: stop the current turn by signalling the process.
	// The session does not survive. See the note above.
	InterruptProcess Capability = "interrupt_process"

	// InterruptTurn: stop the current turn while the session keeps
	// running. See the note above.
	InterruptTurn Capability = "interrupt_turn"

	// InjectKeystrokes: write raw bytes to the runtime's terminal. Blind
	// — no acknowledgement, no turn awareness.
	InjectKeystrokes Capability = "inject_keystrokes"

	// SteerTurn: add to an in-flight turn through a typed request,
	// guarded against racing the turn it targets.
	SteerTurn Capability = "steer_turn"

	// InjectContext: supply text a session sees without it costing the
	// user a turn.
	InjectContext Capability = "inject_context"

	// BlockPrompt: intercept a user's prompt before the runtime acts on
	// it.
	BlockPrompt Capability = "block_prompt"

	// TypedEvents: receive lifecycle events as structured messages
	// rather than reconstructing them from side effects and prose.
	TypedEvents Capability = "typed_events"

	// TypedFailures: distinguish failure causes from a typed value
	// rather than by matching error text.
	TypedFailures Capability = "typed_failures"

	// TurnBoundaries: observe a turn STARTING, not merely ending.
	//
	// Deliberately separate from TypedEvents: a runtime can report turn
	// ends and not turn starts, which is exactly cux's Claude situation,
	// and conflating them would let a consumer assume a start it will
	// never receive.
	TurnBoundaries Capability = "turn_boundaries"

	// HumanPresence: observe that a session is waiting on a person,
	// rather than inferring it from elapsed time.
	HumanPresence Capability = "human_presence"

	// SubagentVisibility: enumerate a session's child agents.
	SubagentVisibility Capability = "subagent_visibility"

	// TokenUsageReporting: receive token counts as the runtime spends
	// them, as opposed to polled percentages.
	TokenUsageReporting Capability = "token_usage_reporting"

	// LocalAttach: mirror a running session into another terminal on the
	// same machine.
	LocalAttach Capability = "local_attach"

	// RemoteAttach: the same, from another machine.
	RemoteAttach Capability = "remote_attach"

	// SessionRegistry: enumerate the runtime's live sessions.
	SessionRegistry Capability = "session_registry"

	// AdoptionProbe: ask a RUNNING session which account it is actually
	// using.
	//
	// The capability cux most wants and does not have for Claude. Its
	// absence is why a Claude swap can be verified no further than "the
	// credentials on disk are the ones we wrote".
	AdoptionProbe Capability = "adoption_probe"

	// ResetCredit: redeem a reset of a rate-limit window instead of
	// waiting for it.
	ResetCredit Capability = "reset_credit"
)

// Support is how firmly a capability is established for a provider.
type Support int

const (
	// Unsupported is the zero value. A capability nobody has classified
	// is unsupported, which is the safe direction: a caller cannot gain
	// a capability by the model forgetting to mention it.
	Unsupported Support = iota

	// Supported: cux has an implementation and it is reachable.
	Supported

	// RuntimeProbed: whether this works cannot be known statically. It
	// depends on the installed version, on configuration, or on
	// something only a live check can answer.
	//
	// A distinct state rather than an optimistic Supported because the
	// honest answer to "can this provider do X?" is sometimes "ask it".
	// Has treats it as false, so a caller that does not probe gets the
	// safe answer.
	RuntimeProbed
)

func (s Support) String() string {
	switch s {
	case Supported:
		return "supported"
	case RuntimeProbed:
		return "runtime-probed"
	default:
		return "unsupported"
	}
}

// CapabilitySet records what one provider can do.
type CapabilitySet map[Capability]Support

// Has reports whether the capability is established as available.
//
// Fail-closed on both unknowns: a capability that is not in the set, and
// one whose truth needs a runtime probe, both answer false. A caller that
// wants to distinguish "no" from "ask" uses Support.
func (c CapabilitySet) Has(cap Capability) bool {
	return c[cap] == Supported
}

// Support returns how firmly the capability is established.
func (c CapabilitySet) Support(cap Capability) Support { return c[cap] }

// Capabilities returns what cux can do for a provider.
//
// An unknown provider gets an empty set rather than an error: asking
// what an unrecognised provider can do has an answer, and it is
// "nothing". The dispatch that must fail loudly is choosing a swap
// verifier, not asking a question.
func Capabilities(id ID) CapabilitySet {
	switch id {
	case Claude:
		return claudeCapabilities()
	case Codex:
		return codexCapabilities()
	default:
		return CapabilitySet{}
	}
}

// claudeCapabilities is what cux has actually implemented for Claude and
// can reach from a real entry point. Nothing aspirational.
func claudeCapabilities() CapabilitySet {
	return CapabilitySet{
		UsagePolling:          Supported,
		InPlaceCredentialSwap: Supported,
		RestartSwap:           Supported,
		SessionResume:         Supported,
		InjectContext:         Supported,
		BlockPrompt:           Supported,
		InterruptProcess:      Supported,
		SessionRegistry:       Supported,

		// Attach runs claude on a wrapper-owned PTY, which taxes every
		// session, so it is off by default. Whether a session can be
		// mirrored or typed into is therefore a fact about this
		// installation's configuration, not about Claude.
		LocalAttach:      RuntimeProbed,
		InjectKeystrokes: RuntimeProbed,

		// Everything else is absent rather than listed as unsupported.
		// Notably AdoptionProbe: no way to ask a running claude which
		// account it is using was found in hook payloads, the statusLine
		// payload, transcript lines, session files, or the process
		// environment.
	}
}

// codexCapabilities is declarative metadata only. No Codex behavior
// exists in cux, and none is implied by this.
//
// Only two entries are stated as fact, and both are structural rather
// than observed-once: Codex caches auth at construction and explicitly
// rejects an on-disk credential naming a different account, so it cannot
// swap in place and must restart. Everything else a Codex integration
// would rely on — typed events, turn boundaries, interrupt, steer,
// subagents, presence — is real in the protocol but gated by the
// installed binary's stability surface, which differs between versions
// and is discoverable only by asking that binary. Those are
// RuntimeProbed, not Supported, and will stay that way until something
// probes them.
func codexCapabilities() CapabilitySet {
	return CapabilitySet{
		InPlaceCredentialSwap: Unsupported,
		RestartSwap:           Supported,

		UsagePolling:        RuntimeProbed,
		SessionResume:       RuntimeProbed,
		SessionFork:         RuntimeProbed,
		InterruptTurn:       RuntimeProbed,
		SteerTurn:           RuntimeProbed,
		TypedEvents:         RuntimeProbed,
		TypedFailures:       RuntimeProbed,
		TurnBoundaries:      RuntimeProbed,
		HumanPresence:       RuntimeProbed,
		SubagentVisibility:  RuntimeProbed,
		TokenUsageReporting: RuntimeProbed,
		SessionRegistry:     RuntimeProbed,
		InjectContext:       RuntimeProbed,
		BlockPrompt:         RuntimeProbed,
		LocalAttach:         RuntimeProbed,
		ResetCredit:         RuntimeProbed,
	}
}

// AllCapabilities lists every capability cux names, sorted, for
// diagnostics and tests.
func AllCapabilities() []Capability {
	all := []Capability{
		UsagePolling, InPlaceCredentialSwap, RestartSwap, SessionResume,
		SessionFork, InterruptProcess, InterruptTurn, InjectKeystrokes,
		SteerTurn, InjectContext, BlockPrompt, TypedEvents, TypedFailures,
		TurnBoundaries, HumanPresence, SubagentVisibility,
		TokenUsageReporting, LocalAttach, RemoteAttach, SessionRegistry,
		AdoptionProbe, ResetCredit,
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	return all
}
