package provider

import (
	"strings"
	"testing"
)

func mustKey(t *testing.T, r AccountRef) AccountKey {
	t.Helper()
	k, err := r.Key()
	if err != nil {
		t.Fatalf("Key() for %v: %v", r, err)
	}
	return k
}

// ACCOUNTREF-001: the same account on two providers is two accounts.
//
// The identifiers really can coincide — they are independently minted —
// so this is the collision a provider dimension exists to prevent.
func TestSameAccountIDOnTwoProvidersIsDistinct(t *testing.T) {
	a := AccountRef{Provider: Claude, AccountID: "123", WorkspaceID: "w", Email: "a@x.test"}
	b := AccountRef{Provider: Codex, AccountID: "123", WorkspaceID: "w", Email: "a@x.test"}

	if mustKey(t, a) == mustKey(t, b) {
		t.Fatalf("claude and codex account 123 share the key %q", mustKey(t, a))
	}
}

// ACCOUNTREF-002: one email in two workspaces is two accounts.
//
// cux permits the same email in two slots for two organizations, and
// their rate limits are independent. Collapsing them produced a single
// usage entry that every refresh overwrote.
func TestSameEmailInTwoWorkspacesIsDistinct(t *testing.T) {
	a := AccountRef{Provider: Claude, AccountID: "u1", WorkspaceID: "org-a", Email: "a@x.test"}
	b := AccountRef{Provider: Claude, AccountID: "u1", WorkspaceID: "org-b", Email: "a@x.test"}

	if mustKey(t, a) == mustKey(t, b) {
		t.Fatalf("two workspace seats share the key %q", mustKey(t, a))
	}
	if a.Degraded() || b.Degraded() {
		t.Error("a fully identified seat reported itself degraded")
	}
}

// ACCOUNTREF-003: two accounts inside one workspace are distinct.
//
// The mirror of ACCOUNTREF-002, and a real historical bug: keying on the
// organization alone made every account in one org collapse into a
// single entry.
func TestTwoAccountsInOneWorkspaceAreDistinct(t *testing.T) {
	a := AccountRef{Provider: Claude, AccountID: "u1", WorkspaceID: "org", Email: "a@x.test"}
	b := AccountRef{Provider: Claude, AccountID: "u2", WorkspaceID: "org", Email: "b@x.test"}

	if mustKey(t, a) == mustKey(t, b) {
		t.Fatalf("two accounts in one workspace share the key %q", mustKey(t, a))
	}
}

// ACCOUNTREF-004: a personal login with no workspace is still a real,
// distinct identity.
//
// store.Account.CacheKey() returns the bare email in this case, because
// it predates account ids being stored — so today every personal Claude
// account is keyed by email. The neutral key does better, and this test
// pins that it does not inherit the weaker behavior.
func TestPersonalAccountKeysOnAccountIDNotEmail(t *testing.T) {
	r := AccountRef{Provider: Claude, AccountID: "u1", Email: "a@x.test"}

	if r.Degraded() {
		t.Error("an account carrying an account id reported itself degraded")
	}
	if !r.Identified() {
		t.Error("an account carrying an account id is not Identified()")
	}
	k := mustKey(t, r)
	if strings.Contains(string(k), "a@x.test") {
		t.Errorf("key %q fell back to the email despite an account id being present", k)
	}

	// Two personal logins sharing an email must still be distinct.
	other := AccountRef{Provider: Claude, AccountID: "u2", Email: "a@x.test"}
	if k == mustKey(t, other) {
		t.Fatalf("two personal accounts sharing an email share the key %q", k)
	}
}

// ACCOUNTREF-005: an email-only account is representable, distinct, and
// explicitly marked degraded.
//
// cux has accounts on disk recorded before uuids were stored. Refusing
// to represent them would mean refusing to manage them; representing
// them as though they were fully identified would let a caller claim a
// precision the data does not support.
func TestEmailOnlyAccountIsDegradedButUsable(t *testing.T) {
	r := AccountRef{Provider: Claude, Email: "legacy@x.test"}

	if err := r.Valid(); err != nil {
		t.Fatalf("an email-only account is not usable: %v", err)
	}
	if !r.Degraded() {
		t.Error("an account with no account id did not report itself degraded")
	}
	if r.Identified() {
		t.Error("an account with no account id reported itself Identified()")
	}
	if !strings.Contains(r.String(), "email only") {
		t.Errorf("String() = %q, want it to disclose the degradation", r.String())
	}

	// A degraded key must never collide with a full one, even when the
	// full one's account id is the same string as the email.
	full := AccountRef{Provider: Claude, AccountID: "legacy@x.test", Email: "legacy@x.test"}
	if mustKey(t, r) == mustKey(t, full) {
		t.Fatal("a degraded key collided with a fully identified one")
	}
}

// ACCOUNTREF-006: an unknown or absent provider is rejected, even when
// the account fields are perfectly good.
//
// Every downstream use of a ref — which verifier applies, which lock,
// which storage root — is a provider decision, so a ref that cannot name
// its provider cannot be used for any of them.
func TestAccountRefRejectsUnknownProvider(t *testing.T) {
	for name, r := range map[string]AccountRef{
		"absent":  {AccountID: "u1", WorkspaceID: "w", Email: "a@x.test"},
		"unknown": {Provider: ID("gemini"), AccountID: "u1", Email: "a@x.test"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := r.Valid(); err == nil {
				t.Fatal("Valid() accepted a ref with no usable provider")
			}
			if _, err := r.Key(); err == nil {
				t.Fatal("Key() produced a key for a ref with no usable provider")
			}
		})
	}
}

// ACCOUNTREF-007: a ref with no identity at all is rejected.
func TestAccountRefRejectsNoIdentity(t *testing.T) {
	r := AccountRef{Provider: Claude}
	if err := r.Valid(); err == nil {
		t.Fatal("Valid() accepted a ref with neither an account id nor an email")
	}
	if r.Degraded() {
		t.Error("a ref with no identity at all reported itself merely degraded")
	}
}

// ACCOUNTREF-008: keys are stable across calls and across equal values.
func TestKeysAreStable(t *testing.T) {
	r := AccountRef{Provider: Claude, AccountID: "u1", WorkspaceID: "org", Email: "a@x.test"}
	first := mustKey(t, r)
	for i := 0; i < 100; i++ {
		if got := mustKey(t, r); got != first {
			t.Fatalf("key changed between calls: %q then %q", first, got)
		}
	}
	same := AccountRef{Provider: Claude, AccountID: "u1", WorkspaceID: "org", Email: "different@x.test"}
	if mustKey(t, same) != first {
		t.Error("two refs for the same seat produced different keys; email must not affect an identified key")
	}
}

// ACCOUNTREF-009: no identifier can forge another account's key.
//
// The separator is the framing, so an identifier containing it — or
// containing the escape character used to protect it — must not be able
// to shift a field boundary. Without escaping, account "a|b" with no
// workspace and account "a" in workspace "b" produce the same string.
func TestIdentifiersCannotForgeAnotherKey(t *testing.T) {
	cases := []struct {
		name string
		a, b AccountRef
	}{
		{
			// The case escaping is actually load-bearing for. Both refs
			// have the same kind and the same field count, so the
			// framing alone cannot separate them. Unescaped, both render
			// as "1|claude|s|a|b|c".
			"the split between two fields can be moved",
			AccountRef{Provider: Claude, AccountID: "a", WorkspaceID: "b|c"},
			AccountRef{Provider: Claude, AccountID: "a|b", WorkspaceID: "c"},
		},
		{
			// Distinguished by the trailing empty workspace rather than
			// by escaping. Pinned because it is the shape a reader
			// assumes is the dangerous one, and it is not.
			"separator in a field with an empty neighbour",
			AccountRef{Provider: Claude, AccountID: "a|b"},
			AccountRef{Provider: Claude, AccountID: "a", WorkspaceID: "b"},
		},
		{
			"escape character is itself escaped",
			AccountRef{Provider: Claude, AccountID: "a%7Cb"},
			AccountRef{Provider: Claude, AccountID: "a|b"},
		},
		{
			"escaped escape cannot be re-read as an escape",
			AccountRef{Provider: Claude, AccountID: "%25"},
			AccountRef{Provider: Claude, AccountID: "%"},
		},
		{
			"a degraded email cannot pose as a seat",
			AccountRef{Provider: Claude, Email: "x|y"},
			AccountRef{Provider: Claude, AccountID: "x", WorkspaceID: "y"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ka, kb := mustKey(t, c.a), mustKey(t, c.b)
			if ka == kb {
				t.Fatalf("distinct accounts produced the same key %q", ka)
			}
		})
	}
}

// ACCOUNTREF-010: escaping leaves ordinary identifiers untouched, so
// keys stay readable.
func TestOrdinaryIdentifiersAreNotMangled(t *testing.T) {
	r := AccountRef{
		Provider:    Claude,
		AccountID:   "9f8e7d6c-1234-4abc-9def-0123456789ab",
		WorkspaceID: "01234567-89ab-4cde-8f01-23456789abcd",
	}
	k := string(mustKey(t, r))
	for _, want := range []string{"claude", r.AccountID, r.WorkspaceID} {
		if !strings.Contains(k, want) {
			t.Errorf("key %q does not contain %q verbatim", k, want)
		}
	}
	if strings.Contains(k, "%25") || strings.Contains(k, "%7C") {
		t.Errorf("key %q escaped something it did not need to", k)
	}
}

// ACCOUNTREF-021: a ref that names no usable provider is neither
// Identified nor Degraded.
//
// These are the predicates a caller is most likely to branch on, and
// AccountRef has four exported fields and no constructor — a literal
// omitting Provider compiles and vets clean. Answering "yes, a real
// identity" for such a ref is the failure this package exists to
// prevent, so both predicates consult the provider.
func TestPredicatesRefuseRefsWithNoUsableProvider(t *testing.T) {
	for name, r := range map[string]AccountRef{
		"provider omitted":      {AccountID: "u1", Email: "a@x.test"},
		"provider unknown":      {Provider: ID("gemini"), AccountID: "u1", Email: "a@x.test"},
		"degraded, no provider": {Email: "a@x.test"},
	} {
		t.Run(name, func(t *testing.T) {
			if r.Identified() {
				t.Error("Identified() answered yes for a ref with no usable provider")
			}
			if r.Degraded() {
				t.Error("Degraded() answered yes for a ref with no usable provider")
			}
			if !strings.Contains(r.String(), "unknown-provider") && r.Provider == Unknown {
				t.Errorf("String() = %q, want the missing provider to be visible", r.String())
			}
		})
	}
}

// ACCOUNTREF-022: a degraded ref keeps its workspace, in the key and in
// the rendering.
//
// Two organization seats of a pre-uuid account are two accounts. The
// first version of this package dropped the workspace from the degraded
// key and merged them — while store.Account.CacheKey(), which has a
// branch for exactly this shape, kept them apart. Both independent
// reviewers found it.
func TestDegradedRefKeepsItsWorkspace(t *testing.T) {
	a := AccountRef{Provider: Claude, WorkspaceID: "org-a", Email: "a@x.test"}
	b := AccountRef{Provider: Claude, WorkspaceID: "org-b", Email: "a@x.test"}

	if !a.Degraded() || !b.Degraded() {
		t.Fatal("refs with no account id did not report themselves degraded")
	}
	if mustKey(t, a) == mustKey(t, b) {
		t.Fatalf("two organization seats share the degraded key %q", mustKey(t, a))
	}
	if a.String() == b.String() {
		t.Errorf("two distinct accounts render identically as %q", a.String())
	}
	for _, r := range []AccountRef{a, b} {
		if !strings.Contains(r.String(), r.WorkspaceID) {
			t.Errorf("String() = %q, want it to disclose the workspace", r.String())
		}
	}

	// A degraded ref with no workspace stays distinct from one with.
	none := AccountRef{Provider: Claude, Email: "a@x.test"}
	if mustKey(t, none) == mustKey(t, a) {
		t.Error("a workspace-less degraded ref collided with a workspaced one")
	}
}
