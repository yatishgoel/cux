package codexactivate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// isolate gives a test its own cux root AND its own ownership domain.
//
// The domain matters: ownership.Domain resolves the REAL home dir
// rather than $HOME, so a test that only set HOME would take a claim in
// the developer's own registry. That is the SAFETY-007 shape.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv(ownership.EnvDomain, filepath.Join(home, "ownership"))
	return home
}

// heldSlot stores one captured-from-native slot and returns it.
func heldSlot(t *testing.T, accountID, workspaceID string) codexstore.Slot {
	t.Helper()
	sl := codexstore.Slot{
		Slot: 1, AccountID: accountID, WorkspaceID: workspaceID,
		Email: "person@example.test", Home: "01-person", AddedAt: time.Now().UTC(),
		Custody: codexstore.Custody{
			Captured: true, IdentityVerified: true,
			Origin: codexstore.OriginCopiedNative, Authority: codexstore.AuthorityNativeHome,
			VerifiedAt: time.Now().UTC(),
		},
	}
	if err := codexstore.Mutate(func(s *codexstore.Store) error { return s.Add(sl) }); err != nil {
		t.Fatal(err)
	}
	return sl
}

// loginProducing replaces the login seam with one that "logs in" as the
// given account, recording the CODEX_HOME it was given.
func loginProducing(t *testing.T, account provider.AccountRef, sawHome *string) {
	t.Helper()
	origLogin, origRead := runLogin, readIdentity
	t.Cleanup(func() { runLogin, readIdentity = origLogin, origRead })

	runLogin = func(_ context.Context, _, home string, _ Options) error {
		*sawHome = home
		// A real login writes a credential into the home. Written here
		// too, so a test that asserts on the filesystem sees what the
		// real flow would leave.
		return os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"fixture":true}`), 0o600)
	}
	readIdentity = func(_ context.Context, home string) (codex.Login, error) {
		if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
			return codex.Login{}, err
		}
		return codex.Login{Account: account}, nil
	}
}

func ref(accountID, workspaceID string) provider.AccountRef {
	return provider.AccountRef{Provider: provider.Codex, AccountID: accountID, WorkspaceID: workspaceID}
}

// A successful activation makes the slot active, and says why.
//
// The custody it writes is the whole point: origin logged-in-slot,
// authority codex-in-slot. Nothing else in cux produces that pair.
func TestActivationMakesASlotActive(t *testing.T) {
	isolate(t)
	held := heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	got, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if !got.Slot.Custody.Active() {
		t.Fatalf("the slot is not active afterwards: %+v", got.Slot.Custody)
	}
	if got.Slot.Custody.Origin != codexstore.OriginLoggedInSlot {
		t.Errorf("origin = %q, want logged-in-slot", got.Slot.Custody.Origin)
	}
	if got.Slot.Custody.Authority != codexstore.AuthorityCodexInSlot {
		t.Errorf("authority = %q, want codex-in-slot", got.Slot.Custody.Authority)
	}
	// And it persisted, rather than only being returned.
	s, err := codexstore.Load()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Custody.Active() {
		t.Error("the store still holds a held slot after a successful activation")
	}
	_ = held
}

// The login runs with CODEX_HOME set to THIS slot's home.
//
// The single fact the whole architecture rests on: Codex resolves one
// CODEX_HOME and every auth backend keys on it, so pointing it at the
// slot is what makes the credential the slot's own.
func TestTheLoginRunsInTheSlotsOwnHome(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	want, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if sawHome != want {
		t.Fatalf("the login ran with CODEX_HOME=%q, want the slot's home %q", sawHome, want)
	}
}

// CODEX_HOME appears exactly once in the child's environment.
//
// Appended to an environment that already had one, it would appear
// twice, and which one a process honours is platform-dependent. On the
// wrong answer the login lands in the user's native home.
func TestTheChildEnvironmentHasExactlyOneCodexHome(t *testing.T) {
	env := []string{"PATH=/bin", "CODEX_HOME=/somebody/elses/home", "TERM=xterm"}
	got := withCodexHome(env, "/slot/home")

	var seen []string
	for _, kv := range got {
		if strings.HasPrefix(kv, "CODEX_HOME=") {
			seen = append(seen, kv)
		}
	}
	if len(seen) != 1 {
		t.Fatalf("CODEX_HOME appears %d times: %v", len(seen), seen)
	}
	if seen[0] != "CODEX_HOME=/slot/home" {
		t.Errorf("CODEX_HOME = %q", seen[0])
	}
	// And nothing else was dropped.
	if len(got) != len(env) {
		t.Errorf("the child environment has %d entries, the parent had %d", len(got), len(env))
	}
}

// A login that produces a DIFFERENT account is refused, and commits
// nothing.
//
// A slot is a named account. Rewriting which account a slot means
// because a login happened to produce a different one is how a later
// swap sends a turn to the wrong place.
func TestALoginForADifferentAccountIsRefused(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	loginProducing(t, ref("acct-2", "ws-2"), &sawHome)

	_, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("Activate = %v, want ErrIdentityChanged", err)
	}
	assertStillHeld(t)
}

// A changed WORKSPACE on a matching account is refused too.
//
// Codex's own model treats the workspace as part of the identity, and
// a slot silently moving between workspaces is a slot whose quota,
// billing and rate limits all changed under a name that did not.
func TestALoginIntoADifferentWorkspaceIsRefused(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-2"), &sawHome)

	_, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if !errors.Is(err, ErrIdentityChanged) {
		t.Fatalf("Activate = %v, want ErrIdentityChanged", err)
	}
	assertStillHeld(t)
}

// A slot with no recorded workspace may LEARN one.
//
// That is a slot captured before workspaces were recorded gaining a
// fact, not changing one. The reverse is refused by the test above; the
// pair is what makes the rule a rule rather than a coincidence.
func TestASlotWithNoWorkspaceMayLearnOne(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "")
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-9"), &sawHome)

	got, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if !got.Slot.Custody.Active() {
		t.Error("a slot that learned its workspace did not activate")
	}
}

// The same canonical account under a different email still activates.
//
// Email is a label that changes under a stable account. Canonical
// identity wins, and this is the half of that rule a reader gets
// backwards without a test naming it.
func TestADifferentEmailOnTheSameAccountStillActivates(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	// The fixture reader returns no email at all, which is the strongest
	// form of "the email is not what decides this".
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}
}

// A cancelled login leaves a held slot held.
//
// Ctrl-C, a closed browser and a device-code timeout all exit non-zero,
// so they all land here. Nothing is committed, and the slot is honestly
// classified rather than half-active.
func TestACancelledLoginLeavesTheSlotHeld(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	origLogin, origRead := runLogin, readIdentity
	t.Cleanup(func() { runLogin, readIdentity = origLogin, origRead })
	runLogin = func(context.Context, string, string, Options) error {
		return errors.New("signal: interrupt")
	}
	// The reader is stubbed to SUCCEED. Otherwise a cancelled login is
	// stopped by the identity read failing on an empty home rather than
	// by the failure check -- the test passes and the guard it names is
	// unprotected. Sabotage found exactly that.
	readIdentity = func(context.Context, string) (codex.Login, error) {
		return codex.Login{Account: ref("acct-1", "ws-1")}, nil
	}

	_, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if !errors.Is(err, ErrLoginFailed) {
		t.Fatalf("Activate = %v, want ErrLoginFailed", err)
	}
	assertStillHeld(t)
}

// A login that exits zero but writes no readable credential is a
// failure, not an activation.
func TestALoginThatWroteNothingIsAFailure(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	origLogin, origRead := runLogin, readIdentity
	t.Cleanup(func() { runLogin, readIdentity = origLogin, origRead })
	runLogin = func(context.Context, string, string, Options) error { return nil }
	readIdentity = func(context.Context, string) (codex.Login, error) {
		return codex.Login{}, codex.ErrNotLoggedIn
	}

	_, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if !errors.Is(err, ErrLoginFailed) {
		t.Fatalf("Activate = %v, want ErrLoginFailed", err)
	}
	assertStillHeld(t)
}

// An already-active slot is not logged into again.
//
// A second login would issue a second grant and orphan the first, and
// the orphaned one is the credential a running Codex may still be
// holding.
func TestAnActiveSlotIsNotLoggedIntoAgain(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)
	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"}); err != nil {
		t.Fatal(err)
	}

	sawHome = ""
	_, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if !errors.Is(err, ErrAlreadyActive) {
		t.Fatalf("Activate on an active slot = %v, want ErrAlreadyActive", err)
	}
	if sawHome != "" {
		t.Error("a second login ran against an already-active slot")
	}
}

// There is no slot zero, and no default.
//
// A forgotten flag must not land on somebody's real account.
func TestActivationHasNoDefaultSlot(t *testing.T) {
	isolate(t)
	heldSlot(t, "acct-1", "ws-1")
	for _, n := range []int{0, -1} {
		if _, err := Activate(context.Background(), Options{Slot: n, Exe: "fake"}); !errors.Is(err, ErrNoSuchSlot) {
			t.Errorf("Activate(slot %d) = %v, want ErrNoSuchSlot", n, err)
		}
	}
}

// A slot home that is a symlink is refused before anything runs.
//
// Codex canonicalizes CODEX_HOME. A slot home symlinked at the native
// one would have Codex log in to ~/.codex while cux believed it was
// isolated -- the single failure the whole design exists to prevent.
func TestASymlinkedSlotHomeIsRefused(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, home); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	_, err = Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if err == nil {
		t.Fatal("a symlinked slot home was activated")
	}
	// codexstore's own containment check gets there first, and its
	// message is the better one -- "resolves outside the managed root"
	// says more than "is a symlink". Asserted as a refusal rather than
	// as a particular message, because which layer catches it is not
	// the property; that no login ran is.
	if sawHome != "" {
		t.Error("a login ran against a symlinked home")
	}
}

// A symlink that stays INSIDE the managed root is refused too.
//
// This is the case codexstore's containment check passes: the link
// resolves within the accounts directory, so nothing about it escapes.
// It is still refused, because Codex canonicalizes CODEX_HOME and would
// log in to the link's target while cux recorded the link -- two slots
// could then name one home, which is two logins racing one rotation.
func TestASymlinkInsideTheManagedRootIsRefusedToo(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	accounts := filepath.Dir(home)
	target := filepath.Join(accounts, "99-elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, home); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	_, err = Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if err == nil {
		t.Fatal("a slot home that is a symlink was activated")
	}
	// Here the message IS the property: this is the layer that names
	// the hazard, and a refusal saying "not a directory" about a
	// symlink to a directory invites somebody to "fix" it by pointing
	// the link at a real directory -- which is the situation refused.
	if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	if sawHome != "" {
		t.Error("a login ran against a symlinked home")
	}
}

// The login writes into the slot's home and nowhere else.
//
// Uses a real child process rather than the seam, because the seam is
// exactly the part that decides where the child writes -- a test that
// replaces it cannot show that the environment plumbing works. The
// child is a shell script standing in for `codex login`: it writes
// wherever CODEX_HOME points, which is what the real one does.
//
// A fake native home is fingerprinted around the whole thing. This is
// the Level 0 version of the manual acceptance in
// docs/phase9-activation-acceptance.md.
func TestTheLoginProcessWritesOnlyIntoTheSlotHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")

	// A stand-in for the machine's native ~/.codex, with something in
	// it worth not destroying.
	native := filepath.Join(root, ".codex")
	if err := os.MkdirAll(native, 0o700); err != nil {
		t.Fatal(err)
	}
	nativeAuth := filepath.Join(native, "auth.json")
	if err := os.WriteFile(nativeAuth, []byte(`{"native":"do-not-touch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fingerprint(t, native)

	script := filepath.Join(t.TempDir(), "codex")
	body := "#!/bin/sh\n" +
		"printf '{\\\"wrote_into\\\":\\\"%s\\\"}' \"$CODEX_HOME\" > \"$CODEX_HOME/auth.json\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	orig := readIdentity
	t.Cleanup(func() { readIdentity = orig })
	readIdentity = func(_ context.Context, home string) (codex.Login, error) {
		if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
			return codex.Login{}, err
		}
		return codex.Login{Account: ref("acct-1", "ws-1")}, nil
	}

	// CODEX_HOME already set to the native home, which is the realistic
	// case: the user has one, and the child must not inherit it.
	t.Setenv("CODEX_HOME", native)

	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: script}); err != nil {
		t.Fatalf("Activate: %v", err)
	}

	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatalf("the slot home holds no credential: %v", err)
	}
	if !strings.Contains(string(got), home) {
		t.Errorf("the child wrote %s; it did not run with the slot's CODEX_HOME", got)
	}
	if after := fingerprint(t, native); after != before {
		t.Errorf("the native home changed:\nbefore %s\nafter  %s", before, after)
	}
}

// fingerprint hashes a tree: every file's relative path, mode and
// contents, and every directory's own mtime.
//
// Directory mtimes matter as much as contents: the kernel bumps one
// when an entry is created OR unlinked, so a create-then-delete that
// leaves no trace in any file still shows.
func fingerprint(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if fi.IsDir() {
			fmt.Fprintf(h, "d:%s:%s\n", rel, fi.ModTime())
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "f:%s:%s:%x\n", rel, fi.Mode(), sha256.Sum256(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func assertStillHeld(t *testing.T) {
	t.Helper()
	s, err := codexstore.Load()
	if err != nil {
		t.Fatal(err)
	}
	sl, err := s.Get(1)
	if err != nil {
		t.Fatal(err)
	}
	if sl.Custody.Active() {
		t.Fatal("a failed activation left the slot active")
	}
	if sl.Custody.Origin != codexstore.OriginCopiedNative {
		t.Errorf("a failed activation rewrote the origin to %q", sl.Custody.Origin)
	}
	if sl.Custody.Authority == codexstore.AuthorityCodexInSlot {
		t.Error("a failed activation claimed Codex owns this home's refresh lifecycle")
	}
}

// A slot whose copied credential is already dead can still be
// activated.
//
// This is #124's route, and it is why Phase 9 needs no `cux codex
// refresh` verb. A held slot holds a COPY of a rotating token; the
// moment the native home refreshes, that copy is dead, and #124 asked
// how the user gets back. The answer is not to re-copy a credential
// that will die again -- it is to give the slot its own grant.
//
// Activation reads the slot's identity from the STORE, not from the
// credential, so it works on a slot whose auth.json is stale, corrupt
// or missing entirely.
func TestASlotWithADeadCredentialCanStillBeActivated(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	// The shape a rotated-away copy leaves behind: present, parseable,
	// and holding a token nothing will accept again.
	if err := os.WriteFile(filepath.Join(home, "auth.json"),
		[]byte(`{"OPENAI_API_KEY":null,"tokens":{"refresh_token":"dead"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var sawHome string
	loginProducing(t, ref("acct-1", "ws-1"), &sawHome)

	got, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"})
	if err != nil {
		t.Fatalf("a slot with a dead copied credential could not be activated: %v", err)
	}
	if !got.Slot.Custody.Active() {
		t.Error("the slot did not become active")
	}
}

// The login never runs against a home that holds a credential.
//
// `codex login` calls clear_existing_auth_before_login, which is
// logout_with_revoke: it POSTs whatever refresh token it finds to
// /oauth/revoke BEFORE starting. A slot created by `cux codex add`
// holds a byte-identical COPY of the native refresh token, so running
// the login there revokes the token the user's own ~/.codex holds.
//
// This is not theoretical. The first real activation attempt did
// exactly that, timed out without ever logging in, and left the
// machine's native Codex answering "token_invalidated". No file
// changed, because revocation is server-side and a fingerprint cannot
// see it.
func TestTheLoginNeverRunsAgainstAHeldCredential(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range credentialFiles {
		if err := os.WriteFile(filepath.Join(home, name), []byte(`{"copied":"native"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	origLogin, origRead := runLogin, readIdentity
	t.Cleanup(func() { runLogin, readIdentity = origLogin, origRead })
	var sawAtLoginTime []string
	runLogin = func(_ context.Context, _, h string, _ Options) error {
		for _, name := range credentialFiles {
			if _, err := os.Stat(filepath.Join(h, name)); err == nil {
				sawAtLoginTime = append(sawAtLoginTime, name)
			}
		}
		return os.WriteFile(filepath.Join(h, "auth.json"), []byte(`{"fresh":true}`), 0o600)
	}
	readIdentity = func(context.Context, string) (codex.Login, error) {
		return codex.Login{Account: ref("acct-1", "ws-1")}, nil
	}

	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if len(sawAtLoginTime) > 0 {
		t.Fatalf("the login ran with %v still in the home; Codex would have revoked them", sawAtLoginTime)
	}
	// The fresh credential is there and the quarantined copy is gone.
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Errorf("the slot has no credential after a successful login: %v", err)
	}
	assertNoQuarantineLeft(t, home)
}

// A failed login puts the held credential back.
//
// "Do not lose a valid held credential on failed login." Moved, not
// deleted, and never logged out -- revoking a copy revokes the original.
func TestAFailedLoginRestoresTheHeldCredential(t *testing.T) {
	isolate(t)
	sl := heldSlot(t, "acct-1", "ws-1")
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	want := []byte(`{"copied":"native","tokens":{"refresh_token":"the-only-copy"}}`)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), want, 0o600); err != nil {
		t.Fatal(err)
	}

	orig := runLogin
	t.Cleanup(func() { runLogin = orig })
	runLogin = func(context.Context, string, string, Options) error {
		return errors.New("device auth timed out after 15 minutes")
	}

	if _, err := Activate(context.Background(), Options{Slot: 1, Exe: "fake"}); !errors.Is(err, ErrLoginFailed) {
		t.Fatalf("Activate = %v, want ErrLoginFailed", err)
	}
	got, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		t.Fatalf("the held credential was lost by a failed login: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("the restored credential differs:\n got %s\nwant %s", got, want)
	}
	assertNoQuarantineLeft(t, home)
	assertStillHeld(t)
}

func assertNoQuarantineLeft(t *testing.T, home string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".quarantine-") {
			t.Errorf("a quarantine directory was left behind: %s", e.Name())
		}
	}
}
