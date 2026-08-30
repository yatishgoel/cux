package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/ownership"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/yatishgoel/cux/internal/codexcapture"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// Two slots' credentials differ by CONTENT and by real path.
//
// Both halves are needed and neither implies the other. Two homes with
// identical bytes are two logins for one account, which is the
// duplicate-owner failure. One real path behind two names is two slots
// over one credential, which is the same failure reached the other way.
func TestTwoSlotsShareNoCredentialByContentOrByPath(t *testing.T) {
	isolate(t)

	// Capture two genuinely different accounts, each from its own
	// native home.
	nativeLogin(t, "user-aaa", "ws-a", "a@example.test")
	first, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	nativeLogin(t, "user-bbb", "ws-b", "b@example.test")
	second, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}

	homeA, err := first.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	homeB, err := second.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	// Real paths, resolved. A symlink or a hardlink makes two names one
	// object, and comparing the recorded strings would miss both.
	realA, err := filepath.EvalSymlinks(homeA)
	if err != nil {
		t.Fatal(err)
	}
	realB, err := filepath.EvalSymlinks(homeB)
	if err != nil {
		t.Fatal(err)
	}
	if realA == realB {
		t.Fatalf("both slots resolve to %s", realA)
	}
	fiA, err := os.Stat(filepath.Join(realA, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	fiB, err := os.Stat(filepath.Join(realB, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	// os.SameFile compares device and inode, so it sees a hardlink that
	// no path comparison can.
	if os.SameFile(fiA, fiB) {
		t.Error("both slots' auth.json are the same file")
	}

	// And the contents differ, so neither slot is a copy of the other's
	// login under a different name.
	bA, err := os.ReadFile(filepath.Join(realA, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	bB, err := os.ReadFile(filepath.Join(realB, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(bA) == string(bB) {
		t.Error("both slots hold identical credential bytes")
	}

	// The identities cux recorded are different accounts, not two names
	// for one.
	if first.Slot.AccountID == second.Slot.AccountID {
		t.Error("both slots record the same account id")
	}
	if first.Slot.CacheKey() == second.Slot.CacheKey() {
		t.Error("both slots share a usage cache key")
	}
}

// Managed credential material is not readable by anyone else.
//
// Asserted over the whole chain from the cux root down, not just the
// file: a 0600 auth.json inside a 0755 directory is readable by
// anything that can list the directory and open the file by name.
func TestManagedCredentialMaterialIsNotWorldReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX mode bits: FileInfo reports 0666 for any writable file")
	}
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	res, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	home, err := res.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}

	checked := 0
	for _, p := range []string{
		filepath.Join(home, "auth.json"),
		home,
		filepath.Dir(home), // the accounts directory
		root,
		filepath.Join(root, "accounts.json"),
		paths.BackupRoot(),
	} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is mode %o, which others can read", p, fi.Mode().Perm())
		}
		checked++
	}
	if checked < 6 {
		t.Fatalf("only %d paths checked", checked)
	}
}

// A capture writes nothing outside cux's own provider root.
//
// Fingerprinting the HOME either side and allowing only the provider
// tree to change is what makes this a statement about everything rather
// than about the paths I remembered to check.
func TestACaptureWritesNothingOutsideTheProviderRoot(t *testing.T) {
	home := isolate(t)
	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	// Some unrelated state a real home would have.
	claude := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claude, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claude, ".credentials.json"), []byte("claude's own"), 0o600); err != nil {
		t.Fatal(err)
	}

	beforeClaude := fingerprint(t, claude)
	beforeNative := fingerprint(t, native)

	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}

	if got := fingerprint(t, claude); got != beforeClaude {
		t.Error("a Codex capture modified Claude's directory")
	}
	if got := fingerprint(t, native); got != beforeNative {
		t.Error("a Codex capture modified the native Codex home")
	}

	// And the store lives where it says it does.
	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "accounts.json")); err != nil {
		t.Fatalf("the capture wrote no store where one was expected: %v", err)
	}
}

// cux never holds a Codex token in its own state.
//
// The store is the file most likely to be copied between machines, and
// the one a user is most likely to open. A credential in it would
// outlive every other precaution in the phase.
func TestTheStoreHoldsNoTokenFieldAtAll(t *testing.T) {
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}

	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}

	// An ALLOW-list of the keys the document may contain, not a
	// deny-list of the ones it may not.
	//
	// A deny-list is what let an earlier version pass: a field named
	// "Material" holding an opaque refresh token walked straight past a
	// scan for "token", "secret" and "eyJ". Anything new has to be
	// added here deliberately.
	//
	// It earned its keep immediately: the first run failed on
	// "lastUsed", a field I did not know the struct had. It is a
	// time.Time, so it is fine — but a deny-list would have said
	// nothing at all, and the next unknown field might not be.
	allowed := map[string]bool{
		"version": true, "slots": true, "slot": true, "accountId": true,
		"workspaceId": true, "email": true, "home": true, "alias": true,
		"addedAt": true, "lastUsed": true, "custody": true, "captured": true,
		"identityVerified": true, "accessTokenUsable": true,
		"loginOrigin": true, "refreshAuthority": true, "verifiedAt": true,
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if !allowed[k] {
					t.Errorf("accounts.json carries an unexpected key %q", k)
				}
				walk(val)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	walk(doc)

	// And the identity is not the email. An email is a display name
	// that a user can change and two workspaces can share.
	var st codexstore.Store
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Slots) != 1 {
		t.Fatalf("expected one slot, got %d", len(st.Slots))
	}
	if st.Slots[0].AccountID == "" || st.Slots[0].AccountID == st.Slots[0].Email {
		t.Errorf("the slot's identity is its email: %+v", st.Slots[0].Ref())
	}
	_ = codex.EnvHome
}

// Two cux roots, one native Codex login: the second capture is refused.
//
// This is #122 end to end, at the level the user meets it. Root A
// captures; root B — a different HOME and a different XDG_DATA_HOME,
// which is what a container, a service account or `sudo -H` produces —
// tries the same login and must be told no.
//
// Both halves of the old failure are exercised: the two stores are
// mutually invisible, and the two provider locks are different files, so
// nothing inside either root can see the other. Only the ownership
// domain, which is anchored outside both, can.
func TestASecondCuxRootCannotCaptureTheSameLogin(t *testing.T) {
	base := t.TempDir()

	// One ownership domain shared by both roots, as one OS user on one
	// machine really would have.
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))

	native := nativeLogin(t, "user-shared", "ws-1", "shared@example.test")

	rootA := filepath.Join(base, "rootA")
	rootB := filepath.Join(base, "rootB")

	inRoot := func(home string) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv(codex.EnvHome, native)
	}

	inRoot(rootA)
	first, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatalf("the first capture failed: %v", err)
	}
	rootAStore, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}

	inRoot(rootB)
	// Sanity: root B really is a different world. If this fails the test
	// is not testing what it claims.
	rootBStore, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if rootAStore == rootBStore {
		t.Fatalf("both roots resolve to one store (%s); this asserts nothing", rootAStore)
	}
	if _, err := codexstore.Load(); err != nil {
		t.Fatalf("root B's store is not independent: %v", err)
	}

	_, err = codexcapture.Capture(t.Context(), codexcapture.Options{})
	if !errors.Is(err, ownership.ErrOwnedElsewhere) {
		t.Fatalf("the second root's capture = %v, want ErrOwnedElsewhere", err)
	}

	// And nothing was written in root B: no slot, no credential.
	entries, err := codexslots.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the refused root recorded %d slots", len(entries))
	}
	accountsB, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if found, _ := filepath.Glob(filepath.Join(accountsB, "*", "auth.json")); len(found) != 0 {
		t.Errorf("the refused root holds credential copies: %v", found)
	}

	// Root A still has its slot, untouched by the refusal.
	inRoot(rootA)
	entries, err = codexslots.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Slot.AccountID != first.Slot.AccountID {
		t.Errorf("root A's slot changed: %+v", entries)
	}

	// Removing it releases ownership, and only then may root B have it.
	if _, err := codexslots.Remove(first.Slot.Slot, ""); err != nil {
		t.Fatal(err)
	}
	inRoot(rootB)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatalf("root B could not capture after root A released it: %v", err)
	}
}

// Ownership is released only after the managed credential is gone.
//
// The other order would leave a window in which the credential is still
// on disk and another root is free to claim it — two copies of one
// rotating lifecycle, which is the failure the registry exists to
// prevent, reached through the removal path instead of the capture one.
func TestRemovalReleasesOwnershipOnlyAfterTheCredentialIsGone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	res, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	home, err := res.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	// Make the deletion fail, so the removal cannot complete.
	if err := os.Chmod(home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
	if _, err := codexslots.Remove(res.Slot.Slot, ""); err == nil {
		t.Fatal("removal succeeded with an undeletable home")
	}
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}

	// The credential is still there, so ownership must still be held.
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Fatalf("the credential was deleted after all: %v", err)
	}
	_, found, err := ownership.Holder(ownership.ClaimFor(res.Slot.Ref(), paths.BackupRoot(), res.Slot.Slot))
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("ownership was released while the managed credential was still on disk")
	}

	// A successful removal releases it.
	if _, err := codexslots.Remove(res.Slot.Slot, ""); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ownership.Holder(ownership.ClaimFor(res.Slot.Ref(), paths.BackupRoot(), res.Slot.Slot)); err != nil || found {
		t.Errorf("ownership survived the removal: found=%v err=%v", found, err)
	}
}

// A capture that fails after reserving must not leave the account
// claimed.
//
// Reserve runs before the credential is copied, which is the right
// order — but it means every failure after it has an ownership record
// to clean up. A stale claim IS recoverable: the staleness rule
// reclaims one whose root no longer records the account. Leaving one
// behind on a failure cux noticed would make the user wait for that
// rule to discover something cux already knew, and until then the
// account looks owned by an installation that does not have it.
func TestAFailedCaptureDoesNotLeaveTheAccountClaimed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	// A first capture builds the tree, then is removed, so the second
	// attempt fails at the store write rather than earlier.
	first, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codexslots.Remove(first.Slot.Slot, ""); err != nil {
		t.Fatal(err)
	}

	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err == nil {
		t.Fatal("a capture succeeded with an unwritable store")
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	claims, err := ownership.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 0 {
		t.Errorf("a failed capture left the account claimed: %+v", claims)
	}
	// And the account is immediately capturable again, from this root
	// or any other.
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Errorf("the account was not capturable after a failed attempt: %v", err)
	}
}

// A removal cannot begin at all when the ownership domain is unreadable.
//
// This test asserted the opposite until the lock ordering changed, and
// the change is why: Release now runs INSIDE the held domain session,
// so a registry cux cannot read fails before codexstore.Repair is ever
// entered. Nothing is deleted.
//
// That is strictly better than what review found — the credential gone,
// the slot forgotten, and the user told twice that nothing had happened
// — and it is worth pinning, because the obvious "tidy-up" of taking
// the domain lock later would silently restore the old behaviour.
//
// The deleted-but-unreleased state is still REACHABLE (the registry
// write itself can fail after the deletion), which is why
// codexslots.ReleaseError and Removed still exist; TestReleaseErrorSays
// TheCredentialIsGone pins that contract directly.
func TestAnUnreadableDomainRefusesTheRemovalBeforeDeletingAnything(t *testing.T) {
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	res, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	home, err := res.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	dir, _, err := ownership.Domain()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ownership.json"), []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := codexslots.Remove(res.Slot.Slot, ""); err == nil {
		t.Fatal("a removal ran against an unreadable ownership domain")
	}
	if _, statErr := os.Stat(filepath.Join(home, "auth.json")); statErr != nil {
		t.Errorf("the credential was deleted before the domain was checked: %v", statErr)
	}
	entries, listErr := codexslots.List()
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(entries) != 1 {
		t.Errorf("the slot record was dropped: %+v", entries)
	}
}

// The escape hatch: a claim whose owner cux refuses to judge can still
// be cleared by a human.
//
// Everything else here is fail-closed on purpose — an owner cux cannot
// read is an owner, not an absence, because otherwise an unmounted
// volume silently frees somebody else's credential. The cost is that a
// user can reach a claim nothing will clear, and review found no way
// out at all.
func TestAnUnjudgeableClaimCanStillBeClearedByHand(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	base := t.TempDir()
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))

	native := nativeLogin(t, "user-stuck", "ws-1", "stuck@example.test")
	rootA := filepath.Join(base, "rootA")
	rootB := filepath.Join(base, "rootB")
	inRoot := func(home string) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv(codex.EnvHome, native)
	}

	inRoot(rootA)
	first, err := codexcapture.Capture(t.Context(), codexcapture.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rootAProviders, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	// Root A exists but is unreadable: the fail-closed case with no
	// automatic recovery.
	if err := os.Chmod(rootAProviders, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(rootAProviders, 0o700) })

	inRoot(rootB)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); !errors.Is(err, ownership.ErrOwnedElsewhere) {
		t.Fatalf("an unreadable owner was not fail-closed: %v", err)
	}

	removed, found, _, err := ownership.ForceRelease(ownership.Claim{
		Provider: provider.Codex, AccountID: first.Slot.AccountID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the escape hatch found no claim to clear")
	}
	if removed.AccountID != first.Slot.AccountID {
		t.Errorf("it cleared %q, want %q", removed.AccountID, first.Slot.AccountID)
	}
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Errorf("the account was still unmanageable after the override: %v", err)
	}
}

// Deleting the owning cux root must not lock the account out for ever.
//
// This is the end-to-end version of review's second BLOCKER, and the
// one that exercises the REAL stillHeld rather than a test double. A
// unit test with a fake "is it held" answer cannot see this: the whole
// defect was in how the real one classified a missing directory.
//
// It is reachable by the action the refusal message itself invites —
// "use that installation, or remove its slot there" — which a reader
// can reasonably do by deleting the other cux tree.
func TestDeletingTheOwningRootDoesNotLockTheAccountOut(t *testing.T) {
	base := t.TempDir()
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))

	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")
	rootA := filepath.Join(base, "rootA")
	rootB := filepath.Join(base, "rootB")
	inRoot := func(home string) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv(codex.EnvHome, native)
	}

	inRoot(rootA)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}

	// The user deletes the other installation entirely.
	if err := os.RemoveAll(rootA); err != nil {
		t.Fatal(err)
	}

	inRoot(rootB)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatalf("the account was locked out by deleting its owner's root: %v", err)
	}

	// And exactly one claim remains, naming the new owner.
	claims, err := ownership.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Fatalf("the registry holds %d claims, want 1", len(claims))
	}
	if !strings.HasPrefix(claims[0].Root, rootB) {
		t.Errorf("the claim still names %s, want a root under %s", claims[0].Root, rootB)
	}
}

// An owning root that EXISTS but cannot be read stays fail-closed.
//
// The counterpart to the test above, and the reason the fix is a
// classification rather than "treat every failure as free": an owner
// cux cannot read is an owner. Otherwise a permissions change, or a
// volume whose mountpoint is still present, silently frees somebody
// else's credential.
func TestAnOwningRootThatExistsButCannotBeReadStaysHeld(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	base := t.TempDir()
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))

	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")
	rootA := filepath.Join(base, "rootA")
	rootB := filepath.Join(base, "rootB")
	inRoot := func(home string) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv(codex.EnvHome, native)
	}

	inRoot(rootA)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}
	providers, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(providers, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(providers, 0o700) })

	inRoot(rootB)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); !errors.Is(err, ownership.ErrOwnedElsewhere) {
		t.Fatalf("an unreadable owner was treated as absent: %v", err)
	}
}

// A root that still EXISTS but no longer records the account is free.
//
// This is the branch of stillHeld that is actually load-bearing. The
// deleted-root case is caught one layer up by ownership's own
// rootExists check, so removing that branch changes nothing; this one
// has nothing in front of it.
//
// It is the ordinary shape of a crashed capture: the reservation
// happened, the store write did not, and the root is still sitting
// there. Refusing here would make every crashed capture permanent.
func TestARootThatNoLongerRecordsTheAccountIsFree(t *testing.T) {
	base := t.TempDir()
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))

	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")
	rootA := filepath.Join(base, "rootA")
	rootB := filepath.Join(base, "rootB")
	inRoot := func(home string) {
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		t.Setenv(codex.EnvHome, native)
	}

	inRoot(rootA)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}
	providers, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	// The root remains; its store does not.
	if err := os.Remove(filepath.Join(providers, "accounts.json")); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(rootA); statErr != nil {
		t.Fatalf("the root must still exist for this to test what it claims: %v", statErr)
	}

	inRoot(rootB)
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatalf("a root that no longer records the account still held it: %v", err)
	}
}

// Many roots racing to capture ONE login: exactly one ends up with a
// credential.
//
// This is review's sharpest finding, and the previous concurrency test
// could not see it. That one raced eight goroutines through Reserve
// alone, passing a stub that hard-coded "the owner always still holds
// it" — which is precisely the assumption production violated.
//
// The real defect was a window, not a lock bug: Reserve took the domain
// lock, wrote, and dropped it, and the capture then ran copy → verify →
// store write holding only its own root's provider lock. Staleness is
// decided by reading the owning root's accounts.json, which does not
// exist until that store write — while the directory around it already
// does. So for the whole duration of one root's capture, every other
// root judged its live claim stale and took it. Review reproduced six
// roots each writing a byte-identical refresh token with one claim in
// the registry: five managed credentials that nothing owned.
//
// So this races real captures, and counts credentials on disk rather
// than claims in the file.
func TestManyRootsRacingToCaptureOneLoginProduceOneCredential(t *testing.T) {
	base := t.TempDir()
	t.Setenv(ownership.EnvDomain, filepath.Join(base, "domain"))
	native := nativeLogin(t, "user-race", "ws-1", "race@example.test")

	const roots = 8
	homes := make([]string, roots)
	for i := range homes {
		homes[i] = filepath.Join(base, fmt.Sprintf("root%02d", i))
	}

	// Each goroutine needs its own environment, and t.Setenv is
	// process-wide — so the capture is driven through a subprocess-free
	// path by pointing paths at an explicit root per attempt instead.
	// os.Setenv under a mutex would serialise the very thing under test,
	// so each attempt runs in its own process via the built binary.
	bin := filepath.Join(base, "cux")
	build := exec.Command("go", "build", "-o", bin, "github.com/yatishgoel/cux/cmd/cux")
	build.Dir = repoDir(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building cux: %v\n%s", err, out)
	}

	var wg sync.WaitGroup
	outcomes := make([]error, roots)
	start := make(chan struct{})
	for i := range homes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			cmd := exec.Command(bin, "codex", "add")
			cmd.Env = append(os.Environ(),
				"HOME="+homes[i],
				"USERPROFILE="+homes[i],
				"XDG_DATA_HOME="+filepath.Join(homes[i], ".local", "share"),
				codex.EnvHome+"="+native,
				ownership.EnvDomain+"="+filepath.Join(base, "domain"),
			)
			outcomes[i] = cmd.Run()
		}(i)
	}
	close(start)
	wg.Wait()

	// Count CREDENTIALS, not claims. A claim without a credential is
	// recoverable; a credential without a claim is the invisible second
	// writer this whole mechanism exists to prevent.
	// Walk, rather than glob a fixed layout. paths.BackupRoot() is
	// $HOME/.cux on macOS and $XDG_DATA_HOME/cux on Linux, and the first
	// version of this test hardcoded the macOS shape — so it found zero
	// credentials on Linux and would have passed no matter what the
	// captures did.
	var copies []string
	for _, h := range homes {
		_ = filepath.WalkDir(h, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "auth.json" {
				copies = append(copies, p)
			}
			return nil //nolint:nilerr
		})
	}
	if len(copies) != 1 {
		t.Errorf("%d roots hold a copy of one rotating refresh token: %v", len(copies), copies)
	}

	won := 0
	for _, err := range outcomes {
		if err == nil {
			won++
		}
	}
	if won != 1 {
		t.Errorf("%d of %d captures reported success, want exactly 1", won, roots)
	}

	claims, err := ownership.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Errorf("the registry holds %d claims for one account", len(claims))
	}
}

// repoDir finds the module root so a test can build the binary.
func repoDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("no go.mod above the working directory")
	return ""
}
