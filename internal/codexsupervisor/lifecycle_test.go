package codexsupervisor

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexlive"
	"github.com/yatishgoel/cux/internal/registry"
)

// The real-binary lifecycle, against an EMPTY home.
//
// The store says the slot is active, which in this test is cux's own
// fixture store lying to itself on purpose: the point is the
// supervisor's lifecycle, and an empty home means there is no
// credential, nothing to spend and nothing to lose. No turn is sent.
func realBinary(t *testing.T) string {
	t.Helper()
	p := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if p == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	return p
}

func TestASupervisorPublishesAndThenLeavesNoStaleEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	exe := realBinary(t)
	isolate(t)
	addSlot(t, 1, activeCustody())

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	sup, err := Start(ctx, Options{Slot: 1, Exe: exe, PublishEvery: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The runtime publishes itself. `cux sessions` reads exactly this.
	deadline := time.Now().Add(20 * time.Second)
	var seen registry.Entry
	for time.Now().Before(deadline) {
		for _, e := range registry.List() {
			if e.Live != nil && e.Live.Slot == 1 {
				seen = e
			}
		}
		if seen.Live != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if seen.Live == nil {
		t.Fatal("the supervisor published nothing the session list can see")
	}
	if seen.Live.Account != "acct-1" || seen.Provider != "codex" {
		t.Errorf("the published entry names the wrong thing: %+v", seen.Live)
	}
	if seen.State != registry.StateRunning {
		t.Errorf("state = %q while running", seen.State)
	}
	// Nothing content-shaped reached the registry.
	rendered := seen.Detail + seen.Live.HealthReason + seen.Live.HumanReason
	for _, forbidden := range []string{"prompt", "assistant", "reasoning"} {
		if strings.Contains(strings.ToLower(rendered), forbidden) {
			t.Errorf("the registry entry carries %q: %s", forbidden, rendered)
		}
	}

	if err := sup.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	// And afterwards there is no entry claiming a live runtime. A
	// registry that still says running after the process ended is worse
	// than no entry, because a reader believes it.
	for _, e := range registry.List() {
		if e.Live != nil && e.Live.Slot == 1 && e.State == registry.StateRunning {
			t.Errorf("a stale running entry survived Stop: %+v", e)
		}
	}
}

// A dead runtime is never published as running.
//
// The mapping, tested directly, because reaching it through a real
// process death is a race and this is the property that matters: what
// a reader is told.
func TestADeadRuntimeIsNotPublishedAsRunning(t *testing.T) {
	for _, tc := range []struct {
		health codexlive.Health
		want   string
	}{
		{codexlive.RuntimeExited, "ended"},
		{codexlive.TransportLost, "ended"},
		{codexlive.Healthy, registry.StateRunning},
		{codexlive.AwaitingHuman, registry.StateRunning},
		// A suspected stall is cux still running and unsure. It is NOT
		// an ended state: the classification travels in Live.Health
		// where a reader can see it is a judgement, and the registry
		// state stays what cux is actually doing.
		{codexlive.SuspectedStall, registry.StateRunning},
		{codexlive.TerminalError, registry.StateRunning},
	} {
		if got := registryState(tc.health); got != tc.want {
			t.Errorf("%s published as %q, want %q", tc.health, got, tc.want)
		}
	}
}
