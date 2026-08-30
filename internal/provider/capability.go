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

	// ResumeByRelaunch: continue a previous session by starting the
	// runtime again and replaying its transcript from disk.
	//
	// Split from ResumeLiveSession for the same reason Interrupt is
	// split. This one destroys and rebuilds the process: in-memory state
	// is gone, connections are re-established, and there is a cold
	// start. A caller that assumed the session survived is wrong.
	ResumeByRelaunch Capability = "resume_by_relaunch"

	// ResumeLiveSession: reattach to a session that is still running.
	ResumeLiveSession Capability = "resume_live_session"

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

	// TypedEvents: receive lifecycle events from a live event stream the
	// runtime pushes.
	//
	// Narrower than "structured", deliberately. Claude's hooks deliver
	// typed JSON, so a looser reading would make this Supported — but
	// each hook is a separate subprocess invocation of cux with a
	// timeout, not a subscription. What a stream gives that hooks cannot
	// is events the runtime chose to send, in order, without cux having
	// registered for each one in advance and without a per-event process
	// budget.
	TypedEvents Capability = "typed_events"

	// TypedFailures: distinguish failure causes from a typed value
	// rather than by matching error text.
	TypedFailures Capability = "typed_failures"

	// TurnBoundaries: observe a turn STARTING, not merely ending.
	//
	// Deliberately separate from TypedEvents: a runtime can report turn
	// ends and not turn starts, and conflating them would let a consumer
	// assume a start it will never receive.
	//
	// Claude does not have this, and the near-miss is worth spelling out
	// because it reads like it does. cux tracks a StartsTurn flag and
	// the wrapper keeps a turnInFlight bit from it — but StartsTurn is
	// set at prompt-submit time and means "the hook did not handle this
	// prompt itself", i.e. cux's PREDICTION that a turn should follow.
	// A permission denial, an error before the model is reached, or the
	// user pressing escape all falsify it, and nothing corrects it. A
	// prediction made before the model sees anything is not an
	// observation that the model began.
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

	// EnumerateOwnSessions: list the sessions CUX launched.
	//
	// Not the same question as EnumerateRuntimeSessions, and the
	// difference is a subset, not a detail: a runtime started outside
	// cux is invisible here. A caller told "the runtime's sessions" and
	// handed this would conclude a user has none.
	EnumerateOwnSessions Capability = "enumerate_own_sessions"

	// EnumerateRuntimeSessions: ask the runtime for every session it
	// knows about, including ones cux never started.
	EnumerateRuntimeSessions Capability = "enumerate_runtime_sessions"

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

	// ConfigGated: cux implements this, and whether it is available
	// right now depends on local configuration or how cux was invoked.
	//
	// Answerable synchronously by reading config — no I/O against the
	// runtime, no failure mode. Kept distinct from RuntimeProbed so a
	// caller can tell a cheap local lookup from an RPC to an unknown
	// binary version.
	ConfigGated

	// RuntimeProbed: whether this works cannot be known statically. It
	// depends on the installed binary's version or surface, and only
	// asking that binary can answer.
	//
	// A distinct state rather than an optimistic Supported because the
	// honest answer to "can this provider do X?" is sometimes "ask it".
	//
	// NOTE: still nothing resolves this state. codex.Features can ask a
	// Codex binary which of ITS OWN features are present, but no mapping
	// exists from a Codex feature name to a Capability here, so no
	// RuntimeProbed entry has yet been turned into an answer. The oracle
	// is built and the bridge is not. Until it is, this state records an
	// intention, which is the safe direction and remains deliberate.
	RuntimeProbed

	// Unresolved: a probe was needed and did not produce an answer —
	// because it failed, timed out, or could not be run at all.
	//
	// Distinct from Unsupported, which is the zero value and therefore
	// also means "nobody classified this". Both answer false to Has, so
	// the two are equivalent to a caller deciding whether to DO
	// something — the distinction is for callers reporting what cux
	// knows. "cux could not ask this binary" and "this binary does not
	// have it" are different sentences, and printing the second when the
	// first is true is a lie about the machine.
	//
	// A failed probe must never become Supported. That is the whole
	// reason this state exists rather than falling back to an optimistic
	// default.
	//
	// Not named Unknown: that is already the zero ID, and a provider
	// package where Unknown means two things is one rename away from a
	// caller comparing the wrong pair.
	Unresolved
)

func (s Support) String() string {
	switch s {
	case Supported:
		return "supported"
	case ConfigGated:
		return "config-gated"
	case RuntimeProbed:
		return "runtime-probed"
	case Unresolved:
		return "unresolved"
	default:
		return "unsupported"
	}
}

// CapabilitySet records what one provider can do.
type CapabilitySet map[Capability]Support

// Has reports whether the capability is established as available.
//
// Fail-closed on every unknown: a capability absent from the set, one
// gated on configuration, and one needing a probe all answer false.
//
// # When false is NOT the safe answer
//
// Has is safe wherever absence means "do less". It is unsafe wherever
// absence routes to a MORE destructive fallback, and this vocabulary
// creates exactly that shape:
//
//	if caps.Has(InterruptTurn) { interruptTheTurn() } else { killTheProcess() }
//
// An unprobed InterruptTurn answers false, so cux kills a session it
// meant to interrupt — reintroducing through Has the very confusion the
// two-name split exists to prevent. The same applies to
// SubagentVisibility, where false means killing without enumerating
// live children.
//
// A caller whose fallback is more destructive than the capability must
// branch on Support, not on Has.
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
		UsagePolling: Supported,

		// cux implements the in-place path and reaches it from two live
		// call sites. Supported states that cux implements it — NOT that
		// cux can prove it took effect, which is a different claim and
		// the reason AdoptionProbe is absent below.
		//
		// Its soundness rests on Claude Code re-reading credentials per
		// request, which is documented nowhere upstream and is tracked
		// as an open experiment. The verified-swap contract is what
		// contains that risk: Claude's verifier reaches VerifyPersisted
		// and no further, so cux knows it is asserting application from
		// disk evidence rather than from adoption.
		InPlaceCredentialSwap: Supported,
		RestartSwap:           Supported,

		ResumeByRelaunch: Supported,
		BlockPrompt:      Supported,
		InterruptProcess: Supported,

		// cux's own registry of the sessions it launched. Deliberately
		// NOT EnumerateRuntimeSessions: a claude started outside cux is
		// invisible to it.
		EnumerateOwnSessions: Supported,

		// Attach runs claude on a wrapper-owned PTY, which taxes every
		// session, so it is off by default. Availability is a fact about
		// this installation's configuration AND its invocation — a
		// non-TTY stdin disables attach whatever the config says.
		LocalAttach:      ConfigGated,
		InjectKeystrokes: ConfigGated,

		// Everything else is absent rather than declared unsupported.
		//
		// Two absences are worth naming because they look wrong:
		//
		// InjectContext. cux does write additionalContext, but exactly
		// once, behind four conjunctive gates, with a hard-wired
		// exhaustion notice. There is no API a caller can invoke to
		// inject anything. Declaring the capability would promise a
		// mechanism that does not exist.
		//
		// AdoptionProbe. No way to ask a running claude which account it
		// is using was found in hook payloads, the statusLine payload,
		// transcript lines, session files, or the process environment.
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
		// The one structural fact, and the only entry stated as fact:
		// Codex caches auth at construction and explicitly rejects an
		// on-disk credential naming a different account, so an in-place
		// swap cannot work. This is a property of the runtime, not of a
		// version or a build.
		InPlaceCredentialSwap: Unsupported,

		// NOT Supported, despite it being how Codex would have to adopt
		// credentials. Supported means "cux has an implementation and it
		// is reachable", and cux has none — declaring it here made this
		// the single Codex entry reading Has() true, which is exactly
		// what would route a future caller around VerifierFor and into
		// Claude's restart path.
		//
		// It is also not merely unimplemented but unproven: Codex's
		// refresh tokens rotate and are single-use, so a captured
		// credential dies the moment the live process refreshes, and
		// whether a resumed thread adopts a swapped account at all is an
		// open question.
		RestartSwap: RuntimeProbed,

		// Answered in Phase 8, by implementation plus proof against the
		// real 0.146.0 binary.
		//
		// codexthreads.Loaded asks a running app-server what threads it
		// holds and is reachable from the runtime; 8G showed a second
		// client gets the same answer for threads it did not create. So
		// cux has an implementation and it works.
		EnumerateRuntimeSessions: Supported,
		// codexruntime.Connect attaches a second client to a running
		// local app-server. 8G proved connections are not exclusive and
		// that the second client sees the first one's threads.
		LocalAttach: Supported,

		// Unresolved, which is a different sentence from RuntimeProbed
		// and is being said here for the first time: a probe RAN and
		// did not settle it.
		//
		// Each of these is implemented in codexthreads and each was put
		// to a real server. Against an empty home resume and fork fail
		// with "no rollout found for thread id" and interrupt with
		// "thread not found" -- local lookups failing, which says the
		// call reaches Codex and says nothing about what it does to a
		// session that exists. Settling that needs a real thread, which
		// needs a turn, which is the one thing Phase 8 may not do.
		ResumeLiveSession: Unresolved,
		SessionFork:       Unresolved,
		InterruptTurn:     Unresolved,
		// SteerTurn is the worked example from #103, and the three
		// sources disagree: the `steer` feature is staged `removed`
		// while reporting enabled TRUE, and `turn/steer` is one of the
		// ninety client requests the app-server accepts. Identifying
		// the flag with the RPC is what CODEXCAP-004 refused to do.
		SteerTurn: Unresolved,

		// Refuted by probe: codex.Resolve turns this Unsupported
		// because 0.146.0 stages `remote_control` as removed. Declared
		// RuntimeProbed rather than left absent so the answer is
		// STATED -- an absent key is Unsupported by the zero value,
		// which reads the same and means nothing.
		RemoteAttach: RuntimeProbed,

		UsagePolling:        RuntimeProbed,
		TypedEvents:         RuntimeProbed,
		TypedFailures:       RuntimeProbed,
		TurnBoundaries:      RuntimeProbed,
		HumanPresence:       RuntimeProbed,
		SubagentVisibility:  RuntimeProbed,
		TokenUsageReporting: RuntimeProbed,
		InjectContext:       RuntimeProbed,
		BlockPrompt:         RuntimeProbed,
		ResetCredit:         RuntimeProbed,
	}
}

// AllCapabilities lists every capability cux names, sorted, for
// diagnostics and tests.
func AllCapabilities() []Capability {
	all := []Capability{
		UsagePolling, InPlaceCredentialSwap, RestartSwap,
		ResumeByRelaunch, ResumeLiveSession, SessionFork,
		InterruptProcess, InterruptTurn, InjectKeystrokes, SteerTurn,
		InjectContext, BlockPrompt, TypedEvents, TypedFailures,
		TurnBoundaries, HumanPresence, SubagentVisibility,
		TokenUsageReporting, LocalAttach, RemoteAttach,
		EnumerateOwnSessions, EnumerateRuntimeSessions, AdoptionProbe,
		ResetCredit,
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	return all
}
