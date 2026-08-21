package provider

import (
	"strings"
	"testing"
)

// PROVIDER-001: parsing fails closed. An unknown provider is an error,
// never Claude.
//
// This is the assertion the whole package exists for. cux asks a
// provider's own verifier whether a credential write took effect, and
// Claude's answers "applied" on evidence that a runtime caching auth at
// construction would produce identically. A parse that fell back to
// Claude would hand that answer to a runtime nobody examined.
func TestParseFailsClosedOnUnknownProvider(t *testing.T) {
	for _, s := range []string{
		"codexx", "CLAUDE", "Claude", "claude ", " claude", "anthropic",
		"gpt", "claude-code", "1", "true", "\x00", "claude|codex",
	} {
		t.Run(s, func(t *testing.T) {
			got, err := Parse(s)
			if err == nil {
				t.Fatalf("Parse(%q) = %q with no error; unknown providers must fail closed", s, got)
			}
			if got == Claude {
				t.Fatalf("Parse(%q) fell back to Claude", s)
			}
			if got != Unknown {
				t.Fatalf("Parse(%q) = %q, want the zero value on error", s, got)
			}
		})
	}
}

// PROVIDER-002: an empty provider is an error too, and its message says
// "missing" rather than "unknown".
//
// Absence and garbage are different inputs. Absence is what stored data
// carries and is resolvable to Claude at the storage boundary; garbage is
// never resolvable. Parse rejects both, but a caller reporting the
// failure should be able to say which happened.
func TestParseRejectsEmptyAsMissingNotUnknown(t *testing.T) {
	got, err := Parse("")
	if err == nil {
		t.Fatal("Parse(\"\") succeeded; an absent provider is not a provider")
	}
	if got != Unknown {
		t.Fatalf("Parse(\"\") = %q, want the zero value", got)
	}
	if !strings.Contains(err.Error(), "no provider") {
		t.Errorf("Parse(\"\") error = %q, want it to report a missing provider", err)
	}
}

// PROVIDER-003: known providers round-trip.
func TestParseRoundTripsKnownProviders(t *testing.T) {
	for _, id := range All() {
		got, err := Parse(string(id))
		if err != nil {
			t.Errorf("Parse(%q): %v", id, err)
			continue
		}
		if got != id {
			t.Errorf("Parse(%q) = %q", id, got)
		}
		if !got.Known() {
			t.Errorf("%q does not report itself as known", id)
		}
	}
}

// PROVIDER-004: the zero value is not a provider and does not print as
// an empty string.
//
// A log line that lost its provider must look wrong rather than blank.
func TestUnknownIsNotAProvider(t *testing.T) {
	if Unknown.Known() {
		t.Error("the zero value reports itself as a known provider")
	}
	if Unknown == Claude {
		t.Error("the zero value equals Claude")
	}
	if s := Unknown.String(); s == "" || !strings.Contains(s, "unknown") {
		t.Errorf("Unknown.String() = %q, want a visible marker", s)
	}
	if got := Claude.String(); got != "claude" {
		t.Errorf("Claude.String() = %q, want claude", got)
	}
}

// PROVIDER-005: the string values are stable.
//
// They end up in lock paths and storage namespaces, so changing one is a
// breaking change rather than a rename. Pinned as literals so that is a
// deliberate act.
func TestProviderStringValuesAreStable(t *testing.T) {
	if Claude != "claude" {
		t.Errorf("Claude = %q, want claude", string(Claude))
	}
	if Codex != "codex" {
		t.Errorf("Codex = %q, want codex", string(Codex))
	}
	if Unknown != "" {
		t.Errorf("Unknown = %q, want the empty string", string(Unknown))
	}
}

// PROVIDER-006: All() and Known() agree.
//
// They are separate declarations, so a provider added to one and not the
// other would be either invisible to diagnostics or accepted by parsing
// without being listed.
func TestAllMatchesKnown(t *testing.T) {
	for _, id := range All() {
		if !id.Known() {
			t.Errorf("All() lists %q but Known() rejects it", id)
		}
	}
	// The reverse direction, by exhaustion over the values that exist.
	for _, id := range []ID{Unknown, Claude, Codex, ID("gemini"), ID("CLAUDE")} {
		listed := false
		for _, a := range All() {
			if a == id {
				listed = true
			}
		}
		if id.Known() != listed {
			t.Errorf("%q: Known()=%v but listed in All()=%v", id, id.Known(), listed)
		}
	}
}
