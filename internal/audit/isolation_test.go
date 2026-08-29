package audit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
		"refreshOwned": true, "verifiedAt": true,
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
