package provider

import (
	"strings"
	"testing"
)

// DISPATCH-001: a context cannot be built for a provider cux does not
// know, and the zero value is not Claude.
//
// The zero value is the one that arrives by accident — a struct literal
// that omits the field, a value read from data that had none — rather
// than by typo, which is why it is asserted separately from the garbage
// cases.
func TestContextFailsClosed(t *testing.T) {
	for _, id := range []ID{
		Unknown, ID("gemini"), ID("CLAUDE"), ID("claude "), ID(" claude"),
	} {
		t.Run(string(id), func(t *testing.T) {
			got, err := NewContext(id)
			if err == nil {
				t.Fatalf("NewContext(%q) succeeded", id)
			}
			if got.Provider == Claude {
				t.Fatalf("NewContext(%q) produced a Claude context", id)
			}
			if got != (Context{}) {
				t.Fatalf("NewContext(%q) returned %+v alongside its error", id, got)
			}
		})
	}

	// And a literal that skipped the field is refused by Valid, which is
	// what a consumer actually checks.
	var zero Context
	if err := zero.Valid(); err == nil {
		t.Fatal("a zero-value context was usable")
	}
	if !strings.Contains(zero.Valid().Error(), "no provider") {
		t.Errorf("zero context error = %q, want it to report a missing provider", zero.Valid())
	}
}

// DISPATCH-002: a known provider round-trips.
func TestContextCarriesItsProvider(t *testing.T) {
	for _, id := range All() {
		c, err := NewContext(id)
		if err != nil {
			t.Errorf("NewContext(%q): %v", id, err)
			continue
		}
		if c.Provider != id {
			t.Errorf("Provider = %q, want %q", c.Provider, id)
		}
		if err := c.Valid(); err != nil {
			t.Errorf("a context built from %q is not valid: %v", id, err)
		}
		if !strings.Contains(c.String(), string(id)) {
			t.Errorf("String() = %q, want it to name the provider", c.String())
		}
	}
}

// DISPATCH-003: the context carries nothing but the provider.
//
// Not style. A context that accumulates the resolved binary, the working
// directory, and a logger becomes the parameter every function takes and
// nothing can be reasoned about — and each addition makes it likelier
// that somewhere constructs one ad hoc rather than receiving it from the
// boundary. Pinned so a second field is a deliberate act.
func TestContextHasExactlyOneField(t *testing.T) {
	// A composite literal with one positional value compiles only while
	// the struct has exactly one field.
	c := Context{Claude}
	if c.Provider != Claude {
		t.Fatalf("the single field is not Provider: %+v", c)
	}
}
