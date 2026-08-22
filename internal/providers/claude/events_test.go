package claude

import (
	"os"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/signals"
)

func signalHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if err := os.MkdirAll(signals.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
}

// CLAUDEEVENTS-001: drain returns every pending signal exactly once, in
// a fixed order that does not depend on arrival or on payload
// timestamps.
//
// The fixed order is NOT what decides priority — two events in one tick
// are resolved by the supervisor's branch order, and
// internal/wrapper.TestDrainOrderDoesNotChangeTheDecision pins that.
// What this pins is that the adapter is deterministic: the signals are
// written in the opposite order, with timestamps that also disagree, and
// what comes back does not move. Determinism is what makes the one thing
// slice order does decide — which of two same-kind observations survives
// the supervisor's collapse — a property rather than a race.
func TestDrainOrderIsFixedAndIndependentOfArrival(t *testing.T) {
	signalHome(t)
	const pid = 4242

	// Written newest-first in reverse priority, with timestamps that
	// also disagree with the priority.
	now := time.Now().UTC()
	write := func(name signals.Name, payload any) {
		t.Helper()
		if err := signals.Write(pid, name, payload); err != nil {
			t.Fatal(err)
		}
	}
	write(signals.Stopped, signals.StoppedPayload{Timestamp: now.Add(-5 * time.Second)})
	write(signals.PromptSubmitted, signals.PromptSubmittedPayload{Timestamp: now.Add(-4 * time.Second)})
	write(signals.SwitchRequested, signals.SwitchRequestedPayload{Timestamp: now.Add(-3 * time.Second)})
	write(signals.TurnFailed, signals.TurnFailedPayload{Timestamp: now.Add(-2 * time.Second)})
	write(signals.RateLimited, signals.RateLimitedPayload{Timestamp: now.Add(-time.Second)})
	write(signals.SessionStarted, signals.SessionStartedPayload{SessionID: "s", Timestamp: now})

	got := NewEvents().Drain(pid)
	want := []provider.EventKind{
		provider.SessionStarted,
		provider.CapacityExhausted,
		provider.TurnFailed,
		provider.SwitchRequested,
		provider.PromptSubmitted,
		provider.TurnCompleted,
	}
	if len(got) != len(want) {
		t.Fatalf("drained %d observations, want %d", len(got), len(want))
	}
	for i, k := range want {
		if got[i].Kind != k {
			t.Errorf("position %d = %v, want %v", i, got[i].Kind, k)
		}
	}
}

// CLAUDEEVENTS-002: consumed at read.
//
// Acking after the supervisor has finished with them would delete a
// second write that landed in between, and the writer is a hook this
// process does not coordinate with.
func TestDrainConsumesBeforeReturning(t *testing.T) {
	signalHome(t)
	const pid = 4242

	if err := signals.Write(pid, signals.Stopped, signals.StoppedPayload{Timestamp: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if got := NewEvents().Drain(pid); len(got) != 1 {
		t.Fatalf("first drain returned %d, want 1", len(got))
	}
	if _, ok, _ := signals.Read(pid, signals.Stopped); ok {
		t.Error("the signal survived the drain that returned it")
	}
	if got := NewEvents().Drain(pid); len(got) != 0 {
		t.Errorf("second drain returned %d observations, want none", len(got))
	}
}

// A payload that will not parse is still reported, because its presence
// is a fact the supervisor acts on.
func TestDrainReportsAnUnreadablePayload(t *testing.T) {
	signalHome(t)
	const pid = 4242

	if err := os.WriteFile(signals.Path(pid, signals.Stopped), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := NewEvents().Drain(pid)
	if len(got) != 1 {
		t.Fatalf("drained %d, want the unreadable stop", len(got))
	}
	if got[0].Kind != provider.TurnCompleted {
		t.Errorf("kind = %v, want TurnCompleted", got[0].Kind)
	}
	if got[0].Decoded {
		t.Error("an unparseable payload was reported as decoded")
	}
	if got[0].Event != (provider.Event{}) {
		t.Error("an undecoded observation carries an event")
	}
}

// A quiet tick drains nothing rather than reporting zero values.
func TestDrainOnAQuietTickReturnsNothing(t *testing.T) {
	signalHome(t)
	if got := NewEvents().Drain(4242); len(got) != 0 {
		t.Errorf("drained %d observations from a quiet session", len(got))
	}
}
