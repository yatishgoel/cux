package claude

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fakeBin(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// longRunningBin writes a script that installs its signal disposition,
// announces that it has done so, and then waits.
//
// The announcement is not decoration. Signalling a shell that has not
// reached its trap yet kills it by default disposition, so a test that
// signals straight after Start proves nothing about the ladder — it
// races the interpreter's startup and wins by accident.
func longRunningBin(t *testing.T, name, setup, tail string) (bin, ready string) {
	t.Helper()
	dir := t.TempDir()
	ready = filepath.Join(dir, "ready")
	bin = filepath.Join(dir, name)
	script := "#!/bin/sh\n" + setup + "\n: > " + ready + "\n" + tail + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, ready
}

func waitReady(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("child never became ready (%s)", path)
}

// CLAUDERT-001: the override wins over PATH, and PATH is used when it is
// unset. CUX_CLAUDE_BIN is long-standing user-facing surface.
func TestBinResolution(t *testing.T) {
	override := fakeBin(t, "my-claude", "exit 0")
	t.Setenv("CUX_CLAUDE_BIN", override)
	rt, err := NewRuntime("/usr/bin/cux")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Bin() != override {
		t.Errorf("bin = %q, want the override %q", rt.Bin(), override)
	}

	onPath := fakeBin(t, "claude", "exit 0")
	t.Setenv("CUX_CLAUDE_BIN", "")
	t.Setenv("PATH", filepath.Dir(onPath))
	rt, err = NewRuntime("/usr/bin/cux")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Bin() != onPath {
		t.Errorf("bin = %q, want the PATH hit %q", rt.Bin(), onPath)
	}
}

// CLAUDERT-002: the two refusal messages, in full.
//
// Both are the first thing a user sees when their install is wrong, and
// both name the way out. Pinned as literals because a reword is a
// user-visible change and this slice claims to make none.
func TestRefusalMessagesAreUnchanged(t *testing.T) {
	t.Setenv("CUX_CLAUDE_BIN", "")
	t.Setenv("PATH", t.TempDir())
	_, err := NewRuntime("/usr/bin/cux")
	if err == nil {
		t.Fatal("resolved with an empty PATH")
	}
	if got, want := err.Error(), "`claude` not found on PATH — install Claude Code first, or set CUX_CLAUDE_BIN"; got != want {
		t.Errorf("not-found = %q, want %q", got, want)
	}

	self := fakeBin(t, "cux", "exit 0")
	t.Setenv("CUX_CLAUDE_BIN", self)
	_, err = NewRuntime(self)
	if err == nil {
		t.Fatal("agreed to launch cux as claude")
	}
	if got, want := err.Error(), "refusing to launch cux as the claude binary (loop)"; got != want {
		t.Errorf("loop = %q, want %q", got, want)
	}
}

// The loop guard has two arms and both matter: argv[0] catches the exact
// case, the /cux suffix catches a shim earlier on PATH under a different
// invocation.
func TestLoopGuardCatchesBothShapes(t *testing.T) {
	self := fakeBin(t, "cux", "exit 0")

	t.Setenv("CUX_CLAUDE_BIN", self)
	if _, err := NewRuntime(self); err == nil {
		t.Error("argv[0] match not caught")
	}
	if _, err := NewRuntime("/completely/different/path"); err == nil {
		t.Error("/cux suffix not caught")
	}

	// A binary that merely contains "cux" is not a loop.
	ok := fakeBin(t, "cuxlike-claude", "exit 0")
	t.Setenv("CUX_CLAUDE_BIN", ok)
	if _, err := NewRuntime("/usr/bin/cux"); err != nil {
		t.Errorf("a binary named cuxlike-claude is not cux: %v", err)
	}
}

// CLAUDERT-003: exit-code extraction. A non-zero exit is an outcome the
// supervisor handles, not an error — treating it as one would turn every
// rate-limited turn into a hard failure.
func TestWaitReportsExitCodeWithoutError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh")
	}
	for _, code := range []int{0, 1, 7, 130} {
		bin := fakeBin(t, "claude", "exit "+itoa(code))
		t.Setenv("CUX_CLAUDE_BIN", bin)
		rt, err := NewRuntime("/usr/bin/cux")
		if err != nil {
			t.Fatal(err)
		}
		sess, err := rt.Start(nil, os.Environ(), nil)
		if err != nil {
			t.Fatal(err)
		}
		got, werr := sess.Wait()
		sess.Close()
		if werr != nil {
			t.Errorf("exit %d returned an error: %v", code, werr)
		}
		if got != code {
			t.Errorf("exit code = %d, want %d", got, code)
		}
	}
}

// CLAUDERT-004: the escalation notice, in full. It is printed on the
// swap path when claude will not leave, and nothing else asserts on it.
func TestStopEscalationNoticeIsUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal semantics")
	}
	// Ignores the interrupt, so the ladder must run to the deadline.
	// A shell that ignores the interrupt with a child of its own — issue
	// #3's exact shape, so this also exercises the reaping that follows
	// the kill.
	bin, ready := longRunningBin(t, "claude", "trap '' INT", "sleep 30")
	t.Setenv("CUX_CLAUDE_BIN", bin)
	rt, err := NewRuntime("/usr/bin/cux")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := rt.Start(nil, os.Environ(), nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = sess.Wait() }()
	waitReady(t, ready)

	var buf bytes.Buffer
	start := time.Now()
	sess.Stop(&buf)
	<-done
	sess.Close()

	if !strings.Contains(buf.String(), "cux: claude did not exit cleanly, terminating…") {
		t.Errorf("notice = %q", buf.String())
	}
	// It escalated rather than returning immediately: the grace period
	// is what gives claude time to flush a transcript.
	if elapsed := time.Since(start); elapsed < stopGrace {
		t.Errorf("escalated after %s, want at least the %s grace", elapsed, stopGrace)
	}
}

// A child that honours the interrupt exits quietly — no notice, no
// escalation. This is the ordinary swap.
func TestStopIsSilentWhenTheChildLeavesOnItsOwn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal semantics")
	}
	// exec, so the process cux signals IS the sleep. A shell in between
	// would not leave quietly: bash defers a SIGINT until its foreground
	// child finishes, which is why the escalation path exists at all.
	bin, ready := longRunningBin(t, "claude", ":", "exec sleep 30")
	t.Setenv("CUX_CLAUDE_BIN", bin)
	rt, _ := NewRuntime("/usr/bin/cux")
	sess, err := rt.Start(nil, os.Environ(), nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = sess.Wait() }()
	waitReady(t, ready)

	var buf bytes.Buffer
	start := time.Now()
	sess.Stop(&buf)
	<-done
	sess.Close()

	if buf.Len() != 0 {
		t.Errorf("wrote %q, want nothing", buf.String())
	}
	if elapsed := time.Since(start); elapsed >= stopGrace {
		t.Errorf("took %s; it should not have waited out the grace period", elapsed)
	}
}

// Stop on a runtime whose process never started is a no-op, not a panic
// or a signal to pid 0 (which on Unix means "the whole process group").
func TestStopOnAnUnstartedSessionIsANoOp(t *testing.T) {
	var buf bytes.Buffer
	(&Session{ch: deadChild{}}).Stop(&buf)
	if buf.Len() != 0 {
		t.Errorf("wrote %q", buf.String())
	}
}

type deadChild struct{}

func (deadChild) Pid() int               { return 0 }
func (deadChild) Signal(os.Signal) error { panic("must not signal a pid-0 child") }
func (deadChild) Kill() error            { panic("must not kill a pid-0 child") }
func (deadChild) Exited() bool           { return true }
func (deadChild) Wait() error            { return nil }

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
