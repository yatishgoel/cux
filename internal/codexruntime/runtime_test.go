package codexruntime

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
)

// cux never stops a server it did not start.
//
// Terminating somebody else's app-server takes their threads with it,
// and "cux can reach it" is not evidence about who started it. The zero
// value is Unknown and Unknown may not stop, so the failure of
// forgetting to set ownership is the safe one.
func TestOnlyACuxOwnedRuntimeMayBeStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    Ownership
		may  bool
	}{
		{"the zero value", Unknown, false},
		{"external", External, false},
		{"cux-owned", CuxOwned, true},
	} {
		if got := tc.o.MayStop(); got != tc.may {
			t.Errorf("%s: MayStop() = %v, want %v", tc.name, got, tc.may)
		}
	}

	// And Stop refuses, rather than quietly doing nothing.
	r := &Runtime{ownership: External, done: make(chan struct{})}
	if err := r.Stop(); err == nil {
		t.Fatal("Stop succeeded on an external runtime")
	}
	r2 := &Runtime{ownership: Unknown, done: make(chan struct{})}
	if err := r2.Stop(); err == nil {
		t.Fatal("Stop succeeded on a runtime with no declared ownership")
	}
}

// An adopted server stays external. There is no route to CuxOwned,
// because being able to connect says nothing about who started it.
func TestAnAdoptedRuntimeIsNeverCuxOwned(t *testing.T) {
	r, err := Adopt(nil, "/tmp/h", NativeHome)
	if err != nil {
		t.Fatal(err)
	}
	if r.Ownership() != External {
		t.Fatalf("ownership = %v, want external", r.Ownership())
	}
	if r.Ownership().MayStop() {
		t.Error("an adopted runtime may be stopped")
	}
	if err := r.Stop(); err == nil {
		t.Error("Stop succeeded on an adopted runtime")
	}
}

// The FULL socket path fits, with margin, for the homes cux actually
// manages.
//
// Phase 8A measured the failure: Codex's own default placement inside a
// cux managed home is 120 characters against macOS's 104-byte
// sockaddr_un, and the first attempt died with "path must be shorter
// than SUN_LEN". So this asserts the whole path, not the parent
// directory — a parent that fits and a path that does not is exactly
// the bug.
func TestTheFullSocketPathFitsWithMargin(t *testing.T) {
	if SocketBudget() >= 104 {
		t.Fatalf("the budget is %d, which leaves no margin under macOS's 104-byte limit", SocketBudget())
	}

	// A deliberately unkind but realistic runtime root: a long username
	// under the layout cux uses.
	root := "/Users/a-rather-long-username-indeed/.cux/runtime/cx"
	p, err := SocketPath(root, "a1b2c3d4")
	if err != nil {
		t.Fatalf("a realistic runtime root did not fit: %v", err)
	}
	if !FitsSocketBudget(p) {
		t.Errorf("%s is %d bytes, over the %d budget", p, len(p), SocketBudget())
	}
	if len(p) > SocketBudget() {
		t.Errorf("len=%d", len(p))
	}

	// And the Codex default placement inside a managed home is refused,
	// which is the case that made this necessary.
	managed := "/Users/yatishgoel/.cux/providers/codex/accounts/01-mahimaarora246ma-gmail.com"
	codexDefault := filepath.Join(managed, "app-server-control", "app-server-control.sock")
	if FitsSocketBudget(codexDefault) {
		t.Errorf("the Codex default inside a managed home (%d bytes) is being called acceptable", len(codexDefault))
	}
}

// An over-budget path is refused rather than truncated or tried.
func TestAnOverlongSocketPathIsRefused(t *testing.T) {
	long := "/" + strings.Repeat("x", SocketBudget()+40)
	if _, err := SocketPath(long, "id"); err == nil {
		t.Fatal("an over-budget socket path was accepted")
	}
}

// The socket directory is created 0700 and a symlink is refused.
//
// A socket directory an attacker can redirect is one where they choose
// who cux talks to.
func TestTheSocketDirectoryIsPrivateAndNotASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX mode bits")
	}
	base := t.TempDir()

	dir := filepath.Join(base, "rt")
	if err := secureDir(base, dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("mode = %o, which others can enter", fi.Mode().Perm())
	}

	// A pre-existing loose directory is tightened.
	loose := filepath.Join(base, "loose")
	if err := os.MkdirAll(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := secureDir(base, loose); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Stat(loose)
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("a pre-existing loose directory stayed at %o", fi.Mode().Perm())
	}

	// A symlink is refused rather than followed.
	// OUTSIDE the root, so redirecting to it escapes containment.
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	err = secureDir(base, link)
	if err == nil {
		t.Fatal("a symlinked socket directory was accepted")
	}
	// The MESSAGE, not just the refusal. The not-a-directory check below
	// it already refuses every symlink — a symlink's Lstat mode is not a
	// directory — so sabotage shows the symlink branch is deletable with
	// the suite green. It stays because "it is a symlink" tells a user
	// what to look for and "not a directory" does not.
	if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("error = %q, want it to name the symlink", err)
	}

	// A symlinked PARENT is refused too. Checking only the final
	// component let a redirected parent through silently.
	parent := filepath.Join(base, "parentlink")
	if err := os.Symlink(target, parent); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := secureDir(base, filepath.Join(parent, "child")); err == nil {
		t.Error("a socket directory under a symlinked parent was accepted")
	}
}

// A home kind is never inferred, and nothing authenticates in Phase 8.
func TestOnlyAFixtureHomeMayAuthenticate(t *testing.T) {
	// THE ZERO VALUE IS THE RESTRICTIVE ONE. The first version made
	// FixtureHome zero — the one kind that may authenticate — so a
	// Config with the field omitted produced a client permitted to send
	// turn/start against a real rotating refresh token. Struct-literal
	// omission is silent in Go and invisible in review, and this was
	// exactly backwards from Ownership in the same package.
	var unstated HomeKind
	if unstated != UnknownHome {
		t.Fatal("the zero HomeKind is not the unstated one")
	}
	if unstated.MayAuthenticate() {
		t.Fatal("a Config that forgot to say what home this is may authenticate")
	}

	// A managed home holds a COPY of a rotating token whose ownership
	// Phase 7.5 explicitly did not establish; the native home is a
	// discovery oracle, not cux's runtime. Neither may act on the
	// account's behalf.
	for _, k := range []HomeKind{UnknownHome, ManagedHome, NativeHome} {
		if k.MayAuthenticate() {
			t.Errorf("%v permits requests that act on the account's behalf", k)
		}
	}
	// A fixture holds no real credential, so nothing can be spent — and
	// 8E's mechanics have to be exercisable against a fake server.
	if !FixtureHome.MayAuthenticate() {
		t.Error("a fixture home cannot authenticate, so no mechanics can be tested at all")
	}
}

// Diagnostics name the KIND of home, never the path.
//
// A managed home's path contains the account's email address, and an
// error string is the surface most likely to be pasted into an issue.
func TestDiagnosticsDoNotNameAManagedHomesPath(t *testing.T) {
	managed := "/Users/x/.cux/providers/codex/accounts/01-person-example.test"
	got := describeHome(ManagedHome, managed)
	if strings.Contains(got, "person") || strings.Contains(got, managed) {
		t.Errorf("describeHome leaked the path: %q", got)
	}
	if !strings.Contains(got, "managed") {
		t.Errorf("describeHome = %q, want it to name the kind", got)
	}
	if n := describeHome(NativeHome, "/Users/x/.codex"); strings.Contains(n, "/Users") {
		t.Errorf("describeHome leaked a native path: %q", n)
	}
}

// Stderr is bounded, so a chatty or hostile process cannot grow cux's
// memory, and a write is never refused, so it cannot block either.
func TestStderrIsBoundedAndNeverBlocksTheProcess(t *testing.T) {
	b := &boundedBuffer{max: 64}
	chunk := make([]byte, 1024)
	for i := range chunk {
		chunk[i] = 'z'
	}
	for i := 0; i < 100; i++ {
		n, err := b.Write(chunk)
		if err != nil {
			t.Fatalf("a stderr write was refused: %v", err)
		}
		if n != len(chunk) {
			t.Fatalf("a short write would block the process: %d of %d", n, len(chunk))
		}
	}
	if len(b.String()) > 64 {
		t.Errorf("the buffer grew to %d bytes past its bound", len(b.String()))
	}
}

// cux never removes a socket it did not create — and does not try to
// work out whether one is stale.
//
// The first version dialled: a connect that failed was read as "nobody
// answers". Review showed that also covers "answers, but not right
// now" — a saturated accept backlog gives ECONNREFUSED on macOS, mode
// 0000 gives EACCES — and in both cases a LIVE server's socket was
// unlinked, leaving its process running and permanently unreachable,
// because a unix listener does not recreate its file.
//
// A connect cannot tell those apart, so cux stopped asking. The runtime
// id is cux's to choose; an occupied path means the id collided, and
// picking another is free.
func TestAnOccupiedSocketPathIsRefusedAndNothingIsRemoved(t *testing.T) {
	dir := shortDir(t)

	for _, tc := range []struct {
		name string
		make func(p string) (func(), error)
	}{
		{"a live socket that answers", func(p string) (func(), error) {
			ln, err := net.Listen("unix", p)
			if err != nil {
				return nil, err
			}
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					_ = c.Close()
				}
			}()
			return func() { _ = ln.Close() }, nil
		}},
		{"a live socket that is NOT accepting", func(p string) (func(), error) {
			// The case that broke the old heuristic: alive, but a dial
			// can fail.
			ln, err := net.Listen("unix", p)
			if err != nil {
				return nil, err
			}
			return func() { _ = ln.Close() }, nil
		}},
		{"a regular file", func(p string) (func(), error) {
			return func() {}, os.WriteFile(p, []byte("precious"), 0o600)
		}},
		{"a directory", func(p string) (func(), error) {
			return func() {}, os.MkdirAll(p, 0o700)
		}},
		{"a symlink", func(p string) (func(), error) {
			return func() {}, os.Symlink(filepath.Join(dir, "target"), p)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-")+".s")
			cleanup, err := tc.make(p)
			if err != nil {
				t.Skipf("cannot create: %v", err)
			}
			defer cleanup()

			if err := requireFreeSocketPath(p); err == nil {
				t.Fatalf("%s at the socket path was accepted", tc.name)
			}
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("%s was removed: %v", tc.name, err)
			}
		})
	}
}

// Teardown removes the socket cux created, identified by device and
// inode — and leaves anything else alone.
//
// Identity rather than "is it still a socket". The first version
// checked only the latter, which is strictly weaker than the check at
// start time and runs at exactly the moment the path may no longer hold
// cux's socket: a foreign server that took the name would have been
// unlinked.
func TestTeardownRemovesOnlyTheSocketCuxCreated(t *testing.T) {
	dir := shortDir(t)
	p := filepath.Join(dir, "own.s")

	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatalf("cannot listen: %v", err)
	}
	defer ln.Close()

	mine := identify(p)
	if !mine.ok {
		t.Fatal("the socket could not be identified")
	}

	// A DIFFERENT identity, constructed rather than obtained by
	// recreating the socket.
	//
	// The first version unlinked and re-listened, expecting a new
	// inode — and CI on Linux REUSED the inode, so the "foreign" socket
	// matched and the test failed. That is a real property worth
	// knowing: dev+ino identity is only meaningful while the socket
	// exists continuously, which in production it does, because cux's
	// server holds it for the runtime's lifetime.
	foreign := socketIdentity{ok: true, dev: mine.dev, ino: mine.ino + 1}
	if err := removeOwnSocket(p, foreign); err != nil {
		t.Fatalf("removeOwnSocket: %v", err)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Fatalf("a socket cux did not create was removed: %v", err)
	}

	// And its own it does remove.
	if err := removeOwnSocket(p, mine); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Errorf("cux's own socket survived teardown: %v", err)
	}
}

// With no recorded identity there is nothing cux can prove is its own,
// so it removes nothing.
func TestTeardownWithNoRecordedSocketRemovesNothing(t *testing.T) {
	dir := shortDir(t)
	p := filepath.Join(dir, "x.s")
	if err := os.WriteFile(p, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeOwnSocket(p, socketIdentity{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p); err != nil {
		t.Errorf("a file was removed with no recorded identity: %v", err)
	}
}

// A missing socket is not an error: teardown must be repeatable.
func TestAMissingSocketIsNotAnError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nothing.sock")
	if err := requireFreeSocketPath(p); err != nil {
		t.Errorf("requireFreeSocketPath on a missing path: %v", err)
	}
	if err := removeOwnSocket(p, socketIdentity{ok: true, dev: 1, ino: 1}); err != nil {
		t.Errorf("removeOwnSocket on a missing path: %v", err)
	}
}

// shortDir returns a directory whose path leaves room for a socket
// name, which t.TempDir() on macOS does not.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if !FitsSocketBudget(filepath.Join(d, "x.sock")) {
		t.Skipf("even %s is too long for a unix socket here", d)
	}
	return d
}

// An empty codexHome is a failed readiness check, not a pass.
//
// The first version skipped the comparison when the field was absent,
// which made the check optional exactly when it mattered: the real
// binary always reports it, so an empty value means a version change or
// a peer that is not the child — the two situations the check exists
// for.
func TestAnEmptyCodexHomeFailsReadiness(t *testing.T) {
	fake, tr := appserver.NewFake()
	defer fake.Close()
	fake.Handle("initialize", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]string{"userAgent": "x"}) // no codexHome
	})
	r := &Runtime{
		cfg:    Config{Home: "/tmp/h", HomeKind: FixtureHome},
		client: appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}}),
		done:   make(chan struct{}),
	}
	defer r.client.Close() //nolint:errcheck

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.initialize(ctx)
	if err == nil {
		t.Fatal("a server that reported no home was accepted as ready")
	}
	// The MESSAGE. sameDir("", home) is false, so the comparison after
	// it already refuses — the explicit branch exists so a reader is
	// told what actually happened rather than being told the home
	// differed, which would be misleading.
	if !strings.Contains(err.Error(), "did not report which home") {
		t.Errorf("error = %q, want it to say the home was not reported", err)
	}
}

// Process output is redacted for a non-fixture home.
//
// describeHome carefully names the KIND rather than the path, and the
// first version then appended raw stderr in the same string — where
// Codex prints the path it could not read. A managed home's path
// contains an email address, and an error is the surface most likely to
// be pasted into an issue.
func TestProcessOutputIsRedactedForANonFixtureHome(t *testing.T) {
	home := "/Users/x/.cux/providers/codex/accounts/01-person-example.test"
	r := &Runtime{cfg: Config{Home: home, HomeKind: ManagedHome}, stderr: &boundedBuffer{max: 4096}}
	_, _ = r.stderr.Write([]byte("ERROR: failed to read " + home + "/auth.json: permission denied"))

	got := r.StderrSnippet()
	if strings.Contains(got, home) || strings.Contains(got, "person") {
		t.Errorf("the managed home's path reached a diagnostic: %q", got)
	}
	if !strings.Contains(got, "managed home") {
		t.Errorf("the redaction removed the context too: %q", got)
	}
	// A fixture home is not redacted: there is nothing to protect, and
	// the path is the useful part of the diagnostic.
	f := &Runtime{cfg: Config{Home: "/tmp/fix", HomeKind: FixtureHome}, stderr: &boundedBuffer{max: 4096}}
	_, _ = f.stderr.Write([]byte("ERROR at /tmp/fix"))
	if !strings.Contains(f.StderrSnippet(), "/tmp/fix") {
		t.Error("a fixture home's diagnostic was redacted, which loses the useful part")
	}
}

// Done closes even when Stop refuses, so a caller waiting on it after a
// refused Stop does not block for ever on every adopted runtime.
func TestDoneClosesEvenWhenStopIsRefused(t *testing.T) {
	r, err := Adopt(nil, "/tmp/h", NativeHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(); err == nil {
		t.Fatal("Stop succeeded on an adopted runtime")
	}
	select {
	case <-r.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done never closed after a refused Stop")
	}
}

// Start refuses a Config that did not say what kind of home this is.
//
// The zero value is already restrictive, so this is belt and braces —
// but a caller who forgot should be told rather than silently given the
// safe default and left believing they configured something.
func TestStartRefusesAConfigWithNoStatedHomeKind(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Start(ctx, Config{Exe: "/bin/true", Home: t.TempDir()})
	if err == nil {
		t.Fatal("a Config with no stated home kind was accepted")
	}
	if !strings.Contains(err.Error(), "does not say") {
		t.Errorf("err = %v, want it to name the missing kind", err)
	}
}

// Adopt refuses a client whose permissions disagree with the home kind.
//
// The first version stored a kind it could not enforce: a client built
// MayAuthenticate:true adopted as NativeHome produced a runtime
// reporting the most restrictive kind on a connection that would
// happily send turn/start against ~/.codex. HomeKind() reads as a
// safety property, so it has to be one.
func TestAdoptRefusesAClientThatDisagreesWithTheHomeKind(t *testing.T) {
	f, tr := appserver.NewFake()
	defer f.Close()
	permissive := appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}, MayAuthenticate: true})
	defer permissive.Close() //nolint:errcheck

	if _, err := Adopt(permissive, "/tmp/h", NativeHome); err == nil {
		t.Error("an authenticating client was adopted as a native home")
	}
	if _, err := Adopt(permissive, "/tmp/h", ManagedHome); err == nil {
		t.Error("an authenticating client was adopted as a managed home")
	}
	if _, err := Adopt(permissive, "/tmp/h", FixtureHome); err != nil {
		t.Errorf("an authenticating client could not be adopted as a fixture: %v", err)
	}
	if _, err := Adopt(permissive, "/tmp/h", UnknownHome); err == nil {
		t.Error("a runtime was adopted with no stated home kind")
	}

	f2, tr2 := appserver.NewFake()
	defer f2.Close()
	restricted := appserver.New(tr2, appserver.Options{Owner: appserver.NotOwned{}})
	defer restricted.Close() //nolint:errcheck
	if _, err := Adopt(restricted, "/tmp/h", NativeHome); err != nil {
		t.Errorf("a restricted client could not be adopted as a native home: %v", err)
	}
	if _, err := Adopt(restricted, "/tmp/h", FixtureHome); err == nil {
		t.Error("a restricted client was adopted as a fixture, which may authenticate")
	}
}

// An active-slot runtime must name a slot, and the store must agree.
//
// The kind is the CALLER's assertion. The store is cux's own record of
// a login it performed. Without this check a held slot becomes an
// authenticating runtime by relabelling one struct field, which is the
// whole Phase 9 hazard in one line.
func TestAnActiveSlotRuntimeIsBoundToAVerifiedSlot(t *testing.T) {
	orig := slotLookup
	t.Cleanup(func() { slotLookup = orig })

	slotHome := t.TempDir()
	otherHome := t.TempDir()
	slotLookup = func(n int) (slotFacts, error) {
		switch n {
		case 1:
			return slotFacts{Home: slotHome, Active: true, AccountID: "acct-1", WorkspaceID: "ws-1"}, nil
		case 2:
			return slotFacts{Home: otherHome, Active: false, AccountID: "acct-2"}, nil // held
		}
		return slotFacts{}, errors.New("no such slot")
	}

	for _, tc := range []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"an active slot in its own home", Config{HomeKind: ActiveSlotHome, Slot: 1, Home: slotHome}, true},
		{"an active-slot runtime naming no slot", Config{HomeKind: ActiveSlotHome, Home: slotHome}, false},
		{"a HELD slot relabelled active", Config{HomeKind: ActiveSlotHome, Slot: 2, Home: otherHome}, false},
		{"an active slot pointed at another home", Config{HomeKind: ActiveSlotHome, Slot: 1, Home: otherHome}, false},
		{"a slot that does not exist", Config{HomeKind: ActiveSlotHome, Slot: 9, Home: slotHome}, false},
		// And the other direction: a non-authenticating kind must not
		// carry a slot, so the field cannot be left behind by an edit
		// that changed the kind.
		{"a managed runtime naming a slot", Config{HomeKind: ManagedHome, Slot: 1, Home: slotHome}, false},
		{"a fixture runtime naming a slot", Config{HomeKind: FixtureHome, Slot: 1, Home: slotHome}, false},
		{"a managed runtime naming none", Config{HomeKind: ManagedHome, Home: otherHome}, true},
	} {
		_, err := bindActiveSlot(tc.cfg)
		if tc.ok && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

// Only a fixture home and an active slot may authenticate.
//
// Stated over every kind rather than over the two that may, so a kind
// added later fails this test until somebody decides on purpose.
func TestOnlyAFixtureOrActiveSlotHomeMayAuthenticate(t *testing.T) {
	may := map[HomeKind]bool{FixtureHome: true, ActiveSlotHome: true}
	for _, k := range []HomeKind{UnknownHome, FixtureHome, ManagedHome, NativeHome, ActiveSlotHome} {
		if got := k.MayAuthenticate(); got != may[k] {
			t.Errorf("%v.MayAuthenticate() = %v, want %v", k, got, may[k])
		}
	}
	// The held slot is the one that matters, and it is named
	// separately: a managed home holds a COPY, and the native ~/.codex
	// owns what it copied.
	if ManagedHome.MayAuthenticate() {
		t.Error("a held slot may authenticate on a credential the native home owns")
	}
}

// The runtime authority is built from the STORE, never from the Config.
//
// The Config is what the caller asserted; the store is what cux
// recorded when it performed the login. A caller that could supply the
// account name could direct a turn at an account it is not entitled to,
// and the only thing that would notice is the bill.
func TestTheRuntimeAuthorityComesFromTheStoreNotTheCaller(t *testing.T) {
	orig := slotLookup
	t.Cleanup(func() { slotLookup = orig })
	home := t.TempDir()
	slotLookup = func(n int) (slotFacts, error) {
		if n != 1 {
			return slotFacts{}, errors.New("no such slot")
		}
		return slotFacts{Home: home, Active: true, AccountID: "the-real-account", WorkspaceID: "ws-1"}, nil
	}

	// The caller names the same directory by a DIFFERENT string. The
	// binding accepts it -- sameDir is what decides -- and the
	// authority must record the store's canonical string, not the
	// caller's spelling of it.
	got, err := bindActiveSlot(Config{HomeKind: ActiveSlotHome, Slot: 1, Home: home + "/."})
	if err != nil {
		t.Fatalf("bindActiveSlot: %v", err)
	}
	if got.AccountID != "the-real-account" || got.Slot != 1 {
		t.Fatalf("authority = %+v", got)
	}
	if got.Home != home {
		t.Fatalf("the authority recorded the caller's spelling %q, not the store's %q", got.Home, home)
	}
	if !got.Valid() {
		t.Error("the authority is not valid")
	}

	// A non-authenticating runtime gets the ZERO authority, which
	// permits nothing.
	none, err := bindActiveSlot(Config{HomeKind: ManagedHome, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if none.Valid() {
		t.Errorf("a managed runtime was given a valid authority: %+v", none)
	}

	// A slot with no recorded identity cannot produce one.
	slotLookup = func(int) (slotFacts, error) {
		return slotFacts{Home: home, Active: true}, nil
	}
	if _, err := bindActiveSlot(Config{HomeKind: ActiveSlotHome, Slot: 1, Home: home}); err == nil {
		t.Error("a slot recording no account produced an authority")
	}
}
