package codexstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return home
}

func aSlot(n int) Slot {
	return Slot{
		Slot:        n,
		AccountID:   fmt.Sprintf("user-%d", n),
		WorkspaceID: fmt.Sprintf("ws-%d", n),
		Email:       fmt.Sprintf("person%d@example.test", n),
		Home:        fmt.Sprintf("%02d-person%d", n, n),
		AddedAt:     time.Now().UTC(),
	}
}

// A machine that has never added a Codex account is not an error state.
func TestAMissingStoreIsAnEmptyStore(t *testing.T) {
	isolate(t)

	s, err := Load()
	if err != nil {
		t.Fatalf("loading on a fresh machine: %v", err)
	}
	if len(s.Slots) != 0 {
		t.Errorf("got %d slots on a fresh machine", len(s.Slots))
	}
}

func TestASlotSurvivesASaveAndLoad(t *testing.T) {
	isolate(t)

	s, _ := Load()
	want := aSlot(1)
	want.Alias = "work"
	want.Custody = Custody{Captured: true, IdentityVerified: true, VerifiedAt: time.Now().UTC().Truncate(time.Second)}
	if err := s.Add(want); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	back, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := back.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != want.AccountID || got.WorkspaceID != want.WorkspaceID ||
		got.Email != want.Email || got.Home != want.Home || got.Alias != want.Alias {
		t.Errorf("slot did not round-trip:\n got %+v\nwant %+v", got, want)
	}
	if !got.Custody.Captured || !got.Custody.IdentityVerified {
		t.Errorf("custody did not round-trip: %+v", got.Custody)
	}
}

// The whole point of the type. "Added=true" collapses four facts that
// fail differently.
func TestCustodyIsFourFactsNotOne(t *testing.T) {
	var zero Custody
	for name, got := range map[string]bool{
		"Captured":          zero.Captured,
		"IdentityVerified":  zero.IdentityVerified,
		"AccessTokenUsable": zero.AccessTokenUsable,
		"RefreshOwned":      zero.RefreshOwned,
	} {
		if got {
			t.Errorf("%s defaults to true; the safe default is that nothing is established", name)
		}
	}

	// A captured slot has not thereby verified anything.
	captured := Custody{Captured: true}
	if captured.IdentityVerified || captured.AccessTokenUsable || captured.RefreshOwned {
		t.Error("capturing bytes implied more than it establishes")
	}
	// And refresh ownership is never implied by a working token: it
	// cannot be proven without spending a single-use refresh token.
	usable := Custody{Captured: true, IdentityVerified: true, AccessTokenUsable: true}
	if usable.RefreshOwned {
		t.Error("a usable access token implied refresh ownership, which no observation can establish")
	}
}

// Two slots holding one Codex identity means two copies of one rotating,
// single-use refresh token — and the loser of that race is permanently
// logged out of their real Codex.
func TestTheSameAccountCannotBeManagedTwice(t *testing.T) {
	isolate(t)
	s, _ := Load()

	first := aSlot(1)
	if err := s.Add(first); err != nil {
		t.Fatal(err)
	}

	// Same identity, different slot number and different alias.
	second := first
	second.Slot = 2
	second.Home = "02-again"
	second.Alias = "second"
	err := s.Add(second)
	if !errors.Is(err, ErrAccountAlreadyManaged) {
		t.Fatalf("err = %v, want ErrAccountAlreadyManaged", err)
	}
	if !strings.Contains(err.Error(), "slot 1") {
		t.Errorf("err = %v, want it to name the slot that already has it", err)
	}
	if len(s.Slots) != 1 {
		t.Errorf("the duplicate was added anyway: %d slots", len(s.Slots))
	}
}

// Same email, different workspace, is a DIFFERENT account.
func TestSameEmailInAnotherWorkspaceIsADifferentAccount(t *testing.T) {
	isolate(t)
	s, _ := Load()

	one := aSlot(1)
	if err := s.Add(one); err != nil {
		t.Fatal(err)
	}
	two := aSlot(2)
	two.Email = one.Email // same person
	two.AccountID = one.AccountID
	two.WorkspaceID = "ws-elsewhere"
	if err := s.Add(two); err != nil {
		t.Fatalf("the same user in another workspace was refused: %v", err)
	}
	if len(s.Slots) != 2 {
		t.Fatalf("got %d slots, want 2", len(s.Slots))
	}
}

// A Codex account and a Claude account with identical fields must never
// key the same.
func TestACodexSlotNeverCollidesWithAClaudeAccount(t *testing.T) {
	const shared = "same@example.test"
	const uuid = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"

	sl := Slot{Slot: 1, AccountID: uuid, WorkspaceID: uuid, Email: shared, Home: "01-x"}
	codexKey, err := sl.Ref().Key()
	if err != nil {
		t.Fatal(err)
	}
	claude := provider.AccountRef{
		Provider: provider.Claude, AccountID: uuid, WorkspaceID: uuid, Email: shared,
	}
	claudeKey, err := claude.Key()
	if err != nil {
		t.Fatal(err)
	}
	if codexKey == claudeKey {
		t.Fatalf("a Codex slot and a Claude account share the key %q", codexKey)
	}
	if sl.Ref().Provider != provider.Codex {
		t.Errorf("a slot's ref is not provider-qualified: %+v", sl.Ref())
	}
}

// Codex numbers its own slots. Sharing an allocator with Claude would
// make removing a Claude account renumber a Codex one.
func TestSlotNumberingIsCodexsOwn(t *testing.T) {
	isolate(t)
	s, _ := Load()

	if got := s.NextSlot(); got != 1 {
		t.Errorf("first slot = %d, want 1", got)
	}
	_ = s.Add(aSlot(1))
	_ = s.Add(aSlot(3))
	if got := s.NextSlot(); got != 2 {
		t.Errorf("next slot = %d, want the gap at 2", got)
	}
}

// A record is data on disk that a removal will later walk. A home that
// tries to leave the managed root is the shape of the attack, not a
// corner case.
func TestAHomeThatEscapesTheManagedRootIsRefused(t *testing.T) {
	isolate(t)

	for name, home := range map[string]string{
		"parent traversal":     "../../../.codex",
		"single parent":        "..",
		"absolute":             "/tmp/elsewhere",
		"absolute native home": filepath.Join(os.Getenv("HOME"), ".codex"),
		"empty":                "",
		"the accounts dir":     ".",
		"traversal in middle":  "01-x/../../../../.codex",
	} {
		t.Run(name, func(t *testing.T) {
			sl := aSlot(1)
			sl.Home = home
			if _, err := sl.HomePath(); err == nil {
				t.Errorf("home %q resolved instead of being refused", home)
			}
			if err := sl.Validate(); err == nil {
				t.Errorf("home %q validated", home)
			}
			s, _ := Load()
			if err := s.Add(sl); err == nil {
				t.Errorf("home %q was added to the store", home)
			}
		})
	}
}

func TestAValidHomeResolvesUnderTheManagedRoot(t *testing.T) {
	isolate(t)

	sl := aSlot(1)
	got, err := sl.HomePath()
	if err != nil {
		t.Fatalf("a normal home was refused: %v", err)
	}
	accounts, _ := paths.ProviderAccountsDir(provider.Codex)
	if !strings.HasPrefix(got, accounts+string(filepath.Separator)) {
		t.Errorf("home resolved to %s, outside %s", got, accounts)
	}
}

// A slot with no Codex account id can only come from a malformed
// capture, and keying on email means the account silently becomes a
// different one when the user changes it.
func TestASlotWithNoAccountIdIsRefused(t *testing.T) {
	isolate(t)

	sl := aSlot(1)
	sl.AccountID = ""
	if err := sl.Validate(); err == nil {
		t.Fatal("a slot naming no Codex account id validated")
	}
	s, _ := Load()
	if err := s.Add(sl); err == nil {
		t.Error("it was added anyway")
	}
}

// Mandatory: no credential material may reach the store, in any field,
// at any depth, in any rendering.
func TestNoCredentialMaterialCanBeStored(t *testing.T) {
	const secret = "SENTINEL-CODEXSTORE-MUST-NOT-APPEAR-8a2f"
	isolate(t)

	// Put the sentinel in every free-text field a caller can set.
	sl := aSlot(1)
	sl.Email = secret + "@example.test"
	sl.Alias = "alias-" + secret
	sl.AccountID = "user-" + secret

	s, _ := Load()
	if err := s.Add(sl); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	// The structural claim: the type has no field that could hold a
	// credential. Asserted by name, so adding one has to change this.
	b, err := json.Marshal(sl)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for name := range fields {
		switch strings.ToLower(name) {
		case "token", "accesstoken", "refreshtoken", "idtoken", "apikey",
			"authorization", "credential", "secret", "password":
			t.Errorf("Slot has a field named %q, which is somewhere a credential would end up", name)
		}
	}

	// The sentinel IS in the fixture, so the sweep below means something —
	// it is there as identity text, which is allowed. What must not appear
	// is anything token-shaped.
	path, _ := storePath()
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(onDisk), secret) {
		t.Fatal("the fixture's text did not reach the file, so this asserts nothing")
	}
	for _, bad := range []string{"eyJ", "Bearer ", "sk-", "refresh_token", "access_token"} {
		if strings.Contains(string(onDisk), bad) {
			t.Errorf("the store contains %q", bad)
		}
	}
}

// The file names accounts and points at credential homes.
func TestTheStoreFileIsNotWorldReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	isolate(t)

	s, _ := Load()
	_ = s.Add(aSlot(1))
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fi.Mode().Perm(); mode&0o077 != 0 {
		t.Errorf("%s is mode %o", path, mode)
	}
}

// A half-written store either loses a slot cux created — orphaning a
// managed home nothing will ever clean up — or gains a partial record a
// removal might walk.
func TestAFailedSaveLeavesNoHalfWrittenStore(t *testing.T) {
	isolate(t)

	s, _ := Load()
	_ = s.Add(aSlot(1))
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Every intermediate state on disk must parse. Atomic rename is what
	// gives that; this asserts the property rather than the mechanism.
	for i := 0; i < 20; i++ {
		s2, err := Load()
		if err != nil {
			t.Fatalf("load %d: %v", i, err)
		}
		_ = s2.Add(aSlot(i + 2))
		if err := s2.Save(); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
		if _, err := Load(); err != nil {
			t.Fatalf("the store did not parse after save %d: %v", i, err)
		}
	}
	if len(good) == 0 {
		t.Error("the first save wrote nothing")
	}
}

// A version this build does not understand is refused, not guessed at:
// the file points at credential material, and a misread pointer is a
// deletion in the wrong directory.
func TestAnUnknownStoreVersionIsRefused(t *testing.T) {
	isolate(t)

	if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	if err := os.WriteFile(path, []byte(`{"version":99,"slots":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("a future store version was accepted")
	}
}

func TestACorruptStoreIsRefusedWithoutQuotingIt(t *testing.T) {
	isolate(t)

	if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	const marker = "unmistakable-account-name"
	if err := os.WriteFile(path, []byte(`{not json `+marker), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load()
	if err == nil {
		t.Fatal("a corrupt store was accepted")
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("the store's contents were echoed into the error: %v", err)
	}
}

// Aliases identify a slot to a person; two slots answering to one name
// makes every command ambiguous.
func TestAnAliasCannotBeClaimedTwice(t *testing.T) {
	isolate(t)
	s, _ := Load()

	one := aSlot(1)
	one.Alias = "work"
	if err := s.Add(one); err != nil {
		t.Fatal(err)
	}
	two := aSlot(2)
	two.Alias = "work"
	if err := s.Add(two); err == nil {
		t.Fatal("two slots claimed the alias 'work'")
	}
}

func TestRemoveDropsTheRecordAndNothingElse(t *testing.T) {
	isolate(t)
	s, _ := Load()
	_ = s.Add(aSlot(1))
	_ = s.Add(aSlot(2))

	got, err := s.Remove(1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Slot != 1 {
		t.Errorf("removed slot %d", got.Slot)
	}
	if _, err := s.Get(1); !errors.Is(err, ErrSlotMissing) {
		t.Error("slot 1 is still in the store")
	}
	if _, err := s.Get(2); err != nil {
		t.Error("removing slot 1 took slot 2 with it")
	}
	if _, err := s.Remove(99); !errors.Is(err, ErrSlotMissing) {
		t.Error("removing a slot that does not exist was not reported")
	}
}

// Identity is matched on the provider-qualified key, never on email.
func TestLookupIsByKeyNotByEmail(t *testing.T) {
	isolate(t)
	s, _ := Load()

	sl := aSlot(1)
	if err := s.Add(sl); err != nil {
		t.Fatal(err)
	}
	// Same email, different account — must not match.
	other := provider.AccountRef{
		Provider: provider.Codex, AccountID: "someone-else",
		WorkspaceID: sl.WorkspaceID, Email: sl.Email,
	}
	if _, ok := s.FindByRef(other); ok {
		t.Error("a different account matched because it shared an email")
	}
	if _, ok := s.FindByRef(sl.Ref()); !ok {
		t.Error("the slot's own ref did not match itself")
	}
}

// Replace ran no duplicate check, which was a hole straight to the
// catastrophe the store exists to prevent: rewriting slot 2 to carry
// slot 1's identity produced two slots holding one Codex account — two
// copies of one rotating, single-use refresh token — with Add's guard
// never consulted.
func TestReplaceCannotCreateASecondOwnerOfOneAccount(t *testing.T) {
	isolate(t)
	s, _ := Load()
	if err := s.Add(aSlot(1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(aSlot(2)); err != nil {
		t.Fatal(err)
	}

	one, _ := s.Get(1)
	two, _ := s.Get(2)
	two.AccountID = one.AccountID
	two.WorkspaceID = one.WorkspaceID
	two.Email = one.Email

	if err := s.Replace(two); !errors.Is(err, ErrAccountAlreadyManaged) {
		t.Fatalf("Replace = %v, want ErrAccountAlreadyManaged", err)
	}

	// And replacing a slot with itself is still allowed — the check must
	// ignore the slot being replaced, or no slot could ever be updated.
	updated, _ := s.Get(1)
	updated.Alias = "renamed"
	if err := s.Replace(updated); err != nil {
		t.Errorf("replacing a slot with itself was refused: %v", err)
	}
}

// AccountRef.Key includes the workspace, so account X with a workspace
// and account X with NONE key differently — and a record with an empty
// workspace is exactly what a malformed capture of the same login looks
// like. Keying alone let one account into two slots.
func TestOneAccountCannotSlipInByOmittingItsWorkspace(t *testing.T) {
	isolate(t)
	s, _ := Load()

	withWorkspace := aSlot(1)
	if err := s.Add(withWorkspace); err != nil {
		t.Fatal(err)
	}

	// The premise: these two DO key differently, so key equality alone
	// would not have caught it.
	bare := aSlot(2)
	bare.AccountID = withWorkspace.AccountID
	bare.Email = withWorkspace.Email
	bare.WorkspaceID = ""
	ka, _ := withWorkspace.Ref().Key()
	kb, _ := bare.Ref().Key()
	if ka == kb {
		t.Fatal("the two records key identically, so this test no longer covers the gap it was written for")
	}

	if err := s.Add(bare); !errors.Is(err, ErrAccountAlreadyManaged) {
		t.Fatalf("Add = %v, want ErrAccountAlreadyManaged", err)
	}
}

// The same user in two DIFFERENT workspaces is two logins with two
// refresh tokens, and must stay allowed — the guard above must not
// forbid it.
func TestOneUserInTwoWorkspacesIsStillTwoSlots(t *testing.T) {
	isolate(t)
	s, _ := Load()

	first := aSlot(1)
	if err := s.Add(first); err != nil {
		t.Fatal(err)
	}
	second := aSlot(2)
	second.AccountID = first.AccountID
	second.Email = first.Email
	second.WorkspaceID = "ws-elsewhere"
	if err := s.Add(second); err != nil {
		t.Fatalf("the same user in another workspace was refused: %v", err)
	}
	if len(s.Slots) != 2 {
		t.Fatalf("got %d slots, want 2", len(s.Slots))
	}
}

// Load-mutate-Save is read-modify-write. Without exclusion, two cux
// processes adding accounts both read the same store, both append, and
// the second Save discards the first's slot — leaving a managed home on
// disk that no record points at.
func TestConcurrentMutationsDoNotLoseSlots(t *testing.T) {
	isolate(t)

	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			errs <- Mutate(func(s *Store) error {
				sl := aSlot(s.NextSlot())
				sl.AccountID = fmt.Sprintf("user-%d", i)
				sl.Email = fmt.Sprintf("p%d@example.test", i)
				sl.Home = fmt.Sprintf("%02d-p%d", i+1, i)
				return s.Add(sl)
			})
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent mutation %d: %v", i, err)
		}
	}

	final, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Slots) != n {
		t.Fatalf("got %d slots after %d concurrent adds; updates were lost", len(final.Slots), n)
	}
	seen := map[int]bool{}
	for _, sl := range final.Slots {
		if seen[sl.Slot] {
			t.Errorf("slot number %d was allocated twice", sl.Slot)
		}
		seen[sl.Slot] = true
	}
}

// A change that fails leaves the store as it was.
func TestAFailedMutationWritesNothing(t *testing.T) {
	isolate(t)

	if err := Mutate(func(s *Store) error { return s.Add(aSlot(1)) }); err != nil {
		t.Fatal(err)
	}
	want, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	boom := errors.New("the change refused")
	if err := Mutate(func(s *Store) error {
		_ = s.Add(aSlot(2))
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the change's own error", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Slots) != len(want.Slots) {
		t.Errorf("a failed mutation wrote %d slots, want the original %d", len(got.Slots), len(want.Slots))
	}
}
