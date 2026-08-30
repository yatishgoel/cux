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
	if err := s.save(); err != nil {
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
		"Active":            zero.Active(),
	} {
		if got {
			t.Errorf("%s defaults to true; the safe default is that nothing is established", name)
		}
	}

	// A captured slot has not thereby verified anything.
	captured := Custody{Captured: true}
	if captured.IdentityVerified || captured.AccessTokenUsable || captured.Active() {
		t.Error("capturing bytes implied more than it establishes")
	}
	// And a working token is not activation. A copy of the native
	// credential works right up until the native home refreshes; what
	// makes a slot active is who OWNS the rotation, which no
	// observation of the token can establish.
	usable := Custody{Captured: true, IdentityVerified: true, AccessTokenUsable: true,
		Origin: OriginCopiedNative, Authority: AuthorityNativeHome}
	if usable.Active() {
		t.Error("a usable access token on a copied credential was treated as active")
	}
	if !usable.Held() {
		t.Error("a captured, verified, working copy is not reported as held")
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
//
// An ALLOW-LIST of field names, not a deny-list. The first version
// checked nine forbidden names and swept the file for five token
// shapes, and review walked past both: a field named Material holding
// an opaque refresh token left the whole suite green. The deny-list
// missed the name and the sweep missed the shape — opaque refresh
// tokens are not JWTs, so looking for "eyJ" finds nothing.
//
// Every field a Slot serialises has to be named here. Adding one to the
// struct fails this test until somebody says, in the test, that it is
// not a credential.
func TestSlotSerialisesOnlyTheseFields(t *testing.T) {
	allowed := map[string]bool{
		"slot": true, "accountId": true, "workspaceId": true, "email": true,
		"home": true, "alias": true, "addedAt": true, "lastUsed": true,
		"custody": true,
	}
	allowedCustody := map[string]bool{
		"captured": true, "identityVerified": true,
		"accessTokenUsable": true, "loginOrigin": true,
		"refreshAuthority": true, "verifiedAt": true,
	}

	full := Slot{
		Slot: 1, AccountID: "a", WorkspaceID: "w", Email: "e@x.test",
		Home: "01-a", Alias: "al", AddedAt: time.Now(), LastUsed: time.Now(),
		Custody: Custody{Captured: true, IdentityVerified: true,
			AccessTokenUsable: true, Origin: OriginLoggedInSlot,
			Authority: AuthorityCodexInSlot, VerifiedAt: time.Now()},
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	for name := range got {
		if !allowed[name] {
			t.Errorf("Slot serialises an unexpected field %q; if it is not a credential, add it here", name)
		}
	}
	for name := range allowed {
		if _, ok := got[name]; !ok {
			t.Errorf("Slot no longer serialises %q; this list is stale", name)
		}
	}

	var custody map[string]json.RawMessage
	if err := json.Unmarshal(got["custody"], &custody); err != nil {
		t.Fatal(err)
	}
	for name := range custody {
		if !allowedCustody[name] {
			t.Errorf("Custody serialises an unexpected field %q", name)
		}
	}
}

// And nothing token-shaped reaches the file, including the shape the
// first sweep missed: an OPAQUE refresh token, which is not a JWT.
func TestNoCredentialShapeReachesTheStoredFile(t *testing.T) {
	isolate(t)

	if err := Mutate(func(s *Store) error { return s.Add(aSlot(1)) }); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(onDisk)
	if !strings.Contains(text, "user-1") {
		t.Fatal("the fixture's identity did not reach the file, so this asserts nothing")
	}
	for _, bad := range []string{
		"eyJ",     // a JWT header
		"Bearer ", // an authorization header
		"sk-",     // an API key
		"rt_",     // an opaque refresh token prefix
		"refresh_token", "access_token", "id_token",
	} {
		if strings.Contains(text, bad) {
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
	if err := s.save(); err != nil {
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
	if err := s.save(); err != nil {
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
		if err := s2.save(); err != nil {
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

// The same catastrophe as a duplicate identity, from the other side:
// two captures into one home means the second overwrites the first, and
// the first account's rotating refresh token is destroyed. It is also a
// deletion primitive — removing one slot takes the directory the other
// is still using.
func TestTwoSlotsCannotShareAManagedHome(t *testing.T) {
	isolate(t)
	s, _ := Load()

	alice := aSlot(1)
	alice.Home = "01-shared"
	if err := s.Add(alice); err != nil {
		t.Fatal(err)
	}

	// A different account, same directory, spelled the same.
	bob := aSlot(2)
	bob.Home = "01-shared"
	if err := s.Add(bob); !errors.Is(err, ErrHomeAlreadyUsed) {
		t.Fatalf("Add(bob) = %v, want ErrHomeAlreadyUsed", err)
	}

	// And spelled differently. A byte comparison misses this one.
	carol := aSlot(3)
	carol.Home = "./01-shared/../01-shared"
	if err := s.Add(carol); !errors.Is(err, ErrHomeAlreadyUsed) {
		t.Fatalf("Add(carol) = %v, want ErrHomeAlreadyUsed", err)
	}

	// Replace must not get there either.
	dave := aSlot(4)
	if err := s.Add(dave); err != nil {
		t.Fatal(err)
	}
	dave.Home = "01-shared"
	if err := s.Replace(dave); !errors.Is(err, ErrHomeAlreadyUsed) {
		t.Fatalf("Replace = %v, want ErrHomeAlreadyUsed", err)
	}
}

// A symlink passes every lexical check ever written. Review pointed a
// slot home at ~/.codex through one and both HomePath and Validate
// returned nil — a removal through it would have destroyed the user's
// real login.
func TestAHomeThatResolvesOutsideTheRootThroughASymlinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privilege on Windows")
	}
	home := isolate(t)

	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	// The thing a removal must never reach.
	native := filepath.Join(home, ".codex")
	if err := os.MkdirAll(native, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(accounts, "01-x")
	if err := os.Symlink(native, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	sl := aSlot(1)
	sl.Home = "01-x"
	if _, err := sl.HomePath(); err == nil {
		t.Error("a home symlinked to the native Codex home resolved")
	}
	if err := sl.Validate(); err == nil {
		t.Error("it validated")
	}
	s, _ := Load()
	if err := s.Add(sl); err == nil {
		t.Error("it was added to the store")
	}
}

// A real directory inside the root still works — the symlink check must
// not refuse everything, and on macOS the temp dir is itself reached
// through /var -> /private/var.
func TestARealHomeInsideTheRootStillResolves(t *testing.T) {
	isolate(t)

	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(accounts, "01-person1"), 0o700); err != nil {
		t.Fatal(err)
	}
	sl := aSlot(1)
	if _, err := sl.HomePath(); err != nil {
		t.Fatalf("a real directory under the accounts root was refused: %v", err)
	}
}

// One account recorded twice under two spellings. The workspace half is
// the sharper one: a cosmetic difference there was read affirmatively as
// "two workspaces, two refresh tokens, this is fine".
func TestCosmeticDifferencesDoNotAdmitASecondSlot(t *testing.T) {
	isolate(t)

	for name, mutate := range map[string]func(*Slot){
		"upper-cased account id":   func(s *Slot) { s.AccountID = strings.ToUpper(s.AccountID) },
		"trailing space":           func(s *Slot) { s.AccountID += " " },
		"leading space":            func(s *Slot) { s.AccountID = " " + s.AccountID },
		"non-breaking space":       func(s *Slot) { s.AccountID += " " },
		"workspace trailing space": func(s *Slot) { s.WorkspaceID += " " },
		"workspace upper-cased":    func(s *Slot) { s.WorkspaceID = strings.ToUpper(s.WorkspaceID) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := Load()
			s.Slots = nil
			first := aSlot(1)
			if err := s.Add(first); err != nil {
				t.Fatal(err)
			}
			second := aSlot(2)
			second.AccountID = first.AccountID
			second.WorkspaceID = first.WorkspaceID
			second.Email = first.Email
			mutate(&second)
			// Refused is the requirement; WHICH guard fires is not.
			// Padded ids are rejected by Validate before the duplicate
			// check ever runs, and a stricter refusal arriving earlier is
			// a better outcome than the one this test was written for.
			err := s.Add(second)
			if err == nil {
				t.Fatalf("a second slot for one account was accepted (%s)", name)
			}
			if !errors.Is(err, ErrAccountAlreadyManaged) &&
				!strings.Contains(err.Error(), "whitespace") &&
				!strings.Contains(err.Error(), "control character") {
				t.Errorf("Add = %v, want a duplicate or a validation refusal", err)
			}
			if len(s.Slots) != 1 {
				t.Errorf("the store holds %d slots, want only the first", len(s.Slots))
			}
		})
	}
}

// Whitespace and control bytes cannot be part of a real provider
// identifier, and they are how one account gets recorded twice.
func TestAnIdWithWhitespaceOrControlCharactersIsRefused(t *testing.T) {
	isolate(t)

	for name, mutate := range map[string]func(*Slot){
		"account id padded":   func(s *Slot) { s.AccountID = " user-1 " },
		"workspace padded":    func(s *Slot) { s.WorkspaceID = "ws-1\n" },
		"account id with esc": func(s *Slot) { s.AccountID = "user-\x1b[2J1" },
	} {
		t.Run(name, func(t *testing.T) {
			sl := aSlot(1)
			mutate(&sl)
			if err := sl.Validate(); err == nil {
				t.Error("it validated")
			}
		})
	}
}

// Add and Replace compare a CANDIDATE against the set; neither notices a
// set that arrived broken — hand-edited, half-restored, or synced across
// two machines.
func TestAStoreThatArrivedBrokenIsRefusedNotGuessedAt(t *testing.T) {
	isolate(t)

	for name, body := range map[string]string{
		"one slot number twice": `{"version":1,"slots":[
			{"slot":1,"accountId":"a","home":"01-a"},
			{"slot":1,"accountId":"b","home":"02-b"}]}`,
		"one account twice": `{"version":1,"slots":[
			{"slot":1,"accountId":"a","home":"01-a"},
			{"slot":2,"accountId":"a","home":"02-b"}]}`,
		"two slots one home": `{"version":1,"slots":[
			{"slot":1,"accountId":"a","home":"01-a"},
			{"slot":2,"accountId":"b","home":"01-a"}]}`,
		"one alias twice": `{"version":1,"slots":[
			{"slot":1,"accountId":"a","home":"01-a","alias":"w"},
			{"slot":2,"accountId":"b","home":"02-b","alias":"w"}]}`,
		"a record that escapes": `{"version":1,"slots":[
			{"slot":1,"accountId":"a","home":"../../../.codex"}]}`,
		"a slot numbered zero": `{"version":1,"slots":[
			{"slot":0,"accountId":"a","home":"01-a"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
				t.Fatal(err)
			}
			path, _ := storePath()
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(); err == nil {
				t.Error("a broken store loaded silently")
			}
		})
	}
}

// A version this build does not understand is refused — including the
// versions below the current one, which the first check's != happened to
// cover and a > would not.
func TestEveryUnknownStoreVersionIsRefused(t *testing.T) {
	isolate(t)

	for _, body := range []string{
		`{"version":99,"slots":[]}`,
		`{"version":0,"slots":[]}`,
		`{"slots":[]}`,
		`{}`,
	} {
		if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
			t.Fatal(err)
		}
		path, _ := storePath()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil {
			t.Errorf("version body %s was accepted", body)
		}
	}
}

// A slot number already in use is refused.
func TestASlotNumberCannotBeClaimedTwice(t *testing.T) {
	isolate(t)
	s, _ := Load()

	if err := s.Add(aSlot(1)); err != nil {
		t.Fatal(err)
	}
	again := aSlot(2)
	again.Slot = 1
	if err := s.Add(again); !errors.Is(err, ErrSlotExists) {
		t.Fatalf("Add = %v, want ErrSlotExists", err)
	}
}

// Replace must validate what it stores, or it becomes the way a
// traversal home or a slot number of zero gets in.
func TestReplaceValidatesWhatItStores(t *testing.T) {
	isolate(t)
	s, _ := Load()
	if err := s.Add(aSlot(1)); err != nil {
		t.Fatal(err)
	}

	bad := aSlot(1)
	bad.Home = "../../../.codex"
	if err := s.Replace(bad); err == nil {
		t.Error("Replace stored a traversal home")
	}
	bad2 := aSlot(1)
	bad2.AccountID = ""
	if err := s.Replace(bad2); err == nil {
		t.Error("Replace stored a record naming no account")
	}
}

// Store code must never fabricate the one custody fact no observation
// can establish.
func TestAddNeverClaimsRefreshOwnershipOrAUsableToken(t *testing.T) {
	isolate(t)
	s, _ := Load()

	sl := aSlot(1) // custody left zero, as a caller that has not verified would
	if err := s.Add(sl); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Custody.Active() {
		t.Error("Add made the slot active; only an official login into the slot's own home does that")
	}
	if got.Custody.AccessTokenUsable {
		t.Error("Add claimed a usable access token without anything having tried one")
	}
	if got.Custody.Captured || got.Custody.IdentityVerified {
		t.Error("Add claimed custody facts the caller did not assert")
	}
}

// A failed write must leave the previous store intact, not truncated.
// The earlier test named atomicity and only did sequential round-trips,
// which a plain WriteFile passes identically.
func TestAFailedWriteLeavesThePreviousStoreIntact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not block writes the same way")
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	isolate(t)

	if err := Mutate(func(s *Store) error { return s.Add(aSlot(1)) }); err != nil {
		t.Fatal(err)
	}
	path, _ := storePath()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Make the directory unwritable, so the temp file cannot be created
	// and the rename can never happen.
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err = Mutate(func(s *Store) error { return s.Add(aSlot(2)) })
	if err == nil {
		t.Fatal("a write into an unwritable directory reported success")
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the previous store is gone: %v", err)
	}
	if string(after) != string(before) {
		t.Error("a failed write changed the stored file")
	}
	if _, err := Load(); err != nil {
		t.Errorf("the store no longer parses after a failed write: %v", err)
	}
}

// Slots are stored in slot order, so two saves of the same set produce
// the same bytes and a diff of the file means something.
func TestSlotsAreStoredInOrder(t *testing.T) {
	isolate(t)

	if err := Mutate(func(s *Store) error {
		_ = s.Add(aSlot(3))
		_ = s.Add(aSlot(1))
		return s.Add(aSlot(2))
	}); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for i, sl := range got.Slots {
		if sl.Slot != i+1 {
			t.Fatalf("stored order is %v, want ascending", func() []int {
				out := []int{}
				for _, s := range got.Slots {
					out = append(out, s.Slot)
				}
				return out
			}())
		}
	}
}

// A symlink INSIDE the accounts root puts two slots on one directory.
//
// Review of #114 found this: every lexical check passes, containedOnDisk
// passes (the link resolves inside the root), and Add and Check both
// returned nil while two slot records claimed one auth.json — one
// rotating refresh lifecycle with two claimed owners. It is also a
// deletion primitive: removing the alias slot walks the link and
// destroys the real slot's home.
//
// Not reachable from Capture, which refuses a pre-existing destination.
// Reachable exactly where Check is meant to help: a hand-edited store, a
// half-restored backup, a ~/.cux synced between machines.
func TestASymlinkInsideTheAccountsRootCannotAliasTwoSlots(t *testing.T) {
	isolate(t)
	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(accounts, "01-real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(accounts, "02-alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	s, _ := Load()
	alice := aSlot(1)
	alice.Home = "01-real"
	if err := s.Add(alice); err != nil {
		t.Fatal(err)
	}
	bob := aSlot(2)
	bob.Home = "02-alias"
	if err := s.Add(bob); !errors.Is(err, ErrHomeAlreadyUsed) {
		t.Fatalf("Add through a symlink = %v, want ErrHomeAlreadyUsed", err)
	}
}

// macOS stores one directory name in one normalisation and finds it
// under either, so the two Unicode spellings of "café" are one
// directory and were two accepted slots. Same consequence as the
// symlink case, same route in.
func TestTwoUnicodeSpellingsOfOneDirectoryCannotAliasTwoSlots(t *testing.T) {
	isolate(t)
	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	const nfc = "01-café"  // é as one rune
	const nfd = "01-café" // e + combining acute
	if err := os.MkdirAll(filepath.Join(accounts, nfc), 0o700); err != nil {
		t.Fatal(err)
	}
	// Only meaningful where the filesystem normalises. Elsewhere these
	// really are two directories and two slots is the right answer.
	if _, err := os.Stat(filepath.Join(accounts, nfd)); err != nil {
		t.Skip("this filesystem keeps the two spellings apart")
	}

	s, _ := Load()
	alice := aSlot(1)
	alice.Home = nfc
	if err := s.Add(alice); err != nil {
		t.Fatal(err)
	}
	bob := aSlot(2)
	bob.Home = nfd
	if err := s.Add(bob); !errors.Is(err, ErrHomeAlreadyUsed) {
		t.Fatalf("Add of the other spelling = %v, want ErrHomeAlreadyUsed", err)
	}
}

// The four custody facts are only worth keeping apart if they are
// trusted. Review of #114 loaded a store claiming refreshOwned with
// captured false — cux owning a credential it never took — and Check
// said nothing.
func TestCustodyCannotClaimWhatItCannotHave(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Custody
		want bool // want an error
	}{
		{"an origin without captured", Custody{Origin: OriginCopiedNative, Authority: AuthorityNativeHome}, true},
		{"Codex-owned refresh on a copied credential", Custody{Captured: true, IdentityVerified: true,
			VerifiedAt: time.Now(), Origin: OriginCopiedNative, Authority: AuthorityCodexInSlot}, true},
		{"a login with no stated authority", Custody{Captured: true, IdentityVerified: true,
			VerifiedAt: time.Now(), Origin: OriginLoggedInSlot}, true},
		{"an authority with no origin", Custody{Captured: true, IdentityVerified: true,
			VerifiedAt: time.Now(), Authority: AuthorityCodexInSlot}, true},
		{"an origin cux does not recognise", Custody{Captured: true, IdentityVerified: true,
			VerifiedAt: time.Now(), Origin: LoginOrigin("invented")}, true},
		{"a slot Codex logged into", Custody{Captured: true, IdentityVerified: true,
			VerifiedAt: time.Now(), Origin: OriginLoggedInSlot, Authority: AuthorityCodexInSlot}, false},
		{"verified without captured", Custody{IdentityVerified: true, VerifiedAt: time.Now()}, true},
		{"usable without captured", Custody{AccessTokenUsable: true, VerifiedAt: time.Now()}, true},
		{"usable on an unverified identity", Custody{Captured: true, AccessTokenUsable: true, VerifiedAt: time.Now()}, true},
		{"a verification time with nothing verified", Custody{Captured: true, VerifiedAt: time.Now()}, true},
		{"a verification with no time", Custody{Captured: true, IdentityVerified: true}, true},
		{"what a capture actually writes", Custody{Captured: true, IdentityVerified: true, VerifiedAt: time.Now()}, false},
		{"captured but nothing verified yet", Custody{Captured: true}, false},
		{"the zero value", Custody{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			s, _ := Load()
			sl := aSlot(1)
			sl.Custody = tc.c
			if err := s.Add(sl); err != nil {
				t.Fatal(err)
			}
			err := s.Check()
			if tc.want != (err != nil) {
				t.Fatalf("Check() = %v, want error: %v", err, tc.want)
			}
		})
	}
}

// The cache key must separate every pair of slots that are different
// accounts, and join every pair that are the same one.
//
// Injectivity is asserted over inputs chosen to break a
// join-on-separator key: ids that contain the separator, and the
// workspace-present/absent pair that #113 already found walking around
// the identity check.
func TestTheCacheKeyCannotCollapseTwoSlotsIntoOne(t *testing.T) {
	key := func(account, workspace string) string {
		return Slot{AccountID: account, WorkspaceID: workspace}.CacheKey()
	}
	pairs := [][2][2]string{
		{{"user-a", "ws-1"}, {"user-b", "ws-1"}},
		{{"user-a", "ws-1"}, {"user-a", "ws-2"}},
		{{"user-a", ""}, {"user-a", "ws-1"}},
		{{"user-a", ""}, {"", "user-a"}},
		{{"a", "bc"}, {"ab", "c"}},
		{{"a|b", "c"}, {"a", "b|c"}},
		{{"a\x00b", "c"}, {"a", "b\x00c"}},
	}
	for _, p := range pairs {
		if k1, k2 := key(p[0][0], p[0][1]), key(p[1][0], p[1][1]); k1 == k2 {
			t.Errorf("%v and %v share the cache key %q", p[0], p[1], k1)
		}
	}
	// And the same seat, spelled the way normaliseID folds, is one key.
	if key("User-A", "WS-1") != key("  user-a  ", "ws-1") {
		t.Error("one seat produced two cache keys")
	}
}
