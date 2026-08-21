package store

import (
	"errors"
	"testing"
)

// Characterization tests for account identity resolution.
//
// Resolve and SortedSlots were uncovered at HEAD (105ca68). Both become
// load-bearing when a Provider dimension is added to account identity,
// because every swap target the user types flows through Resolve and
// every ordering surface flows through SortedSlots.

func identityState() *State {
	return &State{
		Version:    1,
		ActiveSlot: 1,
		Sequence:   []int{1, 2, 3},
		Accounts: map[int]Account{
			1: {Slot: 1, Email: "alice@example.com", UUID: "u-alice", OrgUUID: "org-a", Alias: "work"},
			2: {Slot: 2, Email: "bob@example.com", UUID: "u-bob"},
			3: {Slot: 3, Email: "alice@example.com", UUID: "u-alice", OrgUUID: "org-b", Alias: "personal"},
		},
	}
}

// ID-001: Resolve tries slot number first. A numeric identifier that
// names no slot fails immediately — it never falls through to alias or
// email lookup.
func TestResolveNumericIsSlotOnlyAndDoesNotFallThrough(t *testing.T) {
	s := identityState()

	got, err := s.Resolve("2")
	if err != nil {
		t.Fatalf("Resolve(\"2\") returned %v", err)
	}
	if got.Email != "bob@example.com" {
		t.Fatalf("Resolve(\"2\").Email = %q, want bob@example.com", got.Email)
	}

	if _, err := s.Resolve("99"); !errors.Is(err, ErrAccountMissing) {
		t.Fatalf("Resolve(\"99\") error = %v, want ErrAccountMissing", err)
	}
}

// ID-002: alias is resolved BEFORE email, so a non-email alias never
// reaches the email validator and never produces a "not a valid email"
// error.
func TestResolveAliasBeatsEmailValidation(t *testing.T) {
	s := identityState()

	got, err := s.Resolve("work")
	if err != nil {
		t.Fatalf("Resolve(\"work\") returned %v", err)
	}
	if got.Slot != 1 {
		t.Fatalf("Resolve(\"work\").Slot = %d, want 1", got.Slot)
	}
}

// ID-003: alias lookup is case-insensitive.
func TestResolveAliasIsCaseInsensitive(t *testing.T) {
	s := identityState()

	got, err := s.Resolve("WORK")
	if err != nil {
		t.Fatalf("Resolve(\"WORK\") returned %v", err)
	}
	if got.Slot != 1 {
		t.Fatalf("Resolve(\"WORK\").Slot = %d, want 1", got.Slot)
	}
}

// ID-004: an identifier that is neither numeric, nor a known alias, nor
// a syntactically valid email is rejected with guidance rather than an
// email-shaped error.
func TestResolveRejectsUnknownNonEmailIdentifier(t *testing.T) {
	s := identityState()

	_, err := s.Resolve("not-an-alias")
	if !errors.Is(err, ErrAccountMissing) {
		t.Fatalf("Resolve(\"not-an-alias\") error = %v, want ErrAccountMissing", err)
	}
}

// ID-005: a syntactically valid but unmanaged email is ErrAccountMissing.
func TestResolveUnknownEmailIsAccountMissing(t *testing.T) {
	s := identityState()

	_, err := s.Resolve("nobody@example.com")
	if !errors.Is(err, ErrAccountMissing) {
		t.Fatalf("Resolve unknown email error = %v, want ErrAccountMissing", err)
	}
}

// ID-006: resolving an email shared by two seats is AMBIGUOUS. Resolve
// goes through FindByEmail, which returns the first Go map-iteration
// match — and map iteration order is deliberately randomised.
//
// Pinned as observed: the result is one of the two seats, and which one
// is NOT guaranteed. A caller that needs a specific seat must use the
// slot number or an alias.
//
// This matters for a Provider dimension: adding a provider to identity
// must not make this ambiguity worse, and ideally Phase 2+ resolves it.
func TestResolveSharedEmailIsAmbiguousAcrossSeats(t *testing.T) {
	s := identityState()

	seen := map[int]bool{}
	for i := 0; i < 200; i++ {
		got, err := s.Resolve("alice@example.com")
		if err != nil {
			t.Fatalf("Resolve shared email returned %v", err)
		}
		if got.Slot != 1 && got.Slot != 3 {
			t.Fatalf("Resolve returned slot %d, want 1 or 3", got.Slot)
		}
		seen[got.Slot] = true
	}

	// Both seats carry the same email, so either is a "correct" answer
	// under the current contract. Record which were observed rather than
	// asserting determinism the implementation does not provide.
	t.Logf("shared-email resolution reached slots: %v (non-deterministic by design of FindByEmail)", seen)

	// The unambiguous paths must still work.
	byAlias, err := s.Resolve("personal")
	if err != nil || byAlias.Slot != 3 {
		t.Fatalf("Resolve(\"personal\") = slot %d err %v, want slot 3", byAlias.Slot, err)
	}
	bySlot, err := s.Resolve("3")
	if err != nil || bySlot.OrgUUID != "org-b" {
		t.Fatalf("Resolve(\"3\").OrgUUID = %q err %v, want org-b", bySlot.OrgUUID, err)
	}
}

// ID-007: SortedSlots returns the user-visible Sequence when its LENGTH
// equals the account count.
func TestSortedSlotsUsesSequenceWhenLengthsAgree(t *testing.T) {
	s := identityState()
	s.Sequence = []int{3, 1, 2}

	got := s.SortedSlots()
	want := []int{3, 1, 2}
	if len(got) != len(want) {
		t.Fatalf("SortedSlots() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortedSlots() = %v, want %v", got, want)
		}
	}
}

// ID-008: when Sequence has drifted in LENGTH, SortedSlots falls back to
// numeric order and still returns every account.
func TestSortedSlotsFallsBackToNumericOnLengthDrift(t *testing.T) {
	s := identityState()
	s.Sequence = []int{3, 1} // shorter than Accounts

	got := s.SortedSlots()
	want := []int{1, 2, 3}
	if len(got) != len(want) {
		t.Fatalf("SortedSlots() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortedSlots() = %v, want %v (numeric fallback)", got, want)
		}
	}
}

// ID-009: Sequence is honoured only when it names each managed slot
// exactly once. Any other sequence falls back to numeric order, and every
// account still appears exactly once.
//
// This was a BUG until #8. The drift check was by COUNT alone, so a
// same-length-but-wrong sequence was trusted verbatim: [1 2 99] over
// accounts {1,2,3} returned a phantom slot 99 and silently dropped the
// real slot 3. That ordering feeds the account table, /switch rotation,
// and the usage-staleness key slice.
//
// Evolved from `TestSortedSlotsTrustsASameLengthButWrongSequence_BUG`.
func TestSortedSlotsRequiresSequenceToBeAPermutation(t *testing.T) {
	cases := []struct {
		name     string
		sequence []int
		want     []int
	}{
		{"correct permutation is honoured", []int{3, 1, 2}, []int{3, 1, 2}},
		{"identity order is honoured", []int{1, 2, 3}, []int{1, 2, 3}},
		{"phantom slot falls back to numeric", []int{1, 2, 99}, []int{1, 2, 3}},
		{"duplicate entry falls back to numeric", []int{1, 1, 2}, []int{1, 2, 3}},
		{"too short falls back to numeric", []int{3, 1}, []int{1, 2, 3}},
		{"too long falls back to numeric", []int{1, 2, 3, 4}, []int{1, 2, 3}},
		{"empty falls back to numeric", nil, []int{1, 2, 3}},
		{"all phantoms falls back to numeric", []int{7, 8, 9}, []int{1, 2, 3}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := identityState()
			st.Sequence = c.sequence

			got := st.SortedSlots()
			if len(got) != len(c.want) {
				t.Fatalf("SortedSlots() = %v, want %v", got, c.want)
			}
			for i := range c.want {
				if got[i] != c.want[i] {
					t.Fatalf("SortedSlots() = %v, want %v", got, c.want)
				}
			}
		})
	}
}

// ID-012: the invariant that matters regardless of what Sequence says —
// every managed account appears exactly once, and nothing else ever does.
// A phantom slot offered as a swap target is the dangerous failure.
func TestSortedSlotsAlwaysCoversEveryAccountExactlyOnce(t *testing.T) {
	sequences := [][]int{
		nil, {}, {1}, {1, 2}, {1, 2, 3}, {3, 2, 1},
		{1, 2, 99}, {1, 1, 1}, {99, 98, 97}, {1, 2, 3, 3},
	}

	for _, seq := range sequences {
		st := identityState()
		st.Sequence = seq

		got := st.SortedSlots()

		seen := map[int]int{}
		for _, slot := range got {
			seen[slot]++
		}
		for slot := range st.Accounts {
			if seen[slot] != 1 {
				t.Errorf("sequence %v: slot %d appears %d times in %v, want exactly 1", seq, slot, seen[slot], got)
			}
		}
		for slot := range seen {
			if _, ok := st.Accounts[slot]; !ok {
				t.Errorf("sequence %v: SortedSlots() = %v contains phantom slot %d", seq, got, slot)
			}
		}
	}
}

// ID-010: SortedSlots on an empty pool returns an empty slice, not nil
// panic, and callers may range over it safely.
func TestSortedSlotsEmptyPool(t *testing.T) {
	s := &State{Version: 1, Accounts: map[int]Account{}, Sequence: nil}
	got := s.SortedSlots()
	if len(got) != 0 {
		t.Fatalf("SortedSlots() on empty pool = %v, want empty", got)
	}
}

// ID-011: CacheKey precedence, restated end-to-end alongside Resolve so
// the identity contract is pinned in one place. Two seats sharing an
// email produce DIFFERENT cache keys — the invariant twins_test.go
// protects in strategy, asserted here at its source.
func TestCacheKeyPrecedenceAndSeatSeparation(t *testing.T) {
	s := identityState()

	a1 := s.Accounts[1]
	a3 := s.Accounts[3]
	if a1.CacheKey() == a3.CacheKey() {
		t.Fatalf("two seats sharing an email collapsed to one cache key %q", a1.CacheKey())
	}
	if a1.CacheKey() != "u-alice|org-a" {
		t.Fatalf("CacheKey() = %q, want u-alice|org-a", a1.CacheKey())
	}

	// OrgUUID-only fallback.
	orgOnly := Account{Slot: 9, Email: "x@example.com", OrgUUID: "org-z"}
	if orgOnly.CacheKey() != "org-z" {
		t.Fatalf("org-only CacheKey() = %q, want org-z", orgOnly.CacheKey())
	}

	// Email fallback for legacy slots with neither UUID.
	legacy := Account{Slot: 8, Email: "legacy@example.com"}
	if legacy.CacheKey() != "legacy@example.com" {
		t.Fatalf("legacy CacheKey() = %q, want the email", legacy.CacheKey())
	}

	// UUID without OrgUUID also falls back to email — pinning that the
	// pair is required, not just a UUID.
	uuidOnly := Account{Slot: 7, Email: "u@example.com", UUID: "u-only"}
	if uuidOnly.CacheKey() != "u@example.com" {
		t.Fatalf("uuid-only CacheKey() = %q, want the email", uuidOnly.CacheKey())
	}
}
