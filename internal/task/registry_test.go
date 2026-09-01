package task

import (
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/registry"
)

func entry(p provider.ID, sessionID string, live *registry.Live) registry.Entry {
	return registry.Entry{
		PID: 1234, Provider: p, SessionID: sessionID,
		State: "running", UpdatedAt: time.Now(), Live: live,
	}
}

func TestRegistryLivenessBecomesNeutralOwnerHealth(t *testing.T) {
	r := RealityFromRegistry([]registry.Entry{
		entry(provider.Claude, "c1", nil),
		entry(provider.Codex, "x1", &registry.Live{TurnPhase: "inProgress", AwaitingHuman: false}),
		entry(provider.Codex, "x2", &registry.Live{AwaitingHuman: true, HumanReason: "waitingOnApproval"}),
	})
	if !r.Complete {
		t.Error("the machine-local registry reported an incomplete view of its own machine")
	}
	if len(r.Sessions) != 3 {
		t.Fatalf("%d sessions", len(r.Sessions))
	}

	held := func(p provider.ID, id string) Task {
		return Task{ID: "t", Title: "x", State: StateRunning,
			Owner: Owner{Session: sess(p, id), LeaseUntil: time.Now().Add(-time.Hour)}}
	}
	if got := held(provider.Claude, "c1").OwnerHealth(r); got != OwnerHealthy {
		t.Errorf("claude health = %s", got)
	}
	if got := held(provider.Codex, "x2").OwnerHealth(r); got != OwnerAwaitingHuman {
		t.Errorf("a session waiting on approval reported %s", got)
	}
	if got := held(provider.Codex, "gone").OwnerHealth(r); got != OwnerLost {
		t.Errorf("an absent session reported %s", got)
	}
}

// A bare id is not an identity.
func TestASessionWithNoProviderIsNotMatchable(t *testing.T) {
	r := RealityFromRegistry([]registry.Entry{
		{PID: 1, SessionID: "ambiguous", State: "running"},    // no provider
		{PID: 2, Provider: provider.Claude, State: "running"}, // no id
	})
	if len(r.Sessions) != 0 {
		t.Errorf("%d sessions were keyed from incomplete identities; two providers mint "+
			"ids independently and nothing stops them colliding", len(r.Sessions))
	}
}

func TestASessionIdMayComeFromTheLiveBlock(t *testing.T) {
	r := RealityFromRegistry([]registry.Entry{
		{PID: 1, Provider: provider.Codex, State: "running",
			Live: &registry.Live{Session: "thread-9"}},
	})
	if _, ok := r.Sessions[sess(provider.Codex, "thread-9")]; !ok {
		t.Errorf("a supervisor that publishes its session only in Live was not seen: %+v", r.Sessions)
	}
}

// §40: show it, do not attach it.
func TestARunningSessionWithNoTaskIsReportedNotAdopted(t *testing.T) {
	r := RealityFromRegistry([]registry.Entry{
		entry(provider.Claude, "c1", nil),
		entry(provider.Codex, "x1", nil),
	})
	tasks := []Task{{
		ID: "t-1", Title: "owned", State: StateRunning,
		Owner: Owner{Session: sess(provider.Claude, "c1")},
	}, {
		ID: "t-2", Title: "ready and unowned", State: StateReady,
	}}

	loose := UnassignedSessions(tasks, r)
	if len(loose) != 1 {
		t.Fatalf("%d unassigned sessions, want 1: %+v", len(loose), loose)
	}
	if loose[0].Session.ID != "x1" {
		t.Errorf("the wrong session was reported loose: %v", loose[0].Session)
	}
	// And nothing attached it to the ready task.
	for _, tk := range tasks {
		if tk.Owner.Session.ID == "x1" {
			t.Error("a loose session was attached to the nearest task; cux has no way " +
				"to know what an ad-hoc session is doing")
		}
	}
}

func TestAWatchdogClassificationDoesNotEvict(t *testing.T) {
	r := RealityFromRegistry([]registry.Entry{
		entry(provider.Codex, "x1", &registry.Live{Health: "suspected-stall",
			HealthReason: "no progress for 12m"}),
	})
	tk := Task{ID: "t", Title: "x", State: StateRunning,
		Owner: Owner{Session: sess(provider.Codex, "x1"), LeaseUntil: time.Now().Add(-time.Hour)}}
	if got := tk.OwnerHealth(r); got.Stale() {
		t.Errorf("a watchdog classification evicted a session that is demonstrably "+
			"still there: health = %s", got)
	}
	if !r.Sessions[sess(provider.Codex, "x1")].Unhealthy {
		t.Error("the classification was not carried across for a human to see")
	}
}
