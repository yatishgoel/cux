package store

import (
	"testing"

	"github.com/inulute/cux/internal/provider"
)

// Tests for the stored-account → neutral-identity boundary.
//
// This is the only place in cux where an absent provider becomes Claude.
// provider.Parse rejects an empty string precisely so it cannot happen
// anywhere else, so these tests guard both halves: that the boundary
// does resolve it, and that it is the boundary doing so rather than a
// default hidden in the vocabulary.

// ACCOUNTREF-011: an account stored before providers existed is a Claude
// account.
//
// Every account in every existing installation was added by a cux that
// could only manage Claude Code, so this is a fact about the data, not a
// convenient default.
func TestLegacyAccountResolvesToClaude(t *testing.T) {
	a := Account{Slot: 1, Email: "legacy@x.test"}
	ref := a.Ref()

	if ref.Provider != provider.Claude {
		t.Fatalf("Provider = %q, want claude", ref.Provider)
	}
	if err := ref.Valid(); err != nil {
		t.Fatalf("a legacy account produced an unusable ref: %v", err)
	}
	if !ref.Degraded() {
		t.Error("an account with no uuid did not report itself degraded")
	}
}

// ACCOUNTREF-012: the neutral vocabulary itself never resolves an absent
// provider.
//
// The counterpart to the test above: the boundary supplies Claude, and
// nothing else does. A zero-value ref must stay unusable.
func TestAbsentProviderIsOnlyResolvedAtTheStoreBoundary(t *testing.T) {
	if _, err := provider.Parse(""); err == nil {
		t.Error("provider.Parse accepted an empty provider")
	}
	bare := provider.AccountRef{AccountID: "u1", Email: "a@x.test"}
	if err := bare.Valid(); err == nil {
		t.Error("a ref built without a provider was usable")
	}
}

// ACCOUNTREF-013: every stored field lands in the right neutral field.
//
// Specifically that OrgUUID becomes WorkspaceID and UUID becomes
// AccountID — swapping them would produce refs that look plausible and
// collide in exactly the twin-seat case seat identity exists to prevent.
func TestRefMapsStoredFieldsToTheRightPlaces(t *testing.T) {
	a := Account{Slot: 2, Email: "a@x.test", UUID: "acct-uuid", OrgUUID: "org-uuid"}
	ref := a.Ref()

	if ref.AccountID != "acct-uuid" {
		t.Errorf("AccountID = %q, want the account uuid", ref.AccountID)
	}
	if ref.WorkspaceID != "org-uuid" {
		t.Errorf("WorkspaceID = %q, want the organization uuid", ref.WorkspaceID)
	}
	if ref.Email != "a@x.test" {
		t.Errorf("Email = %q", ref.Email)
	}
	if ref.Degraded() {
		t.Error("a fully identified account reported itself degraded")
	}
}

// ACCOUNTREF-014: twin seats — one email, two organizations — produce
// distinct neutral keys.
//
// Under the legacy cache key these are already distinct. This pins that
// the neutral identity does not regress that, since it is the case cux
// keys on seats for at all.
func TestTwinSeatsProduceDistinctNeutralKeys(t *testing.T) {
	personal := Account{Slot: 1, Email: "a@x.test", UUID: "u1"}
	org := Account{Slot: 2, Email: "a@x.test", UUID: "u1", OrgUUID: "org"}

	kp, err := personal.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	ko, err := org.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	if kp == ko {
		t.Fatalf("a personal seat and an organization seat share the key %q", kp)
	}
}

// ACCOUNTREF-015: two accounts that collide under the LEGACY cache key
// are distinct under the neutral one.
//
// A personal account and a pre-OrgUUID legacy account sharing an email
// both key to that bare email today, so they share one usage entry that
// every refresh overwrites. The neutral identity separates them. This is
// recorded as an improvement the new key makes available — nothing in
// this phase consumes it, and CacheKey is deliberately unchanged.
func TestNeutralKeySeparatesAccountsTheLegacyKeyCollides(t *testing.T) {
	personal := Account{Slot: 1, Email: "a@x.test", UUID: "u1"}
	legacy := Account{Slot: 2, Email: "a@x.test"}

	if personal.CacheKey() != legacy.CacheKey() {
		t.Fatalf("premise no longer holds: legacy keys %q and %q already differ",
			personal.CacheKey(), legacy.CacheKey())
	}

	kp, err := personal.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	kl, err := legacy.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	if kp == kl {
		t.Fatal("the neutral key inherits the legacy collision")
	}
}

// ACCOUNTREF-016: CacheKey() is unchanged by the introduction of a
// neutral identity.
//
// This is the compatibility assertion the whole slice rests on.
// CacheKey() is the key of usage-cache.json on every existing
// installation. Changing its encoding does not fail loudly — it orphans
// every entry, and usage.Cache.Lookup returns a zero AccountUsage that is
// indistinguishable from an account that has never been polled. Threshold
// logic would then read every account as having full headroom.
//
// The three-way precedence is pinned exhaustively, including the case
// that most invites "improvement": a uuid with no org yields the EMAIL,
// not the uuid. That is why every personal Claude account is keyed by
// email today. AccountRef.Key() deliberately does better, and this test
// pins that the improvement did not leak backwards into CacheKey.
func TestCacheKeyIsUnchangedByNeutralIdentity(t *testing.T) {
	cases := []struct {
		name    string
		account Account
		want    string
	}{
		{"uuid and org", Account{Email: "a@x.test", UUID: "u1", OrgUUID: "o1"}, "u1|o1"},
		{"org only", Account{Email: "a@x.test", OrgUUID: "o1"}, "o1"},
		{"uuid only falls back to email", Account{Email: "a@x.test", UUID: "u1"}, "a@x.test"},
		{"neither falls back to email", Account{Email: "a@x.test"}, "a@x.test"},
		{"empty account", Account{}, ""},
		{"uuid and org ignore email", Account{Email: "ignored@x.test", UUID: "u1", OrgUUID: "o1"}, "u1|o1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.account.CacheKey(); got != c.want {
				t.Fatalf("CacheKey() = %q, want %q — changing this orphans every existing usage cache entry", got, c.want)
			}
		})
	}
}

// ACCOUNTREF-017: the neutral key and the legacy cache key are different
// strings, and nothing can be passed for the other.
//
// AccountKey is a distinct type for this reason: a lookup with the wrong
// one misses silently rather than failing.
func TestNeutralKeyIsNotTheLegacyCacheKey(t *testing.T) {
	a := Account{Email: "a@x.test", UUID: "u1", OrgUUID: "o1"}
	neutral, err := a.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	if string(neutral) == a.CacheKey() {
		t.Fatal("the neutral key and the legacy cache key are the same string; they must not be interchangeable")
	}
}
