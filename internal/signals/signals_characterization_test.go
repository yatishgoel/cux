package signals

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// Characterization tests for the file-based signal bus.
//
// This package had no tests at HEAD (105ca68). The bus is the entire
// channel between Claude Code's hooks and the wrapper, so every property
// pinned here is one a provider-neutral event layer must preserve or
// consciously replace.

func isolateSignals(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
}

// SIG-001: the on-disk name is "{wrapperPID}-{name}" under runtime/signals.
// The wrapper reads by exact path, so this layout is load-bearing.
func TestSignalPathIsPIDPrefixedName(t *testing.T) {
	isolateSignals(t)

	got := Path(4021, Stopped)
	if filepath.Base(got) != "4021-stopped" {
		t.Fatalf("Path basename = %q, want %q", filepath.Base(got), "4021-stopped")
	}
	if filepath.Base(filepath.Dir(got)) != "signals" {
		t.Fatalf("Path parent dir = %q, want %q", filepath.Base(filepath.Dir(got)), "signals")
	}
}

// SIG-002: presence of the file is the event. Write creates it, Read
// reports it, Consume removes it, and Read then reports absence.
func TestWriteReadConsumeRoundTrip(t *testing.T) {
	isolateSignals(t)
	const pid = 1234

	if _, present, err := Read(pid, Stopped); err != nil || present {
		t.Fatalf("before write: present=%v err=%v, want false/nil", present, err)
	}

	want := StoppedPayload{SessionID: "sess-abc", Timestamp: time.Unix(1700000000, 0).UTC()}
	if err := Write(pid, Stopped, want); err != nil {
		t.Fatal(err)
	}

	b, present, err := Read(pid, Stopped)
	if err != nil || !present {
		t.Fatalf("after write: present=%v err=%v, want true/nil", present, err)
	}
	got, err := DecodeStopped(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != want.SessionID {
		t.Fatalf("SessionID = %q, want %q", got.SessionID, want.SessionID)
	}

	if err := Consume(pid, Stopped); err != nil {
		t.Fatal(err)
	}
	if _, present, _ := Read(pid, Stopped); present {
		t.Fatal("signal still present after Consume")
	}
}

// SIG-003: Consume is idempotent — removing an absent signal is not an
// error. The wrapper's poll loop relies on this.
func TestConsumeIsIdempotent(t *testing.T) {
	isolateSignals(t)
	if err := Consume(999, RateLimited); err != nil {
		t.Fatalf("Consume on absent signal returned %v, want nil", err)
	}
}

// SIG-004: a nil payload writes a zero-byte marker that still reads as
// present. Read must distinguish "no file" from "empty file".
func TestNilPayloadWritesAPresentMarker(t *testing.T) {
	isolateSignals(t)
	const pid = 77

	if err := Write(pid, SessionStarted, nil); err != nil {
		t.Fatal(err)
	}
	b, present, err := Read(pid, SessionStarted)
	if err != nil || !present {
		t.Fatalf("marker: present=%v err=%v, want true/nil", present, err)
	}
	if len(b) != 0 {
		t.Fatalf("marker payload = %q, want empty", b)
	}
}

// SIG-005: signals are written at 0600 and the directory at 0700.
// Payloads can carry session ids and error text, so the mode is a
// security property, not an accident.
func TestSignalFileModeIs0600(t *testing.T) {
	// runtime.GOOS, not os.Getenv("GOOS"). GOOS is a build constant and
	// is never present in the environment, so the env-var form skips
	// nowhere: this asserts POSIX modes on Windows, where FileInfo
	// reports 0666 for any writable file, and fails there while
	// Ubuntu-only CI stays green. Found by the Phase 7G audit (#117)
	// sweeping for a mistake made earlier in the same phase.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes not meaningful on Windows")
	}
	isolateSignals(t)
	const pid = 55

	if err := Write(pid, RateLimited, RateLimitedPayload{Timestamp: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(Path(pid, RateLimited))
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("signal file mode = %v, want 0600", perm)
	}
	di, err := os.Stat(Dir())
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Fatalf("signal dir mode = %v, want 0700", perm)
	}
}

// SIG-006: a second write of the same signal OVERWRITES rather than
// queueing. The package doc claims a repeat "is recorded as another file
// write — never coalesced", which is true only across the wrapper's poll
// tick; within one tick the earlier payload is lost. Pinned as observed.
func TestSecondWriteOverwritesRatherThanQueues(t *testing.T) {
	isolateSignals(t)
	const pid = 31

	if err := Write(pid, RateLimited, RateLimitedPayload{Message: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := Write(pid, RateLimited, RateLimitedPayload{Message: "second"}); err != nil {
		t.Fatal(err)
	}

	b, present, err := Read(pid, RateLimited)
	if err != nil || !present {
		t.Fatalf("present=%v err=%v", present, err)
	}
	got, err := DecodeRateLimited(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Message != "second" {
		t.Fatalf("Message = %q, want %q (last write wins)", got.Message, "second")
	}

	// And exactly one file exists for this pid — not two.
	entries, err := os.ReadDir(Dir())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Name() == "31-rate-limited" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("found %d files for the signal, want 1", n)
	}
}

// SIG-007: PID namespacing. Two wrappers never observe each other's
// events. This is what lets N terminals run without coordination.
func TestSignalsArePIDNamespaced(t *testing.T) {
	isolateSignals(t)

	if err := Write(100, Stopped, StoppedPayload{SessionID: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, present, _ := Read(200, Stopped); present {
		t.Fatal("pid 200 observed pid 100's signal")
	}
	if _, present, _ := Read(100, Stopped); !present {
		t.Fatal("pid 100 lost its own signal")
	}
}

// SIG-008: CleanupForPID removes only that PID's signals, and its prefix
// match is boundary-safe — cleaning pid 4 must not touch pid 42.
func TestCleanupForPIDIsPrefixBoundarySafe(t *testing.T) {
	isolateSignals(t)

	if err := Write(4, Stopped, nil); err != nil {
		t.Fatal(err)
	}
	if err := Write(4, RateLimited, nil); err != nil {
		t.Fatal(err)
	}
	if err := Write(42, Stopped, nil); err != nil {
		t.Fatal(err)
	}

	CleanupForPID(4)

	if _, present, _ := Read(4, Stopped); present {
		t.Fatal("pid 4 stopped survived cleanup")
	}
	if _, present, _ := Read(4, RateLimited); present {
		t.Fatal("pid 4 rate-limited survived cleanup")
	}
	if _, present, _ := Read(42, Stopped); !present {
		t.Fatal("CleanupForPID(4) wrongly removed pid 42's signal")
	}
}

// SIG-009: CleanupForPID on a missing directory is a silent no-op, so a
// wrapper starting before any signal exists does not fail.
func TestCleanupForPIDToleratesMissingDir(t *testing.T) {
	isolateSignals(t)
	CleanupForPID(1) // must not panic
}

// SIG-010: every signal name's payload survives a Write/Read/Decode
// round trip. This pins the wire shapes a provider-neutral event model
// would have to carry.
func TestAllPayloadShapesRoundTrip(t *testing.T) {
	isolateSignals(t)
	const pid = 900
	now := time.Unix(1700000123, 0).UTC()

	t.Run("session-started", func(t *testing.T) {
		if err := Write(pid, SessionStarted, SessionStartedPayload{
			SessionID: "s1", CWD: "/tmp/x", Source: "startup", Timestamp: now,
		}); err != nil {
			t.Fatal(err)
		}
		b, _, _ := Read(pid, SessionStarted)
		got, err := DecodeSessionStarted(b)
		if err != nil {
			t.Fatal(err)
		}
		if got.SessionID != "s1" || got.CWD != "/tmp/x" || got.Source != "startup" {
			t.Fatalf("round trip lost fields: %+v", got)
		}
	})

	t.Run("switch-requested", func(t *testing.T) {
		if err := Write(pid, SwitchRequested, SwitchRequestedPayload{
			Target: "2", ResumeMessage: "go on", Timestamp: now,
		}); err != nil {
			t.Fatal(err)
		}
		b, _, _ := Read(pid, SwitchRequested)
		got, err := DecodeSwitchRequested(b)
		if err != nil {
			t.Fatal(err)
		}
		if got.Target != "2" || got.ResumeMessage != "go on" {
			t.Fatalf("round trip lost fields: %+v", got)
		}
	})

	t.Run("turn-failed", func(t *testing.T) {
		if err := Write(pid, TurnFailed, TurnFailedPayload{Message: "boom", Timestamp: now}); err != nil {
			t.Fatal(err)
		}
		b, _, _ := Read(pid, TurnFailed)
		got, err := DecodeTurnFailed(b)
		if err != nil {
			t.Fatal(err)
		}
		if got.Message != "boom" {
			t.Fatalf("round trip lost message: %+v", got)
		}
	})

	t.Run("prompt-submitted", func(t *testing.T) {
		if err := Write(pid, PromptSubmitted, PromptSubmittedPayload{
			StartsTurn: true, Timestamp: now,
		}); err != nil {
			t.Fatal(err)
		}
		b, _, _ := Read(pid, PromptSubmitted)
		got, err := DecodePromptSubmitted(b)
		if err != nil {
			t.Fatal(err)
		}
		if !got.StartsTurn {
			t.Fatalf("round trip lost StartsTurn: %+v", got)
		}
	})
}

// SIG-011: the six signal names are the complete set at HEAD. A future
// provider-neutral event enum must map onto (or consciously extend)
// exactly these.
func TestSignalNameSetIsStable(t *testing.T) {
	want := map[Name]string{
		SessionStarted:  "session-started",
		Stopped:         "stopped",
		RateLimited:     "rate-limited",
		SwitchRequested: "switch-requested",
		TurnFailed:      "turn-failed",
		PromptSubmitted: "prompt-submitted",
	}
	for name, literal := range want {
		if string(name) != literal {
			t.Errorf("signal name %q != %q — on-disk filename changed", name, literal)
		}
	}
}
