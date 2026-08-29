package codexslots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The ownership domain is anchored on the PASSWD home, which is the
	// whole point of #122 — so it does NOT move when HOME does, and a
	// test that sets only HOME writes claims into the developer's real
	// ~/.cux-ownership and blocks their real captures. Same hazard as
	// SAFETY-007, reintroduced by the fix for #122; pinned here and
	// guarded by each package's TestMain.
	t.Setenv(ownership.EnvDomain, filepath.Join(home, "ownership-domain"))
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return home
}

// nativeCodex stands in for the user's real ~/.codex. Every destructive
// test asserts this file is still here and still says this afterwards.
const nativeToken = "THE USER'S REAL NATIVE REFRESH TOKEN"

func nativeCodex(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(nativeToken), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertNativeIntact(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatalf("the native Codex login is gone: %v", err)
	}
	if string(b) != nativeToken {
		t.Fatalf("the native Codex login changed: %q", b)
	}
}

// seed writes a slot and creates its home with a credential in it,
// bypassing capture so hostile records can be built directly.
func seed(t *testing.T, slot int, account, home string, create bool) codexstore.Slot {
	t.Helper()
	sl := codexstore.Slot{
		Slot:        slot,
		AccountID:   account,
		WorkspaceID: "ws-1",
		Email:       account + "@example.test",
		Home:        home,
		AddedAt:     time.Now().UTC(),
		Custody: codexstore.Custody{
			Captured:         true,
			IdentityVerified: true,
			VerifiedAt:       time.Now().UTC(),
		},
	}
	if create {
		accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(accounts, home)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte("managed-"+account), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := codexstore.Repair(func(s *codexstore.Store) error {
		s.Slots = append(s.Slots, sl)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return sl
}

func accountsDir(t *testing.T) string {
	t.Helper()
	d, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The ordinary case, and the only one where anything is deleted.
func TestRemoveDeletesTheSlotAndItsHome(t *testing.T) {
	isolate(t)
	native := nativeCodex(t)
	seed(t, 1, "user-a", "01-a", true)
	seed(t, 2, "user-b", "02-b", true)

	got, err := Remove(1, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccountID != "user-a" {
		t.Errorf("removed %q, want user-a", got.AccountID)
	}
	if _, err := os.Lstat(filepath.Join(accountsDir(t), "01-a")); !os.IsNotExist(err) {
		t.Errorf("slot 1's home survived: %v", err)
	}
	// The other slot is untouched, in both places.
	if _, err := os.Stat(filepath.Join(accountsDir(t), "02-b", "auth.json")); err != nil {
		t.Errorf("slot 2's credential was destroyed: %v", err)
	}
	entries, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Slot.Slot != 2 {
		t.Errorf("after removing slot 1 the store holds %+v", entries)
	}
	assertNativeIntact(t, native)
}

func TestRemovingASlotThatIsNotThereSaysSo(t *testing.T) {
	isolate(t)
	seed(t, 1, "user-a", "01-a", true)
	if _, err := Remove(9, ""); !errors.Is(err, codexstore.ErrSlotMissing) {
		t.Fatalf("Remove(9) = %v, want ErrSlotMissing", err)
	}
	if _, err := os.Stat(filepath.Join(accountsDir(t), "01-a", "auth.json")); err != nil {
		t.Errorf("a missing-slot removal deleted something: %v", err)
	}
}

// A capture that failed after its store write leaves a record naming a
// home that was never created. Removing it must work, not refuse —
// otherwise that state is permanent.
func TestASlotWhoseHomeWasNeverCreatedIsStillRemovable(t *testing.T) {
	isolate(t)
	seed(t, 1, "user-a", "01-a", false)
	if _, err := Remove(1, ""); err != nil {
		t.Fatalf("removing a dangling record: %v", err)
	}
	entries, _ := List()
	if len(entries) != 0 {
		t.Errorf("the dangling record survived: %+v", entries)
	}
}

// The threat model #115 names. Each of these is a slot record that, if
// followed, destroys something that is not cux's to destroy.
func TestHostileHomeMetadataIsRefusedAndNothingIsDeleted(t *testing.T) {
	for _, tc := range []struct {
		name string
		// home is built once the temp dirs exist, so it can point at them.
		home func(t *testing.T, native, accounts string) string
	}{
		{"the native home by absolute path", func(_ *testing.T, native, _ string) string {
			return native
		}},
		{"climbing out with ..", func(_ *testing.T, native, accounts string) string {
			rel, _ := filepath.Rel(accounts, native)
			return rel
		}},
		{"a symlink to the native home", func(t *testing.T, native, accounts string) string {
			if err := os.Symlink(native, filepath.Join(accounts, "01-link")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			return "01-link"
		}},
		{"a symlink to another slot's home", func(t *testing.T, _, accounts string) string {
			other := filepath.Join(accounts, "02-real")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(other, "auth.json"), []byte("slot two"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, filepath.Join(accounts, "01-link")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			return "01-link"
		}},
		{"a file rather than a directory", func(t *testing.T, _, accounts string) string {
			if err := os.WriteFile(filepath.Join(accounts, "01-file"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return "01-file"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			native := nativeCodex(t)
			accounts := accountsDir(t)
			seed(t, 1, "user-a", tc.home(t, native, accounts), false)

			_, err := Remove(1, "")
			if err == nil {
				t.Fatal("a hostile home record was followed")
			}
			// One error class for every hostile record, so a caller
			// refuses rather than branching — and so the CLI's "nothing
			// was deleted" reassurance fires for all of them, which it
			// did not when HomePath's error was returned bare.
			if !errors.Is(err, ErrHomeNotOurs) {
				t.Errorf("err = %v, want it to be ErrHomeNotOurs", err)
			}
			assertNativeIntact(t, native)
			// And whatever else was there is still there.
			if _, statErr := os.Stat(filepath.Join(accounts, "02-real", "auth.json")); statErr != nil &&
				!os.IsNotExist(statErr) {
				t.Errorf("unexpected: %v", statErr)
			}
			if strings.Contains(tc.name, "another slot") {
				if _, err := os.Stat(filepath.Join(accounts, "02-real", "auth.json")); err != nil {
					t.Errorf("the other slot's credential was destroyed: %v", err)
				}
			}
		})
	}
}

// Two slots that resolve to one directory: deleting either destroys the
// other's credential. The store refuses to create this, and Check
// refuses to load it — but Remove runs under Repair so that it CAN open
// such a store, which is exactly why it has to ask again itself.
func TestRemovingOneOfTwoSlotsSharingADirectoryIsRefused(t *testing.T) {
	isolate(t)
	native := nativeCodex(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-shared", true)
	if err := os.Symlink(filepath.Join(accounts, "01-shared"), filepath.Join(accounts, "02-alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	seed(t, 2, "user-b", "02-alias", false)

	if _, err := Remove(2, ""); !errors.Is(err, ErrHomeNotOurs) {
		t.Fatalf("Remove(2) = %v, want ErrHomeNotOurs", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, "01-shared", "auth.json")); err != nil {
		t.Errorf("slot 1's credential was destroyed by removing slot 2: %v", err)
	}
	assertNativeIntact(t, native)
}

// A store Check would refuse must still be listable and repairable.
// Otherwise the only way out is hand-editing the JSON, which is the
// route that produced the damage.
func TestABrokenStoreCanStillBeListedAndRepaired(t *testing.T) {
	isolate(t)
	seed(t, 1, "user-a", "01-a", true)
	seed(t, 2, "user-a", "02-a", true) // the same account twice

	if _, err := codexstore.Load(); err == nil {
		t.Fatal("Load accepted a store holding one account twice")
	}

	entries, err := List()
	if err != nil {
		t.Fatalf("list refused a broken store: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("list reported %d slots, want both", len(entries))
	}
	var reported bool
	for _, e := range entries {
		for _, p := range e.Problems {
			if errors.Is(p, codexstore.ErrAccountAlreadyManaged) {
				reported = true
			}
		}
	}
	if !reported {
		t.Error("list showed a duplicated account without saying so")
	}

	if _, err := Remove(2, ""); err != nil {
		t.Fatalf("removing the duplicate: %v", err)
	}
	if _, err := codexstore.Load(); err != nil {
		t.Errorf("the store is still broken after the repair: %v", err)
	}
}

func TestAliasesAreSetClearedAndCannotCollide(t *testing.T) {
	isolate(t)
	seed(t, 1, "user-a", "01-a", true)
	seed(t, 2, "user-b", "02-b", true)

	if err := SetAlias(1, "work"); err != nil {
		t.Fatal(err)
	}
	if err := SetAlias(2, "work"); err == nil {
		t.Fatal("two slots were allowed to answer to one alias")
	}
	if err := SetAlias(1, ""); err != nil {
		t.Fatalf("clearing an alias: %v", err)
	}
	if err := SetAlias(2, "work"); err != nil {
		t.Fatalf("the alias was not released: %v", err)
	}
}

// A home that is a symlink to a directory inside the accounts root that
// no other slot claims.
//
// This is the case that isolates the symlink refusal. A symlink OUT of
// the root is already refused by HomePath, and a symlink onto another
// slot's home is caught by the shared-directory check — so without this
// the symlink refusal could be deleted with the suite still green.
// Following it would unlink the link, report success, and leave the
// credential exactly where it was: a removal that removed nothing.
func TestAHomeThatIsASymlinkToAnUnclaimedDirectoryIsRefused(t *testing.T) {
	isolate(t)
	native := nativeCodex(t)
	accounts := accountsDir(t)

	target := filepath.Join(accounts, "keep-me")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "auth.json"), []byte("a credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(accounts, "01-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	seed(t, 1, "user-a", "01-link", false)

	_, err := Remove(1, "")
	if !errors.Is(err, ErrHomeNotOurs) {
		t.Fatalf("Remove = %v, want ErrHomeNotOurs", err)
	}
	// The message, not just the refusal. "not a directory" already
	// refuses this — the symlink branch exists so the user is told what
	// is actually wrong, and that is only true while something checks.
	if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("error = %q, want it to name the symlink", err)
	}
	if _, err := os.Stat(filepath.Join(target, "auth.json")); err != nil {
		t.Errorf("the credential behind the symlink was destroyed: %v", err)
	}
	assertNativeIntact(t, native)
}

// Two slots on one directory with NO symlink involved, so only the
// shared-directory check can catch it. "./01-shared/../01-shared" is a
// different string and the same directory.
func TestTwoSlotsOnOneDirectoryWithoutASymlinkIsRefused(t *testing.T) {
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-shared", true)
	seed(t, 2, "user-b", "./01-shared/../01-shared", false)

	if _, err := Remove(2, ""); !errors.Is(err, ErrHomeNotOurs) {
		t.Fatalf("Remove(2) = %v, want ErrHomeNotOurs", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, "01-shared", "auth.json")); err != nil {
		t.Errorf("slot 1's credential was destroyed: %v", err)
	}
}

// When the deletion fails, the record must survive.
//
// This is what pins the ORDER. Remove deletes the home and then forgets
// the slot; reversing that saves a store with no record while the home
// and its credential are still on disk — an orphan nothing will ever
// list or clean up, which is the same defect both reviewers found in
// capture, reached from the other direction.
//
// The delete is made to fail by making the slot's own home unwritable,
// so auth.json cannot be unlinked from it and the credential genuinely
// survives. (Making the ACCOUNTS directory unwritable is not enough:
// RemoveAll still empties the home, failing only on the final rmdir —
// the directory stays but the credential is already gone.)
// accounts.json lives a level up and stays writable, so a save would
// have succeeded had the code reached it.
func TestAFailedDeletionLeavesTheRecordInPlace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-a", true)

	home := filepath.Join(accounts, "01-a")
	if err := os.Chmod(home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })

	if _, err := Remove(1, ""); err == nil {
		t.Fatal("removal reported success with an undeletable home")
	}
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}

	// The credential is still there, so the record naming it must be too.
	if _, err := os.Stat(filepath.Join(accounts, "01-a", "auth.json")); err != nil {
		t.Fatalf("the home was deleted after all: %v", err)
	}
	entries, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("the record was dropped while its credential survived: %+v", entries)
	}
}

// The race the os.Root backstop exists for, on the home shape where it
// is the difference between safe and not.
//
// Slot.Home may be "sub/dir". HomePath validates the whole path, but
// between that check and the deletion an INTERMEDIATE component can be
// replaced with a symlink pointing anywhere — and plain RemoveAll would
// follow it straight out of the managed tree. os.Root resolves each
// component relative to the opened directory and refuses what escapes.
//
// A single-component home would not distinguish the two: Go's RemoveAll
// unlinks a symlink rather than recursing through it, so it is already
// safe there. That is exactly why this test uses a nested home.
func TestASymlinkPlantedAfterTheChecksCannotRedirectTheDeletion(t *testing.T) {
	isolate(t)
	native := nativeCodex(t)
	accounts := accountsDir(t)

	// The native home holds a directory with the same trailing name as
	// the slot's, so a followed symlink would destroy something real.
	if err := os.MkdirAll(filepath.Join(native, "01-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(native, "01-a", "auth.json"), []byte(nativeToken), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(accounts, "sub", "01-a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(accounts, "sub", "01-a", "auth.json"), []byte("managed"), 0o600); err != nil {
		t.Fatal(err)
	}
	seed(t, 1, "user-a", filepath.Join("sub", "01-a"), false)

	swapped := false
	old := afterChecks
	afterChecks = func() {
		if swapped {
			return
		}
		swapped = true
		if err := os.RemoveAll(filepath.Join(accounts, "sub")); err != nil {
			t.Fatal(err)
		}
		// The intermediate component now points at the user's real
		// Codex directory.
		if err := os.Symlink(native, filepath.Join(accounts, "sub")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	t.Cleanup(func() { afterChecks = old })

	_, _ = Remove(1, "")

	if !swapped {
		t.Fatal("the seam never ran, so this test asserts nothing")
	}
	if _, err := os.Stat(filepath.Join(native, "01-a", "auth.json")); err != nil {
		t.Fatalf("the deletion followed the planted symlink out of the managed root: %v", err)
	}
	assertNativeIntact(t, native)
}

// A failed save must not leave a home with no record. Deleting before
// the write is what guarantees it: the survivor is a record naming a
// directory that is gone, which list shows and remove clears.
func TestAFailedSaveLeavesNoHomeWithoutARecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-a", true)

	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil { // accounts.json unwritable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	_, removeErr := Remove(1, "")
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if removeErr == nil {
		t.Fatal("removal reported success with an unwritable store")
	}

	// The home is gone and the record remains: the recoverable half.
	if _, err := os.Lstat(filepath.Join(accounts, "01-a")); !os.IsNotExist(err) {
		t.Errorf("the home survived a failed save: %v", err)
	}
	entries, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("the record went missing while its home was deleted: %+v", entries)
	}
	if entries[0].Present {
		t.Error("list reports the home as present when it was deleted")
	}
	// And it is removable a second time, so the state is not a dead end.
	if _, err := Remove(1, ""); err != nil {
		t.Errorf("the dangling record could not be cleared: %v", err)
	}
}

// A twin record naming the same directory by ABSOLUTE path.
//
// Review's HIGH-1. sharesHome used to `continue` past any record whose
// HomePath failed, so a record cux could not resolve was treated as
// proof of no conflict — for a guard protecting a single-use refresh
// token, exactly backwards. An absolute home is the natural thing a
// hand-editor writes, and the twin's credential was deleted with a
// success message.
func TestATwinNamingTheSameDirectoryAbsolutelyIsNotInvisible(t *testing.T) {
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-shared", true)

	// Slot 2 names the same directory the one way HomePath refuses.
	if err := codexstore.Repair(func(s *codexstore.Store) error {
		s.Slots = append(s.Slots, codexstore.Slot{
			Slot: 2, AccountID: "user-b", WorkspaceID: "ws-1",
			Email: "b@example.test", Home: filepath.Join(accounts, "01-shared"),
			AddedAt: time.Now().UTC(),
			Custody: codexstore.Custody{Captured: true},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(1, ""); !errors.Is(err, ErrHomeNotOurs) {
		t.Fatalf("Remove(1) = %v, want ErrHomeNotOurs", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, "01-shared", "auth.json")); err != nil {
		t.Errorf("the twin's credential was destroyed: %v", err)
	}
}

// The same, for a twin that shares a directory while carrying the SAME
// slot number. sharesHome identified records by slot number, so the twin
// was skipped by the "not me" test every time — and Repair exists
// precisely so a store holding one number twice can be opened.
func TestASlotNumberHeldTwiceIsRefusedRatherThanGuessedAt(t *testing.T) {
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 2, "user-a", "02-a", true)
	seed(t, 2, "user-b", "02-b", true)

	_, err := Remove(2, "")
	if !errors.Is(err, codexstore.ErrSlotAmbiguous) {
		t.Fatalf("Remove(2) = %v, want ErrSlotAmbiguous", err)
	}
	for _, home := range []string{"02-a", "02-b"} {
		if _, err := os.Stat(filepath.Join(accounts, home, "auth.json")); err != nil {
			t.Errorf("%s was destroyed by an ambiguous removal: %v", home, err)
		}
	}
}

// The confirmation prompt reads without the lock, so the slot can be
// reassigned while the user is deciding. The account they were SHOWN is
// carried into the locked removal and re-checked there.
func TestASlotThatChangedSinceItWasShownIsNotRemoved(t *testing.T) {
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-a", true)

	// The user was shown user-a; by the time they answer, slot 1 holds
	// someone else.
	if err := codexstore.Repair(func(s *codexstore.Store) error {
		s.Slots[0].AccountID = "user-someone-else"
		s.Slots[0].Email = "else@example.test"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := Remove(1, "user-a"); !errors.Is(err, ErrSlotChanged) {
		t.Fatalf("Remove = %v, want ErrSlotChanged", err)
	}
	if _, err := os.Stat(filepath.Join(accounts, "01-a", "auth.json")); err != nil {
		t.Errorf("an account the user was never shown was destroyed: %v", err)
	}
	// And the expectation is optional: no expectation, no refusal.
	if _, err := Remove(1, ""); err != nil {
		t.Errorf("removal with no expectation was refused: %v", err)
	}
}

// A home with a NUL byte: nothing is deleted either way, but the
// refusal must still carry ErrHomeNotOurs or the CLI drops its
// "nothing was deleted" line for exactly the record that most needs it.
func TestAnUnexaminableHomeStillRefusesInTheRightClass(t *testing.T) {
	isolate(t)
	seed(t, 1, "user-a", "01-a\x00", false)
	if _, err := Remove(1, ""); !errors.Is(err, ErrHomeNotOurs) {
		t.Fatalf("Remove = %v, want ErrHomeNotOurs", err)
	}
}

// Review's HIGH-2. The accounts directory itself is replaced with a
// symlink to the native Codex home inside the race window. Resolving
// the root as a PATH after the checks meant the kernel barrier was
// enforced perfectly against the wrong tree, and the reviewer deleted
// the user's real credential that way. An open handle cannot be
// redirected after the fact.
func TestSwappingTheAccountsDirectoryItselfCannotRedirectTheDeletion(t *testing.T) {
	isolate(t)
	native := nativeCodex(t)
	accounts := accountsDir(t)

	// A home shaped so the same relative name exists in both trees.
	if err := os.MkdirAll(filepath.Join(accounts, "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	seed(t, 1, "user-a", "auth.json", false)

	swapped := false
	old := afterChecks
	afterChecks = func() {
		if swapped {
			return
		}
		swapped = true
		if err := os.RemoveAll(accounts); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(native, accounts); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	t.Cleanup(func() { afterChecks = old })

	_, _ = Remove(1, "")

	if !swapped {
		t.Fatal("the seam never ran, so this test asserts nothing")
	}
	assertNativeIntact(t, native)
}

// ReleaseError means the credential is GONE, and a caller must be able
// to tell that apart from a removal that did not happen.
//
// Review reproduced the conflation as a lie about a destructive act:
// the release error was returned as the removal's error, so the user
// was told — twice, since a retry then said "there is no slot 1" — that
// nothing had happened, and a scripted caller checking the error
// concluded the credential was still held.
func TestReleaseErrorSaysTheCredentialIsGone(t *testing.T) {
	if !Removed(nil) {
		t.Error("a nil error must mean the slot was removed")
	}
	rel := ReleaseError{Err: errors.New("the registry could not be written")}
	if !Removed(rel) {
		t.Error("a ReleaseError must still mean the credential is gone")
	}
	if !Removed(fmt.Errorf("wrapped: %w", rel)) {
		t.Error("a wrapped ReleaseError must still mean the credential is gone")
	}
	if Removed(ErrHomeNotOurs) {
		t.Error("a refusal must not read as a completed removal")
	}
	if Removed(codexstore.ErrSlotMissing) {
		t.Error("a missing slot must not read as a completed removal")
	}
	// And the message says what happened, so a human reading it is not
	// told the removal failed.
	if !strings.Contains(rel.Error(), "was removed") {
		t.Errorf("ReleaseError = %q, want it to say the slot was removed", rel)
	}
}

// Remove must WRAP a release failure, not return it bare.
//
// The wrapping is the whole contract: Removed() is how a caller tells
// "the credential is gone but the claim was not cleared" from "nothing
// happened". Returning the bare error compiles, passes every other
// test, and silently tells every caller the removal failed — which is
// what independent review found and reproduced.
//
// Forced through a seam, because the state is not otherwise reachable:
// the domain lock is held, the directory has just been created and
// tightened, and the write is atomic.
func TestRemoveWrapsAReleaseFailure(t *testing.T) {
	isolate(t)
	accounts := accountsDir(t)
	seed(t, 1, "user-a", "01-a", true)

	old := releaseFn
	releaseFn = func(*ownership.Session, ownership.Claim) error {
		return errors.New("the registry could not be written")
	}
	t.Cleanup(func() { releaseFn = old })

	slot, err := Remove(1, "")
	if err == nil {
		t.Fatal("a failed release was not reported at all")
	}
	if !Removed(err) {
		t.Errorf("Remove returned %v, which reads as a failed removal", err)
	}
	if slot.Slot != 1 {
		t.Errorf("the removed slot was not reported back: %+v", slot)
	}
	// And the credential really is gone, which is what makes reporting
	// a failure a lie rather than merely pessimistic.
	if _, statErr := os.Stat(filepath.Join(accounts, "01-a")); !os.IsNotExist(statErr) {
		t.Errorf("the home survived: %v", statErr)
	}
}
