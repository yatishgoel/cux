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

	if got := claude.Support(LocalAttach); got != RuntimeProbed {
		t.Fatalf("LocalAttach support = %v, want runtime-probed", got)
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

// CAP-003: Claude declares only what cux has implemented.
//
// The list is asserted exactly, in both directions, so a capability
// cannot be advertised without an implementation behind it and an
// implemented one cannot quietly go unlisted.
func TestClaudeDeclaresOnlyWhatIsImplemented(t *testing.T) {
	want := map[Capability]Support{
		UsagePolling:          Supported,
		InPlaceCredentialSwap: Supported,
		RestartSwap:           Supported,
		SessionResume:         Supported,
		InjectContext:         Supported,
		BlockPrompt:           Supported,
		InterruptProcess:      Supported,
		SessionRegistry:       Supported,
		LocalAttach:           RuntimeProbed,
		InjectKeystrokes:      RuntimeProbed,
	}
	got := Capabilities(Claude)

	for c, w := range want {
		if got[c] != w {
			t.Errorf("Claude %s = %v, want %v", c, got[c], w)
		}
	}
	for c, s := range got {
		if _, ok := want[c]; !ok {
			t.Errorf("Claude declares %s = %v, which is not in the implemented list", c, s)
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
	if got := codex.Support(RestartSwap); got != Supported {
		t.Errorf("Codex RestartSwap = %v; a restart is how it adopts credentials", got)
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

	// And no Codex capability may report Has() true beyond the one
	// structural Supported, since cux implements no Codex behavior.
	for _, c := range AllCapabilities() {
		if c == RestartSwap {
			continue
		}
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
