package codex

import (
	"context"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// Resolve refutes a capability whose evidencing feature is removed.
//
// The one honest mapping the feature table supports today: 0.146.0
// stages `remote_control` as removed, so nothing cux could implement
// would make RemoteAttach work.
func TestResolveRefutesACapabilityWhoseFeatureIsGone(t *testing.T) {
	probeWith(t, "cat <<'TABLE'\nremote_control                       removed            false\nhooks                                stable             true\nTABLE")

	got, err := Resolve(context.Background(), provider.Capabilities(provider.Codex))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s := got.Support(provider.RemoteAttach); s != provider.Unsupported {
		t.Errorf("RemoteAttach = %v, want Unsupported: remote_control is removed in 0.146.0", s)
	}
}

// Resolve never turns anything into Supported.
//
// The property, stated over the whole set rather than one entry: a
// resolver that can upgrade is a resolver that can answer a question
// about CUX with a fact about CODEX, which is the category error #103
// warned about and the type system cannot catch.
func TestResolveNeverUpgradesACapability(t *testing.T) {
	// A table that says the evidencing feature is present and stable --
	// the most favourable input a probe could produce. Nothing moves up
	// even so.
	probeWith(t, "cat <<'TABLE'\nremote_control                       stable             true\nTABLE")

	declared := provider.Capabilities(provider.Codex)
	got, err := Resolve(context.Background(), declared)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	for c, before := range declared {
		after := got.Support(c)
		if after == before {
			continue
		}
		if after == provider.Supported || after == provider.ConfigGated {
			t.Errorf("Resolve raised %s from %v to %v", c, before, after)
		}
		if before == provider.Supported {
			t.Errorf("Resolve moved %s off Supported to %v; a probe cannot unmake an implementation cux has", c, after)
		}
	}
}

// A probe that cannot run answers Unresolved, never Unsupported.
//
// "cux could not ask" and "Codex does not have it" are different
// sentences, and only one of them is true when the binary is missing.
func TestResolveWithNoBinaryAnswersUnresolved(t *testing.T) {
	t.Setenv(EnvBin, "")
	t.Setenv("PATH", t.TempDir())

	declared := provider.CapabilitySet{provider.RemoteAttach: provider.RuntimeProbed}
	got, err := Resolve(context.Background(), declared)
	if err == nil {
		t.Fatal("Resolve found a binary where there is none")
	}
	if s := got.Support(provider.RemoteAttach); s != provider.Unresolved {
		t.Errorf("RemoteAttach with no binary = %v, want Unresolved", s)
	}
}

// Resolve does not add a capability the declaration left out.
//
// Adding a key would make a capability APPEAR because a probe ran,
// which is the upgrade direction in a different disguise.
func TestResolveDoesNotAddCapabilities(t *testing.T) {
	probeWith(t, "cat <<'TABLE'\nremote_control                       removed            false\nTABLE")

	got, err := Resolve(context.Background(), provider.CapabilitySet{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("Resolve invented %d entries from an empty declaration: %v", len(got), got)
	}
}

// Resolve returns a copy.
//
// The declaration is the same for every installation; this answer is
// not, and a resolver that wrote through would make one machine's probe
// everybody's declaration for the life of the process.
func TestResolveDoesNotMutateTheDeclaration(t *testing.T) {
	probeWith(t, "cat <<'TABLE'\nremote_control                       removed            false\nTABLE")

	declared := provider.CapabilitySet{provider.RemoteAttach: provider.RuntimeProbed}
	if _, err := Resolve(context.Background(), declared); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got := declared[provider.RemoteAttach]; got != provider.RuntimeProbed {
		t.Errorf("Resolve wrote through to the declaration: %v", got)
	}
}
