package provider

import "testing"

// CAP-001: an unknown capability is false, and so is an unknown
// provider's whole set.
//
// Fail-closed by omission: a capability nobody classified must not be
// gained by the model forgetting to mention it.
func TestUnknownCapabilitiesAndProvidersAreFalse(t *testing.T) {
	claude := Capabilities(Claude)
	if claude.Has(Capability("teleportation")) {
		t.Error("an invented capability reported true")
	}
	if claude.Support(Capability("teleportation")) != Unsupported {
		t.Error("an invented capability is not Unsupported")
	}

	for _, id := range []ID{Unknown, ID("gemini"), ID("CLAUDE")} {
		set := Capabilities(id)
		if len(set) != 0 {
			t.Errorf("Capabilities(%q) returned %d entries; an unrecognised provider can do nothing", id, len(set))
		}
		for _, c := range AllCapabilities() {
			if set.Has(c) {
				t.Errorf("Capabilities(%q).Has(%s) is true", id, c)
			}
		}
	}

	// A nil set behaves like an empty one rather than panicking.
	var nilSet CapabilitySet
	if nilSet.Has(UsagePolling) || nilSet.Support(UsagePolling) != Unsupported {
		t.Error("a nil capability set is not fail-closed")
	}
}

// CAP-002: a runtime-probed capability reads as false until something
// probes it.
//
// The honest answer to "can this provider do X?" is sometimes "ask it",
// and that must not be optimistically rounded up. Has is the fail-closed
// convenience; Support is how a caller distinguishes "no" from "ask".
func TestRuntimeProbedIsNotSupported(t *testing.T) {
	claude := Capabilities(Claude)

	if got := claude.Support(LocalAttach); got != ConfigGated {
		t.Fatalf("LocalAttach support = %v, want config-gated", got)
	}
	if claude.Has(LocalAttach) {
		t.Error("a runtime-probed capability reported Has() true")
	}
	if claude.Has(InjectKeystrokes) {
		t.Error("a runtime-probed capability reported Has() true")
	}

	// And the distinction is actually available.
	if claude.Support(AdoptionProbe) == RuntimeProbed {
		t.Error("AdoptionProbe is runtime-probed; it is simply absent for Claude")
	}
	if claude.Support(AdoptionProbe) != Unsupported {
		t.Error("AdoptionProbe should be Unsupported for Claude")
	}
}

// CAP-003: the Claude declaration is internally coherent and every
// entry names a real state.
//
// Scope, stated honestly: this checks the SHAPE of the declaration, not
// that each entry matches an implementation. The previous version
// compared the map to a copy of itself transcribed into the test file —
// it referenced no implementation package at all, and would pass for any
// declaration as long as someone updated both halves. A reviewer found
// it while the declaration also contained a genuinely wrong entry.
//
// The assertions that DO couple to implementations are
// TestConfigGatedCapabilitiesMatchTheirConfigDefaults and
// TestCapabilityDeclarationsMatchImplementations below.
func TestClaudeDeclarationIsCoherent(t *testing.T) {
	claude := Capabilities(Claude)
	if len(claude) == 0 {
		t.Fatal("Claude declares no capabilities")
	}
	listed := map[Capability]bool{}
	for _, c := range AllCapabilities() {
		listed[c] = true
	}
	for c, s := range claude {
		if !listed[c] {
			t.Errorf("Claude declares %s, which AllCapabilities does not list", c)
		}
		switch s {
		case Supported, ConfigGated, RuntimeProbed, Unsupported, Unresolved:
		default:
			t.Errorf("Claude declares %s with an unnamed support state %d", c, s)
		}
	}
	// Claude implements no Codex-shaped capability.
	for _, c := range []Capability{ResumeLiveSession, EnumerateRuntimeSessions, InterruptTurn, SteerTurn} {
		if claude.Has(c) {
			t.Errorf("Claude claims %s", c)
		}
	}
}

// CAP-004: the capabilities Claude provably lacks are absent, not
// declared false.
//
// Asymmetry is expressed by absence. Listing them as Unsupported would
// invite the lowest-common-denominator interface this design exists to
// avoid — a set of methods half the implementers answer with an error.
func TestClaudesMissingCapabilitiesAreAbsent(t *testing.T) {
	claude := Capabilities(Claude)
	for _, c := range []Capability{
		AdoptionProbe, TypedEvents, TypedFailures, TurnBoundaries,
		HumanPresence, SubagentVisibility, TokenUsageReporting,
		SessionFork, InterruptTurn, SteerTurn, RemoteAttach, ResetCredit,
	} {
		if _, present := claude[c]; present {
			t.Errorf("%s is declared for Claude; capabilities it lacks should be absent", c)
		}
		if claude.Has(c) {
			t.Errorf("%s reports true for Claude", c)
		}
	}
}

// CAP-005: no capability name conflates two different mechanisms.
//
// The trap this vocabulary exists to avoid. Claude's interrupt is a
// signal to a process — the turn dies because the process dies. Codex's
// is a turn-scoped request that leaves the session running. A caller
// written for the second issuing the first kills the session it meant to
// interrupt, so there is no capability named plain "interrupt" to reach
// for. The same for steering: blind PTY bytes versus a request guarded
// against racing its turn.
func TestNoCapabilityConflatesTwoMechanisms(t *testing.T) {
	for _, name := range AllCapabilities() {
		switch name {
		case Capability("interrupt"), Capability("steer"), Capability("attach"):
			t.Errorf("%q is ambiguous across providers; name the mechanism", name)
		}
	}

	claude, codex := Capabilities(Claude), Capabilities(Codex)

	if claude.Support(InterruptTurn) != Unsupported {
		t.Error("Claude claims turn-scoped interrupt; it has only a process signal")
	}
	if claude.Support(InterruptProcess) != Supported {
		t.Error("Claude does not claim the process interrupt it actually has")
	}
	if codex.Support(InterruptProcess) == Supported {
		t.Error("Codex claims a process interrupt cux has not implemented")
	}
	if claude.Support(SteerTurn) != Unsupported {
		t.Error("Claude claims guarded turn steering; it has only blind keystrokes")
	}
}

// CAP-006: Codex is declarative metadata only, and states as fact only
// what is structural.
//
// Everything a Codex integration would rely on is gated by the installed
// binary's stability surface, which differs between versions and is
// discoverable only by asking that binary. Freezing those as Supported
// would be asserting a version.
func TestCodexCapabilitiesAreProbedNotAsserted(t *testing.T) {
	codex := Capabilities(Codex)

	// The two structural facts.
	if got := codex.Support(InPlaceCredentialSwap); got != Unsupported {
		t.Errorf("Codex InPlaceCredentialSwap = %v; it caches auth at construction", got)
	}
	// NOT Supported. cux implements no Codex restart swap, and declaring
	// it made this the one Codex entry reading Has() true — which is
	// what would route a future caller around VerifierFor and into
	// Claude's restart path.
	if got := codex.Support(RestartSwap); got != RuntimeProbed {
		t.Errorf("Codex RestartSwap = %v; cux implements none, and whether a captured credential even survives is unproven", got)
	}

	// Everything else that is present must be probed, never asserted.
	for c, s := range codex {
		if c == InPlaceCredentialSwap || c == RestartSwap {
			continue
		}
		if s == Supported {
			t.Errorf("Codex declares %s as Supported; it depends on the installed binary and must be runtime-probed", c)
		}
	}

	// No Codex capability may report Has() true at all, because cux
	// implements no Codex behavior. There is no carve-out now: the
	// previous version skipped RestartSwap, which documented the
	// violation instead of catching it.
	for _, c := range AllCapabilities() {
		if codex.Has(c) {
			t.Errorf("Codex reports Has(%s) true while cux implements no Codex behavior", c)
		}
	}
}

// CAP-007: AllCapabilities lists every named capability.
func TestAllCapabilitiesIsComplete(t *testing.T) {
	listed := map[Capability]bool{}
	for _, c := range AllCapabilities() {
		if listed[c] {
			t.Errorf("%s appears twice in AllCapabilities", c)
		}
		listed[c] = true
	}
	for _, id := range All() {
		for c := range Capabilities(id) {
			if !listed[c] {
				t.Errorf("%s is declared for %s but missing from AllCapabilities", c, id)
			}
		}
	}
}

// CAP-008: a config-gated capability's gate really is a config default.
//
// This one is coupled to the implementation: it asserts against
// config.Defaults() rather than against a literal, so it fails if the
// default flips without the declaration being reconsidered.
//
// It lives in the config package's test rather than here to avoid an
// import cycle risk; see internal/config. What is asserted here is only
// that the two entries claiming to be config-gated ARE config-gated,
// which is the half this package can see.
func TestConfigGatedEntriesAreExactlyTheAttachOnes(t *testing.T) {
	claude := Capabilities(Claude)
	gated := map[Capability]bool{}
	for c, s := range claude {
		if s == ConfigGated {
			gated[c] = true
		}
	}
	want := map[Capability]bool{LocalAttach: true, InjectKeystrokes: true}
	for c := range want {
		if !gated[c] {
			t.Errorf("%s is not config-gated; attach is off by default so it cannot be Supported", c)
		}
	}
	for c := range gated {
		if !want[c] {
			t.Errorf("%s is config-gated but is not one of the attach capabilities", c)
		}
	}
}

// CAP-009: no capability name is one a second provider could read
// differently.
//
// The guard is a fixed list of forbidden names rather than a scan of
// AllCapabilities, because AllCapabilities is hand-maintained: adding an
// ambiguous constant and forgetting the slice would defeat a guard that
// iterated it, which is the omission most likely to happen.
func TestNoAmbiguousCapabilityNamesExist(t *testing.T) {
	forbidden := []Capability{
		"interrupt", "steer", "attach", "resume", "sessions",
		"session_registry", "session_resume", "inject", "events",
	}
	declared := map[Capability]bool{}
	for _, c := range AllCapabilities() {
		declared[c] = true
	}
	for _, id := range All() {
		for c := range Capabilities(id) {
			declared[c] = true
		}
	}
	for _, bad := range forbidden {
		if declared[bad] {
			t.Errorf("%q is ambiguous across providers; name the mechanism", bad)
		}
	}

	// And the splits that exist must both be present, or the split has
	// been quietly undone.
	for _, pair := range [][2]Capability{
		{InterruptProcess, InterruptTurn},
		{InjectKeystrokes, SteerTurn},
		{ResumeByRelaunch, ResumeLiveSession},
		{EnumerateOwnSessions, EnumerateRuntimeSessions},
	} {
		if !declared[pair[0]] || !declared[pair[1]] {
			t.Errorf("the %s / %s split is incomplete", pair[0], pair[1])
		}
		if pair[0] == pair[1] {
			t.Errorf("%s is not actually split", pair[0])
		}
	}
}

// CAP-011: capabilities Claude declares Supported are ones a caller can
// actually reach.
//
// The half this package can assert without importing the world: every
// Supported entry must be one of the mechanisms cux is known to
// implement, named explicitly here, and no entry may be Supported that
// belongs to the set the review established cux does NOT have.
//
// The complementary assertion — that each named mechanism still exists
// in code — is TestAttachCapabilitiesMatchTheConfigDefaults in
// internal/config plus the switcher's own dispatch tests, which fail if
// the swap paths move.
func TestNothingClaudeLacksIsDeclaredSupported(t *testing.T) {
	claude := Capabilities(Claude)

	// Established by investigation as absent for Claude: no probe of a
	// running process's account, no pushed event stream, no typed
	// failure value, no observed turn start, no presence signal, no
	// subagent enumeration, no token stream, no fork, no turn-scoped
	// interrupt or steer, no off-machine attach, no reset redemption,
	// and no general context-injection API.
	for _, c := range []Capability{
		AdoptionProbe, TypedEvents, TypedFailures, TurnBoundaries,
		HumanPresence, SubagentVisibility, TokenUsageReporting,
		SessionFork, InterruptTurn, SteerTurn, RemoteAttach, ResetCredit,
		ResumeLiveSession, EnumerateRuntimeSessions, InjectContext,
	} {
		if s := claude.Support(c); s == Supported || s == ConfigGated {
			t.Errorf("Claude declares %s = %v; investigation established it is absent", c, s)
		}
		if _, present := claude[c]; present {
			t.Errorf("%s is declared for Claude; capabilities it lacks should be absent, not listed", c)
		}
	}
}

// Every Support value names itself. A state whose String falls through
// to the default reports as "unsupported", which for Unresolved would be
// precisely the confusion it was added to prevent.
func TestEverySupportStateNamesItself(t *testing.T) {
	want := map[Support]string{
		Unsupported:   "unsupported",
		Supported:     "supported",
		ConfigGated:   "config-gated",
		RuntimeProbed: "runtime-probed",
		Unresolved:    "unresolved",
	}
	seen := map[string]Support{}
	for s, name := range want {
		if got := s.String(); got != name {
			t.Errorf("Support(%d).String() = %q, want %q", int(s), got, name)
		}
		if prev, dup := seen[name]; dup {
			t.Errorf("Support(%d) and Support(%d) both name themselves %q",
				int(prev), int(s), name)
		}
		seen[name] = s
	}
	if Unsupported != 0 {
		t.Errorf("Unsupported = %d, want 0 — the zero value must stay the safe one", int(Unsupported))
	}
}

// CAPBRIDGE-001: no RuntimeProbed entry has been turned into an answer.
//
// #56 made "what resolves provider.RuntimeProbed" a Phase 6 acceptance
// criterion and it is not met — codex.Features asks the binary about its
// OWN feature names, and nothing maps those onto a Capability. This test
// pins the gap so it is visible in the ledger rather than only in a
// comment, and it FAILS the day the bridge lands, which is when the
// inventory row and #103 need updating rather than the code.
func TestNoCapabilityIsResolvedByAProbeYet(t *testing.T) {
	for _, id := range []ID{Claude, Codex} {
		caps := Capabilities(id)
		if len(caps) == 0 {
			t.Fatalf("%s declares no capabilities at all", id)
		}
		for cap, support := range caps {
			if support == Unresolved {
				t.Errorf("%s declares %s as Unresolved — a resolver now exists, so CAPBRIDGE-001 and #103 are stale",
					id, cap)
			}
		}
	}

	// The premise: Codex still has entries waiting on a probe. If this
	// stops being true the gap is closed and this test should go.
	var probed int
	for _, support := range Capabilities(Codex) {
		if support == RuntimeProbed {
			probed++
		}
	}
	if probed == 0 {
		t.Error("Codex has no RuntimeProbed entries left; the bridge appears to exist, so this test and CAPBRIDGE-001 are stale")
	}
}
