package codexcapture

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// sentinel stands in for credential material. Every fixture puts it
// where a real token would be; no test here reads a real credential.
const sentinel = "SENTINEL-CAPTURE-MUST-NOT-ESCAPE-5d1b"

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
	t.Setenv(codex.EnvBin, "")
	t.Setenv("PATH", filepath.Join(home, "nothing"))
	return home
}

// nativeHome lays down a fake native Codex login and points CODEX_HOME
// at it.
func nativeHome(t *testing.T, account, workspace, email string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeLogin(t, dir, account, workspace, email)
	t.Setenv(codex.EnvHome, dir)
	return dir
}

func writeLogin(t *testing.T, dir, account, workspace, email string) {
	t.Helper()
	claims := map[string]any{
		"email": email,
		"exp":   time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_user_id":    account,
			"chatgpt_account_id": workspace,
			"chatgpt_plan_type":  "pro",
		},
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." + sentinel
	doc, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"id_token":      token,
			"access_token":  "access-" + sentinel,
			"refresh_token": "refresh-" + sentinel,
			"account_id":    workspace,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fingerprint captures a directory closely enough that any write shows —
// including the directory's own mtime, which the kernel bumps on every
// create and unlink.
func fingerprint(t *testing.T, dir string) string {
	t.Helper()
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := fmt.Sprintf("dir mode=%v mtime=%d;", di.Mode(), di.ModTime().UnixNano())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		sum := ""
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.Sum256(b)
			sum = hex.EncodeToString(h[:])
		}
		out += fmt.Sprintf("%s mode=%v size=%d mtime=%d sha=%s;",
			e.Name(), fi.Mode(), fi.Size(), fi.ModTime().UnixNano(), sum)
	}
	return out
}

func TestASuccessfulCaptureProducesAVerifiedSlot(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	got, err := Capture(context.Background(), Options{Alias: "work"})
	if err != nil {
		t.Fatalf("capturing: %v", err)
	}
	if got.Slot.Slot != 1 {
		t.Errorf("slot = %d, want 1", got.Slot.Slot)
	}
	if got.Slot.AccountID != "user-abc" || got.Slot.WorkspaceID != "ws-1" {
		t.Errorf("identity = %+v", got.Slot.Ref())
	}
	if got.Slot.Alias != "work" {
		t.Errorf("alias = %q", got.Slot.Alias)
	}

	// The managed home exists and holds exactly the credential.
	home, err := got.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatalf("the managed home is not there: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "auth.json" {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("managed home holds %v, want only auth.json", names)
	}

	// And the record survived.
	store, err := codexstore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(1); err != nil {
		t.Errorf("no record was persisted: %v", err)
	}
}

// The rule everything here serves.
func TestCaptureNeverTouchesTheNativeHome(t *testing.T) {
	isolate(t)
	native := nativeHome(t, "user-abc", "ws-1", "person@example.test")

	before := fingerprint(t, native)
	if _, err := Capture(context.Background(), Options{}); err != nil {
		t.Fatalf("capturing: %v", err)
	}
	if after := fingerprint(t, native); after != before {
		t.Error("capture changed the native Codex home")
	}
}

// And on every failure path, including rollback.
func TestNoFailurePathTouchesTheNativeHome(t *testing.T) {
	failures := map[string]func(t *testing.T, native string){
		"duplicate account": func(t *testing.T, native string) {
			if _, err := Capture(context.Background(), Options{}); err != nil {
				t.Fatal(err)
			}
		},
		"destination already exists": func(t *testing.T, native string) {
			accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(accounts, "01-person-example.test"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"bad alias": func(t *testing.T, native string) {},
	}
	for name, setup := range failures {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			native := nativeHome(t, "user-abc", "ws-1", "person@example.test")
			setup(t, native)

			before := fingerprint(t, native)
			opts := Options{}
			if name == "bad alias" {
				opts.Alias = "Not A Valid Alias"
			}
			if _, err := Capture(context.Background(), opts); err == nil {
				t.Fatal("the capture that should have failed succeeded")
			}
			if after := fingerprint(t, native); after != before {
				t.Error("a failed capture changed the native Codex home")
			}
		})
	}
}

// A failed capture leaves no staging directory and no record.
func TestAFailedCaptureLeavesNothingBehind(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	// First capture succeeds; the second is a duplicate.
	if _, err := Capture(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Capture(context.Background(), Options{}); !errors.Is(err, codexstore.ErrAccountAlreadyManaged) {
		t.Fatalf("err = %v, want ErrAccountAlreadyManaged", err)
	}

	accounts, _ := paths.ProviderAccountsDir(provider.Codex)
	entries, err := os.ReadDir(accounts)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".capture-") {
			t.Errorf("a staging home survived: %s", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Errorf("accounts root holds %d entries, want only the one good slot", len(entries))
	}

	store, _ := codexstore.Load()
	if len(store.Slots) != 1 {
		t.Errorf("the store holds %d slots, want 1", len(store.Slots))
	}
}

// Capture must never claim a fact it did not establish.
func TestCaptureClaimsOnlyWhatItEstablished(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	got, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := got.Slot.Custody
	if !c.Captured {
		t.Error("Captured is false after a successful copy")
	}
	if !c.IdentityVerified {
		t.Error("IdentityVerified is false after the copy was read back and compared")
	}
	if c.AccessTokenUsable {
		t.Error("AccessTokenUsable was claimed; nothing tried the token")
	}
	// The one that matters most: after a capture, the native home and
	// the managed slot hold equivalent credential material. cux is a
	// holder, not an established owner, and saying otherwise is how two
	// writers get created.
	if c.Active() {
		t.Error("a capture produced an ACTIVE slot; only an official login into the slot's own home does that")
	}
	if c.Authority == codexstore.AuthorityCodexInSlot {
		t.Error("a capture claimed Codex owns this home's refresh lifecycle; the native home still owns it")
	}
	if c.VerifiedAt.IsZero() {
		t.Error("VerifiedAt was not stamped")
	}
}

// A copy that names a different account is thrown away, not registered.
func TestACopyThatNamesADifferentAccountIsRefused(t *testing.T) {
	source := codex.Login{Account: provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-abc", WorkspaceID: "ws-1",
	}}
	for name, copied := range map[string]codex.Login{
		"different account": {Account: provider.AccountRef{
			Provider: provider.Codex, AccountID: "someone-else", WorkspaceID: "ws-1"}},
		"different workspace": {Account: provider.AccountRef{
			Provider: provider.Codex, AccountID: "user-abc", WorkspaceID: "ws-elsewhere"}},
		"not codex": {Account: provider.AccountRef{
			Provider: provider.Claude, AccountID: "user-abc", WorkspaceID: "ws-1"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := sameIdentity(source, copied); !errors.Is(err, ErrIdentityChanged) {
				t.Errorf("err = %v, want ErrIdentityChanged", err)
			}
		})
	}
	// Email is not canonical identity and must not be compared.
	otherEmail := codex.Login{Account: provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-abc", WorkspaceID: "ws-1",
		Email: "someone.else@example.test"}}
	if err := sameIdentity(source, otherEmail); err != nil {
		t.Errorf("a differing email was treated as a differing identity: %v", err)
	}
}

// The credential copy is not readable by anyone else.
func TestTheCopiedCredentialIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	isolate(t)
	native := nativeHome(t, "user-abc", "ws-1", "person@example.test")

	// Even when the SOURCE is wide open, the destination must not be.
	if err := os.Chmod(filepath.Join(native, "auth.json"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatalf("capturing: %v", err)
	}
	home, _ := got.Slot.HomePath()
	for _, p := range []string{home, filepath.Join(home, "auth.json")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if mode := fi.Mode().Perm(); mode&0o077 != 0 {
			t.Errorf("%s is mode %o", filepath.Base(p), mode)
		}
	}
	// And the source's mode was not changed to achieve it.
	fi, err := os.Stat(filepath.Join(native, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("capture chmodded the source to %o", fi.Mode().Perm())
	}
}

// Copying a managed slot into a second slot produces two managed holders
// of one rotating credential.
func TestCapturingOutOfAManagedHomeIsRefused(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	got, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	managed, err := got.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	_, err = Capture(context.Background(), Options{SourceHome: managed})
	if err == nil {
		t.Fatal("capturing out of a managed home succeeded")
	}
	if !strings.Contains(err.Error(), "already a cux-managed home") {
		t.Errorf("err = %v, want it to name the reason", err)
	}
}

// Nothing about a capture may put credential material anywhere a person
// or a log would see it.
func TestNoCaptureOutcomeSurfacesCredentialMaterial(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"success": func(t *testing.T) { nativeHome(t, "user-abc", "ws-1", "person@example.test") },
		"no login": func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "empty")
			_ = os.MkdirAll(dir, 0o700)
			t.Setenv(codex.EnvHome, dir)
		},
		"malformed": func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "codex")
			_ = os.MkdirAll(dir, 0o700)
			_ = os.WriteFile(filepath.Join(dir, "auth.json"), []byte("{broken "+sentinel), 0o600)
			t.Setenv(codex.EnvHome, dir)
		},
		"undecodable token": func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "codex")
			_ = os.MkdirAll(dir, 0o700)
			doc := `{"auth_mode":"chatgpt","tokens":{"id_token":"` + sentinel + `","access_token":"` + sentinel + `"}}`
			_ = os.WriteFile(filepath.Join(dir, "auth.json"), []byte(doc), 0o600)
			t.Setenv(codex.EnvHome, dir)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			setup(t)

			res, err := Capture(context.Background(), Options{})

			rendered := []string{fmt.Sprint(res), fmt.Sprintf("%v %+v %#v", res, res, res)}
			if err != nil {
				rendered = append(rendered, err.Error(), fmt.Sprintf("%v %+v", err, err))
			}
			if b, jerr := json.Marshal(res); jerr == nil {
				rendered = append(rendered, string(b))
			}
			// The persisted store too — the artifact that survives.
			if store, lerr := codexstore.Load(); lerr == nil {
				if b, jerr := json.Marshal(store); jerr == nil {
					rendered = append(rendered, string(b))
				}
			}
			for _, s := range rendered {
				if strings.Contains(s, sentinel) {
					t.Fatalf("credential material reached a rendered value (%d bytes)", len(s))
				}
			}
		})
	}
}

// The managed copy holds the credential, so the sweep above is checking
// something real rather than an empty directory.
func TestTheManagedCopyActuallyHoldsTheCredential(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	got, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	home, _ := got.Slot.HomePath()
	b, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), sentinel) {
		t.Fatal("the managed copy holds no credential, so the redaction sweep proves nothing")
	}
	// And it is byte-identical to the source.
	native, _ := codex.Home()
	src, err := os.ReadFile(filepath.Join(native, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(src) {
		t.Error("the copy is not byte-identical to the source")
	}
}

func TestCaptureWithNoNativeLoginSaysSo(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, dir)

	if _, err := Capture(context.Background(), Options{}); !errors.Is(err, ErrNoNativeLogin) {
		t.Fatalf("err = %v, want ErrNoNativeLogin", err)
	}
}

// Two genuinely different accounts get two slots, two homes.
func TestTwoDifferentAccountsGetTwoIsolatedHomes(t *testing.T) {
	isolate(t)

	nativeHome(t, "user-a", "ws-a", "a@example.test")
	first, err := Capture(context.Background(), Options{Alias: "a"})
	if err != nil {
		t.Fatal(err)
	}
	nativeHome(t, "user-b", "ws-b", "b@example.test")
	second, err := Capture(context.Background(), Options{Alias: "b"})
	if err != nil {
		t.Fatalf("the second account was refused: %v", err)
	}

	if first.Slot.Slot == second.Slot.Slot {
		t.Fatalf("both captures took slot %d", first.Slot.Slot)
	}
	ha, _ := first.Slot.HomePath()
	hb, _ := second.Slot.HomePath()
	if ha == hb {
		t.Fatalf("both slots use the home %s", ha)
	}
	ra, _ := filepath.EvalSymlinks(ha)
	rb, _ := filepath.EvalSymlinks(hb)
	if ra == rb {
		t.Fatalf("the two homes resolve to the same directory: %s", ra)
	}
	// And each holds its own credential.
	a, _ := os.ReadFile(filepath.Join(ha, "auth.json"))
	b, _ := os.ReadFile(filepath.Join(hb, "auth.json"))
	if string(a) == string(b) {
		t.Error("the two slots hold identical credential bytes")
	}
}

// A destination that already exists is refused rather than written into
// — including a dangling symlink, which Stat would report as absent.
func TestAPreExistingDestinationIsRefused(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(accounts, "01-person-example.test")

	t.Run("a real directory", func(t *testing.T) {
		if err := os.MkdirAll(final, 0o700); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(final)
		// A marker, so this cannot pass merely because rename happened
		// to fail — what matters is that the existing contents survive.
		marker := filepath.Join(final, "do-not-touch")
		if err := os.WriteFile(marker, []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Capture(context.Background(), Options{}); err == nil {
			t.Error("capture wrote into a directory that was already there")
		}
		if b, err := os.ReadFile(marker); err != nil || string(b) != "mine" {
			t.Errorf("the existing directory's contents were disturbed (err %v)", err)
		}
		if _, err := os.Stat(filepath.Join(final, "auth.json")); err == nil {
			t.Error("a credential was written into a directory cux did not create")
		}
	})

	t.Run("a dangling symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink privilege")
		}
		target := filepath.Join(accounts, "nowhere")
		if err := os.Symlink(target, final); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		defer os.Remove(final)
		if _, err := Capture(context.Background(), Options{}); err == nil {
			t.Error("capture replaced a dangling symlink")
		}
		// The symlink must still be a symlink, and nothing written
		// through it. Stat reports a dangling link as absent, which is
		// how a rename would silently replace it.
		fi, err := os.Lstat(final)
		if err != nil {
			t.Fatalf("the symlink is gone: %v", err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			t.Error("the symlink was replaced by a real directory")
		}
		if _, err := os.Stat(target); err == nil {
			t.Error("something was written through the dangling symlink")
		}
	})
}

// An alias that could be confused with a slot number, or that could
// carry control characters into a listing, is refused.
func TestAnUnusableAliasIsRefused(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	for _, alias := range []string{"1", "01", "Work", "a b", "a/b", "../x", "x\x1b[2J", strings.Repeat("a", 21), "-x"} {
		if _, err := Capture(context.Background(), Options{Alias: alias}); err == nil {
			t.Errorf("alias %q was accepted", alias)
		}
	}
}

// The home directory name comes from a JWT claim and becomes a path
// component.
func TestTheHomeNameIsSanitised(t *testing.T) {
	for _, email := range []string{
		"../../../etc/passwd", "a/b@x.test", "A@X.TEST", "x\x1b[2J@x.test", "", strings.Repeat("z", 200) + "@x.test",
	} {
		got := homeDirName(1, email)
		if strings.ContainsAny(got, `/\`) {
			t.Errorf("email %q produced a name with a separator: %q", email, got)
		}
		if strings.Contains(got, "..") {
			t.Errorf("email %q produced a traversal: %q", email, got)
		}
		if strings.IndexFunc(got, func(r rune) bool { return r < 0x20 }) >= 0 {
			t.Errorf("email %q produced a control character", email)
		}
		if len(got) > 64 {
			t.Errorf("email %q produced a %d-char name", email, len(got))
		}
	}
}

// A copy whose identity disagrees with the source is thrown away.
//
// Unreachable from a fixture: a byte-identical copy always reports the
// same identity. The seam exists so the comparison — which guards
// against a torn copy, or one taken while Codex was mid-refresh — can be
// exercised at all. My own sabotage matrix found deleting the comparison
// left the suite green.
func TestACopyWhoseIdentityDisagreesIsNotRegistered(t *testing.T) {
	isolate(t)
	native := nativeHome(t, "user-abc", "ws-1", "person@example.test")

	restore := readIdentity
	t.Cleanup(func() { readIdentity = restore })
	readIdentity = func(ctx context.Context, home string) (codex.Login, error) {
		got, err := restore(ctx, home)
		if err != nil {
			return got, err
		}
		if home != native {
			// The destination read reports a different account, as a
			// torn copy would.
			got.Account.AccountID = "somebody-else"
		}
		return got, nil
	}

	before := fingerprint(t, native)
	_, err := Capture(context.Background(), Options{})
	if !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("err = %v, want ErrIdentityChanged", err)
	}

	// Nothing registered, nothing left behind, source untouched.
	store, lerr := codexstore.Load()
	if lerr != nil {
		t.Fatal(lerr)
	}
	if len(store.Slots) != 0 {
		t.Errorf("a slot was registered for a copy that failed verification: %d", len(store.Slots))
	}
	accounts, _ := paths.ProviderAccountsDir(provider.Codex)
	if entries, rerr := os.ReadDir(accounts); rerr == nil && len(entries) != 0 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the accounts root holds %v after a failed verification", names)
	}
	if after := fingerprint(t, native); after != before {
		t.Error("a failed verification changed the native home")
	}
}

// A duplicate must be refused BEFORE any credential is written.
//
// Detected by the accounts directory's own mtime: the kernel bumps it on
// every create AND unlink, so a capture that staged a copy and then
// rolled it back is visible even though nothing survives. Refusing
// first leaves the directory untouched.
func TestADuplicateIsRefusedBeforeAnyCredentialIsWritten(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	if _, err := Capture(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	accounts, _ := paths.ProviderAccountsDir(provider.Codex)
	before, err := os.Stat(accounts)
	if err != nil {
		t.Fatal(err)
	}
	// Ensure a later write would be distinguishable.
	time.Sleep(10 * time.Millisecond)

	if _, err := Capture(context.Background(), Options{}); !errors.Is(err, codexstore.ErrAccountAlreadyManaged) {
		t.Fatalf("err = %v, want ErrAccountAlreadyManaged", err)
	}
	after, err := os.Stat(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a duplicate capture created and removed something before refusing; " +
			"the duplicate check must run before any credential is written")
	}
}

// refuseExistingDestination, tested directly.
//
// Removing it from the flow is masked by two other layers — rename
// fails on a non-empty directory, and HomePath's on-disk containment
// check refuses a dangling symlink. It stays because it is the only one
// that refuses before a credential is copied, so it needs its own test.
func TestRefuseExistingDestinationSeesWhatStatWouldMiss(t *testing.T) {
	dir := t.TempDir()

	if err := refuseExistingDestination(filepath.Join(dir, "absent")); err != nil {
		t.Errorf("an absent destination was refused: %v", err)
	}

	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := refuseExistingDestination(real); err == nil {
		t.Error("an existing directory was accepted")
	}

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseExistingDestination(file); err == nil {
		t.Error("an existing file was accepted")
	}

	if runtime.GOOS != "windows" {
		dangling := filepath.Join(dir, "dangling")
		if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err == nil {
			// The case Stat cannot see: it reports a dangling link as
			// absent, and a rename would silently replace it.
			if _, err := os.Stat(dangling); !os.IsNotExist(err) {
				t.Fatal("the fixture is not dangling, so this asserts nothing")
			}
			if err := refuseExistingDestination(dangling); err == nil {
				t.Error("a dangling symlink was accepted; Lstat is the point")
			}
		}
	}
}

// A store write that fails must not leave a live credential on disk.
//
// This is the finding both independent reviews of #114 reported and
// reproduced. The old order was rename-then-save: the rename set
// `committed`, disarming the rollback, and `Mutate`'s save ran after the
// change closure returned, outside it. A failed save therefore left
// accounts/NN-email/auth.json holding a real, rotating refresh token
// that no store record pointed at — invisible to every cux command, and
// permanently blocking re-capture of that account because the
// destination now existed.
//
// The store write is made to fail by removing write permission from the
// directory the store file lives in, after the accounts directory and
// the lock already exist so everything upstream of the save still runs.
func TestAFailedStoreWriteLeavesNoLiveCredentialBehind(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	// A first capture creates the provider root, the accounts dir and
	// the lock, so the second failure lands on the store write itself.
	if _, err := Capture(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	nativeHome(t, "user-def", "ws-1", "other@example.test")

	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })

	if _, err := Capture(context.Background(), Options{}); err == nil {
		t.Fatal("capture succeeded with an unwritable store")
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}

	// Nothing for the second account may exist on disk.
	accounts, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(accounts)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "other") {
			t.Errorf("a home for the failed capture survived: %s", e.Name())
		}
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			t.Errorf("a staging home survived: %s", e.Name())
		}
	}

	// And the decisive assertion: no copy of the second account's
	// credential is anywhere under the managed root.
	var found []string
	_ = filepath.WalkDir(accounts, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil //nolint:nilerr
		}
		b, readErr := os.ReadFile(p)
		if readErr == nil && strings.Contains(string(b), "user-def") {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Errorf("credential material for the failed capture is still on disk: %v", found)
	}

	store, err := codexstore.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Slots) != 1 {
		t.Errorf("the store holds %d slots, want only the first capture's", len(store.Slots))
	}
}

// A staging directory left by a capture that died before its rollback
// ran must not survive the next capture. It holds a live credential
// under a dotfile name nothing else inspects.
func TestAStrandedStagingHomeIsReaped(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := os.MkdirTemp(accounts, stagingPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "auth.json"), []byte("a live token"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Capture(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Errorf("the stranded staging home survived the next capture: %v", err)
	}
}

// refuseManagedSource exists to catch a capture whose SOURCE is a home
// cux already manages, before the copy. Its doc claims the store's own
// checks would not see it, so a walkaround here is a lost defence even
// though the store refuses one layer down.
//
// Both inputs below reached it in review of #114: CODEX_HOME is read
// verbatim from the environment, so a relative value is reachable
// without an attacker, and EvalSymlinks does not fold case.
func TestAManagedSourceIsRefusedHoweverItIsSpelled(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")
	got, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	managed, err := got.Slot.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(cwd) })

	for _, tc := range []struct {
		name string
		home func(t *testing.T) string
	}{
		{"absolute", func(*testing.T) string { return managed }},
		{"relative", func(t *testing.T) string {
			if err := os.Chdir(filepath.Dir(managed)); err != nil {
				t.Fatal(err)
			}
			return filepath.Base(managed)
		}},
		{"case-variant", func(t *testing.T) string {
			up := strings.ToUpper(filepath.Dir(filepath.Dir(managed)))
			alt := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(managed))), filepath.Base(up), "accounts", filepath.Base(managed))
			if _, err := os.Stat(alt); err != nil {
				t.Skip("this filesystem keeps the two spellings apart")
			}
			return alt
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refuseManagedSource(tc.home(t))
			_ = os.Chdir(cwd)
			if err == nil {
				t.Fatal("a cux-managed home was not recognised as managed")
			}
			if !strings.Contains(err.Error(), "already a cux-managed home") {
				t.Fatalf("err = %v, want the managed-home refusal", err)
			}
		})
	}
}

// An EMPTY directory already at the destination.
//
// Written for the Phase 7G audit (#117) on the theory that this was the
// case refuseExistingDestination uniquely catches: a populated
// destination makes os.Rename fail, and a dangling symlink is refused
// by HomePath, but POSIX rename(2) replaces an EMPTY directory
// silently — so this looked like the gap.
//
// It is not, and the audit records the correction rather than the
// theory. Go's os.Rename refuses ANY existing destination, on darwin
// and on Linux alike — verified by probe on both, the Linux half in a
// container, after the first guess about Linux turned out to be wrong.
// So refuseExistingDestination remains defence in depth everywhere, and
// removing its call still leaves the suite green.
//
// The test stays because what it asserts is true and worth pinning
// whichever layer enforces it: a capture must not take over a directory
// cux did not create, and must not leave a credential inside one.
func TestAnEmptyDirectoryAtTheDestinationIsRefused(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	// The name the first capture will choose.
	squat := filepath.Join(accounts, homeDirName(1, "person@example.test"))
	if err := os.MkdirAll(squat, 0o700); err != nil {
		t.Fatal(err)
	}
	// A marker OUTSIDE the directory records whether it was replaced:
	// the directory itself must stay empty for the case to be the one
	// under test.
	before, err := os.Stat(squat)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Capture(context.Background(), Options{}); err == nil {
		t.Fatal("a capture took over a directory cux did not create")
	}

	after, err := os.Stat(squat)
	if err != nil {
		t.Fatalf("the pre-existing directory was removed: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Error("the pre-existing directory was replaced by the capture's own")
	}
	entries, err := os.ReadDir(squat)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("a credential was written into a directory cux did not create: %v", entries)
	}
}

// A capture in progress is not a crashed one.
//
// Review's sharpest finding, made deterministic. The reservation used to
// be written and unlocked, and the capture then ran copy → verify →
// store write holding only its own root's provider lock. Staleness is
// decided by reading the owning root's accounts.json — which does not
// exist until that store write, while the directory around it already
// does. So for the whole duration of one root's capture, every other
// root judged its live claim stale and took it.
//
// The window is microseconds, so racing real processes only reproduces
// it sometimes. Holding the capture open at the seam makes the question
// exact: while a capture is between reserving and storing, can anyone
// else reserve the same account?
func TestACaptureInProgressCannotBeStolen(t *testing.T) {
	isolate(t)
	nativeHome(t, "user-abc", "ws-1", "person@example.test")

	inWindow := make(chan struct{})
	proceed := make(chan struct{})
	verdict := make(chan error, 1)

	old := afterReserve
	afterReserve = func() {
		close(inWindow)
		<-proceed
	}
	t.Cleanup(func() { afterReserve = old })

	go func() {
		<-inWindow
		// Another cux root, mid-capture, trying to take the same
		// account. It must not succeed — and it must not hang for ever
		// either, so the domain lock's timeout is what bounds it.
		other := ownership.ClaimFor(provider.AccountRef{
			Provider: provider.Codex, AccountID: "user-abc", WorkspaceID: "ws-1",
		}, filepath.Join(t.TempDir(), "otherroot"), 1)
		if err := os.MkdirAll(other.Root, 0o700); err != nil {
			verdict <- err
			close(proceed)
			return
		}
		// gone would say the owner is stale, which is exactly the wrong
		// answer while its capture is still running.
		err := ownership.Reserve(other, func(ownership.Claim) (bool, error) { return false, nil })
		verdict <- err
		close(proceed)
	}()

	res, err := Capture(context.Background(), Options{})
	if err != nil {
		t.Fatalf("the capture failed: %v", err)
	}
	if got := <-verdict; got == nil {
		t.Fatal("another root reserved the account while a capture was in flight")
	}

	// And exactly one claim survives, naming this root.
	claims, err := ownership.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 {
		t.Fatalf("the registry holds %d claims for one account: %+v", len(claims), claims)
	}
	if claims[0].Slot != res.Slot.Slot {
		t.Errorf("the surviving claim names slot %d, want %d", claims[0].Slot, res.Slot.Slot)
	}
}
