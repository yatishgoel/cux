package provider

import (
	"strings"
	"testing"
)

// SESSIONREF-001: the same session id on two providers is two sessions.
//
// This is the collision that matters for a workspace spanning both
// providers (#37): "what are my other sessions doing?" cannot be
// answered from bare ids, because Claude and Codex mint them
// independently and nothing stops the strings from matching.
func TestSameSessionIDOnTwoProvidersIsDistinct(t *testing.T) {
	claude := SessionRef{Provider: Claude, ID: "abc"}
	codex := SessionRef{Provider: Codex, ID: "abc"}

	kc, err := claude.Key()
	if err != nil {
		t.Fatal(err)
	}
	kx, err := codex.Key()
	if err != nil {
		t.Fatal(err)
	}
	if kc == kx {
		t.Fatalf("claude session abc and codex thread abc share the key %q", kc)
	}
}

// SESSIONREF-002: a session ref with no provider or no id is rejected.
func TestSessionRefRejectsIncompleteRefs(t *testing.T) {
	for name, r := range map[string]SessionRef{
		"no provider":      {ID: "abc"},
		"unknown provider": {Provider: ID("gemini"), ID: "abc"},
		"no id":            {Provider: Claude},
	} {
		t.Run(name, func(t *testing.T) {
			if err := r.Valid(); err == nil {
				t.Fatal("Valid() accepted an incomplete session ref")
			}
			if _, err := r.Key(); err == nil {
				t.Fatal("Key() produced a key for an incomplete session ref")
			}
		})
	}
}

// SESSIONREF-003: a session key can never collide with an account key.
//
// They live in one namespace as far as any future map is concerned, and
// a session id is an opaque provider string that could look like
// anything.
func TestSessionKeysNeverCollideWithAccountKeys(t *testing.T) {
	s, err := SessionRef{Provider: Claude, ID: "u1"}.Key()
	if err != nil {
		t.Fatal(err)
	}
	acct, err := AccountRef{Provider: Claude, AccountID: "u1"}.Key()
	if err != nil {
		t.Fatal(err)
	}
	email, err := AccountRef{Provider: Claude, Email: "u1"}.Key()
	if err != nil {
		t.Fatal(err)
	}
	if string(s) == string(acct) || string(s) == string(email) {
		t.Fatalf("a session key collided with an account key: %q", s)
	}

	// The row claims these can NEVER collide, and one example does not
	// show that. The guarantee is structural: the kind marker sits at a
	// fixed index and differs, whatever the fields contain.
	kindOf := func(k string) string {
		parts := strings.Split(k, "|")
		if len(parts) < 3 {
			t.Fatalf("key %q has no kind marker", k)
		}
		return parts[2]
	}
	if kindOf(string(s)) == kindOf(string(acct)) {
		t.Errorf("session and seat keys share the kind marker %q", kindOf(string(s)))
	}
	if kindOf(string(s)) == kindOf(string(email)) {
		t.Errorf("session and degraded-account keys share the kind marker %q", kindOf(string(s)))
	}
}

// SESSIONREF-004: the id is carried verbatim; cux does not reinterpret
// another vendor's identifier.
func TestSessionIDIsCarriedVerbatim(t *testing.T) {
	const id = "0198f3aa-7c21-7000-8000-1234567890ab"
	r := SessionRef{Provider: Claude, ID: id}
	if r.ID != id {
		t.Fatalf("ID = %q, want %q", r.ID, id)
	}
	k, err := r.Key()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(k), id) {
		t.Errorf("key %q does not carry the id verbatim", k)
	}
}
