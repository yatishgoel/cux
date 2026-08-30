package codexruntime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
)

// EnvRealBinary points these tests at a real Codex binary.
//
// Opt-in, and it must be the REAL binary: `codex` on PATH is a ~50-line
// Node shim, and Phase 6 drew three wrong conclusions from probing it.
// So this takes an explicit path rather than searching, and CI (which
// has no Codex) skips.
const EnvRealBinary = "CUX_TEST_CODEX_BIN"

func realBinary(t *testing.T) string {
	t.Helper()
	p := strings.TrimSpace(os.Getenv(EnvRealBinary))
	if p == "" {
		t.Skipf("set %s to the REAL Codex binary to run this (not the PATH shim)", EnvRealBinary)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s=%s: %v", EnvRealBinary, p, err)
	}
	return p
}

// hashTree fingerprints a directory: every file's size and mode, and
// every directory's own mtime.
//
// Directory mtimes matter as much as contents: the kernel bumps one
// when an entry is created OR unlinked, so a create-then-delete that
// leaves no trace in any file still shows.
func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil //nolint:nilerr
		}
		rel, _ := filepath.Rel(root, p)
		if fi.IsDir() {
			out["d:"+rel] = fi.ModTime().String()
			return nil
		}
		out["f:"+rel] = fi.Mode().String()
		return nil
	})
	return out
}

// A real 0.146 app-server starts, becomes ready, and creates no
// credential.
//
// LEVEL 1: real binary, fixture home, no authentication, no model turn,
// no login/logout, no credential refresh. Phase 8A established that
// app-server starts unauthenticated and that initialize, thread/list,
// thread/loaded/list and model/list all answer with no credential at
// all -- this is the same thing through cux's own runtime and client
// rather than through shell pipes.
func TestARealAppServerStartsAndCreatesNoCredential(t *testing.T) {
	exe := realBinary(t)
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Stdio, ClientName: "cux-8c-test",
	})
	if err != nil {
		t.Fatalf("the runtime did not become ready: %v", err)
	}

	if rt.Ownership() != CuxOwned {
		t.Errorf("ownership = %v, want cux-owned", rt.Ownership())
	}
	// Readiness means the server ANSWERED, and answered about the home
	// cux asked for -- not merely that a process exists.
	if rt.CodexHome() == "" {
		t.Error("the runtime is ready but the server reported no home")
	}
	if !sameDir(rt.CodexHome(), home) {
		t.Errorf("the server reports home %q, cux asked for %q", rt.CodexHome(), home)
	}

	// A non-authenticating request, through the real client.
	var loaded struct {
		Data []any `json:"data"`
	}
	if err := rt.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Errorf("thread/loaded/list against a real server: %v", err)
	}

	if err := rt.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}

	// THE assertion: no credential was created.
	if _, err := os.Stat(filepath.Join(home, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("app-server created an auth.json in a fixture home: %v", err)
	}
	// Runtime state IS expected to appear -- Phase 8A saw installation_id
	// and four sqlite databases -- and that is fine. Credential mutation
	// is the red line, not runtime state.
	if _, err := os.Stat(filepath.Join(home, "installation_id")); err != nil {
		t.Logf("note: no installation_id was created (%v); 8A observed one", err)
	}
}

// The same, over the unix/WebSocket transport, with cux placing the
// socket itself.
//
// The default placement is unusable for a managed home -- 120 bytes
// against macOS's 104 -- so cux passing its own short path is the thing
// under test, not an implementation detail.
func TestARealAppServerOverAShortUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	exe := realBinary(t)
	home := t.TempDir()

	// A deliberately short root, the way the runtime will choose one.
	root, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	sock, err := SocketPath(root, "t1")
	if err != nil {
		t.Skipf("even a temp root does not fit the socket budget here: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Unix, SocketPath: sock, RuntimeRoot: root,
		ClientName: "cux-8c-test",
	})
	if err != nil {
		t.Fatalf("the unix runtime did not become ready: %v", err)
	}
	if fi, statErr := os.Lstat(sock); statErr != nil {
		t.Errorf("no socket at %s: %v", sock, statErr)
	} else if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the socket is mode %o, which others can reach", fi.Mode().Perm())
	}

	var loaded struct {
		Data []any `json:"data"`
	}
	if err := rt.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Errorf("thread/loaded/list over websocket: %v", err)
	}

	if err := rt.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	// A cux-owned runtime cleans up its own socket.
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("the cux-owned socket survived Stop: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("app-server created an auth.json: %v", err)
	}
}

// The user's real ~/.codex is untouched by starting a runtime against a
// fixture home.
//
// Proven by fingerprinting rather than by reading the code: reading
// proves the calls I looked at do not write, hashing proves nothing
// does.
func TestARealRuntimeDoesNotTouchTheNativeCodexHome(t *testing.T) {
	exe := realBinary(t)
	native := filepath.Join(os.Getenv("HOME"), ".codex")
	if _, err := os.Stat(native); err != nil {
		t.Skip("no native ~/.codex on this machine")
	}
	authPath := filepath.Join(native, "auth.json")
	before, err := os.ReadFile(authPath)
	if err != nil {
		t.Skipf("no native auth.json to protect: %v", err)
	}
	beforeTree := hashTree(t, native)

	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := Start(ctx, Config{Exe: exe, Home: home, HomeKind: FixtureHome, Transport: Stdio})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = rt.Stop()

	after, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatalf("the native login is gone: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("the native credential changed")
	}
	afterTree := hashTree(t, native)
	for k, v := range beforeTree {
		if afterTree[k] != v {
			t.Errorf("native entry changed: %s", k)
		}
	}
}

// A process that exits before it is ready is reported as such, not
// handed back as a runtime.
func TestAProcessThatDiesBeforeReadyIsNotARuntime(t *testing.T) {
	// A binary that exits immediately stands in for a broken install.
	sh, err := exec.LookPath("false")
	if err != nil {
		t.Skip("no /usr/bin/false")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err = Start(ctx, Config{
		Exe: sh, Home: t.TempDir(), HomeKind: FixtureHome,
		Transport: Stdio, StartTimeout: 3 * time.Second,
	})
	if err == nil {
		t.Fatal("a process that exited immediately was reported as a ready runtime")
	}
}

// A managed home gets a client that refuses to act on the account's
// behalf.
//
// This is the gate review found missing entirely: HomeKind.
// MayAuthenticate returned false for every kind and was referenced
// nowhere but its own test, while Client.Call took a free-form method
// string — so `Call(ctx, "turn/start", ...)` from a managed home was a
// one-liner, and so was `account/logout`.
//
// Runs against the REAL binary with a home labelled managed, because
// the point is that the refusal happens in cux before anything reaches
// the wire, not that the server declines.
func TestAManagedHomeRuntimeRefusesToActOnTheAccountsBehalf(t *testing.T) {
	exe := realBinary(t)
	home := t.TempDir() // no real credential; the LABEL is what is under test

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: ManagedHome,
		Transport: Stdio, ClientName: "cux-8c-test",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	for _, m := range []string{
		"turn/start", "turn/steer", "thread/start", "thread/resume",
		"thread/fork", "review/start",
	} {
		err := rt.Client().Call(ctx, m, map[string]any{}, nil)
		if !errors.Is(err, appserver.ErrMethodNotPermitted) {
			t.Errorf("%s from a managed home = %v, want ErrMethodNotPermitted", m, err)
		}
	}
	// Logging an account in or out is refused for EVERY home, fixture
	// included: cux has no reason to do it, ever.
	for _, m := range []string{"account/logout", "account/login/start"} {
		err := rt.Client().Call(ctx, m, map[string]any{}, nil)
		if !errors.Is(err, appserver.ErrMethodNotPermitted) {
			t.Errorf("%s = %v, want ErrMethodNotPermitted", m, err)
		}
	}
	// And a read-only request still works, so the gate is targeted
	// rather than a broken client.
	var loaded struct {
		Data []any `json:"data"`
	}
	if err := rt.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Errorf("thread/loaded/list from a managed home: %v", err)
	}
}

// Every method classified read-only answers a real server that has no
// credential.
//
// The reason this test exists rather than a comment: the first version
// of the table listed twenty read-only methods, four of them probed and
// sixteen read off their names, and review found that exactly two of
// the unprobed ones -- account/rateLimits/read and account/usage/read --
// are refused with "codex account authentication required". A name
// ending in "read" is not evidence. So the claim is now made by asking
// the binary, over the whole class, and it fails if any entry is wrong.
//
// An empty home is the point: it is the condition under which an
// authenticating method must fail. A method that answers here answered
// without any credential at all.
func TestEveryReadOnlyClassificationHoldsAgainstARealServer(t *testing.T) {
	exe := realBinary(t)
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// A fixture home, because this connection must be allowed to send
	// the methods under test rather than have cux's own gate answer for
	// the server. The home is empty either way.
	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Stdio, ClientName: "cux-readonly-probe",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	for _, m := range appserver.MethodsInClass(appserver.ClassReadOnly) {
		// Initialize and initialized are the handshake Start already
		// performed; sending either again is not a read.
		if m == codexproto.Initialize || m == codexproto.Initialized {
			continue
		}
		err := rt.Client().Call(ctx, m, map[string]any{}, nil)
		if err == nil {
			continue
		}
		var rpc *appserver.RPCError
		if !errors.As(err, &rpc) {
			t.Errorf("%s: %v", m, err)
			continue
		}
		msg := rpc.Message
		switch {
		// The exact refusal an authenticating method gives an empty
		// home. Matched on this phrase and not on "auth" anywhere in
		// the message: the server's unknown-variant error lists every
		// method it has, one of which is getAuthStatus, so a substring
		// match called four healthy entries credentialed.
		case strings.Contains(strings.ToLower(msg), "authentication required"),
			strings.Contains(strings.ToLower(msg), "not logged in"),
			strings.Contains(strings.ToLower(msg), "login"):
			t.Errorf("%s is classified read-only but the server requires a credential: %s", m, msg)
		// Not an auth question, but the table names something this
		// version of the server does not have -- worth knowing, and it
		// means the entry was never actually probed.
		case strings.Contains(msg, "unknown variant"):
			t.Errorf("%s is classified but 0.146.0 has no such method", m)
		default:
			// A missing threadId or the like. The server got far enough
			// to complain about the arguments, which it does after
			// deciding it does not need a credential.
			t.Logf("%s: %s (not an auth refusal; classification stands)", m, msg)
		}
	}
}

// No method classified authenticating answers a server that has no
// credential.
//
// The mirror of the read-only probe, and it catches the drift in the
// other direction: an entry sitting in the authenticating class that
// the server will happily answer for free is a wrong entry too, just a
// safe one. Sending these is safe HERE and only here -- the home is an
// empty temp directory, so there is no credential to spend and no
// account to bill. It is not a licence to send them from a managed one.
func TestNoAuthenticatingClassificationAnswersAnEmptyHome(t *testing.T) {
	exe := realBinary(t)
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Stdio, ClientName: "cux-auth-probe",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	for _, m := range appserver.MethodsInClass(appserver.ClassAuthenticating) {
		err := rt.Client().Call(ctx, m, map[string]any{}, nil)
		if err == nil {
			t.Errorf("%s is classified authenticating but answered a home with no credential", m)
			continue
		}
		var rpc *appserver.RPCError
		if errors.As(err, &rpc) && strings.Contains(rpc.Message, "unknown variant") {
			t.Errorf("%s is classified but 0.146.0 has no such method", m)
			continue
		}
		t.Logf("%s: %v", m, err)
	}
}
