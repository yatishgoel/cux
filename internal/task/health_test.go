package task

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

func reality(now time.Time, complete bool, live ...LiveSession) Reality {
	m := map[provider.SessionRef]LiveSession{}
	for _, l := range live {
		m[l.Session] = l
	}
	return Reality{Sessions: m, Complete: complete, Now: now}
}

func heldTask(sessionID string, lease time.Time) Task {
	return Task{
		ID: "t-1", Title: "x", State: StateRunning,
		Owner: Owner{Session: sess(provider.Codex, sessionID), LeaseUntil: lease},
	}
}

// §7. The single most important rule in this file.
func TestAnOwnerWaitingForAPersonIsStillTheOwner(t *testing.T) {
	now := time.Now()
	// Lease long expired, and no model progress for an hour.
	tk := heldTask("x1", now.Add(-time.Hour))
	r := reality(now, true, LiveSession{
		Session: sess(provider.Codex, "x1"), AwaitingHuman: true,
		LastProgress: now.Add(-time.Hour),
	})
	got := tk.OwnerHealth(r)
	if got != OwnerAwaitingHuman {
		t.Fatalf("health = %s, want awaiting-human", got)
	}
	if got.Stale() {
		t.Error("a session waiting for the user is reported as stale; " +
			"its task would be offered to another agent while a person is mid-answer")
	}
	if !got.Live() {
		t.Error("a session waiting for the user is not reported as live")
	}
	if s := Reconcile([]Task{tk}, r); len(s) != 0 {
		t.Errorf("Reconcile flagged a task whose owner is waiting for the user: %+v", s)
	}
}

// §43: a clock jump must not create a second owner.
func TestALiveSessionIsHealthyEvenWithAnExpiredLease(t *testing.T) {
	now := time.Now()
	tk := heldTask("x1", now.Add(-24*time.Hour)) // as if the clock jumped a day
	r := reality(now, true, LiveSession{Session: sess(provider.Codex, "x1"), LastProgress: now})
	if got := tk.OwnerHealth(r); got != OwnerHealthy {
		t.Errorf("health = %s; an expired lease outranked the session actually being there, "+
			"which is how a clock jump hands live work to somebody else", got)
	}
}

func TestAnAbsentOwnerIsLostOnlyWhenTheViewIsComplete(t *testing.T) {
	now := time.Now()
	tk := heldTask("x1", now.Add(-time.Hour))

	// Complete view, absent, lease expired: lost.
	if got := tk.OwnerHealth(reality(now, true)); got != OwnerLost {
		t.Errorf("health = %s, want lost", got)
	}
	// Incomplete view: cux cannot see, and says so.
	if got := tk.OwnerHealth(reality(now, false)); got != OwnerUnknown {
		t.Errorf("health = %s; an incomplete view reported a definite loss", got)
	}
	// Complete view but the lease is still good: not yet.
	fresh := heldTask("x1", now.Add(time.Hour))
	if got := fresh.OwnerHealth(reality(now, true)); got != OwnerUnknown {
		t.Errorf("health = %s; a session that vanished a second ago was declared lost "+
			"before its lease even expired", got)
	}
}

// The zero value must be the conservative one.
func TestAnUninitialisedRealityNeverDeclaresALoss(t *testing.T) {
	tk := heldTask("x1", time.Now().Add(-time.Hour))
	if got := tk.OwnerHealth(Reality{}); got == OwnerLost {
		t.Error("a zero Reality reported an owner as lost. The zero value must mean " +
			"'I know nothing', or every caller that forgets to populate it evicts " +
			"every live session.")
	}
}

// §41: detecting is not deciding.
func TestReclaimRefusesAnythingButALostOwner(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	me := sess(provider.Claude, "c1")
	held, _ := s.Claim(created.ID, created.Version, Owner{Session: me})

	for _, h := range []Health{OwnerHealthy, OwnerAwaitingHuman, OwnerUnknown} {
		_, err := s.Reclaim(created.ID, held.Version, h, owner(provider.Codex, "x1"))
		if err == nil {
			t.Errorf("a task was reclaimed from an owner reported as %q", h)
		}
	}
	got, err := s.Reclaim(created.ID, held.Version, OwnerLost, owner(provider.Codex, "x1"))
	if err != nil {
		t.Fatalf("a lost owner could not be displaced: %v", err)
	}
	if got.Owner.Session.ID != "x1" {
		t.Errorf("owner = %v", got.Owner.Session)
	}
	// The displacement is in the record, naming who was displaced.
	var found bool
	for _, e := range got.Events {
		if e.Kind == EventTransferred && strings.Contains(e.Note, "c1") {
			found = true
		}
	}
	if !found {
		t.Errorf("nothing records who was displaced: %+v", got.Events)
	}
}

func TestClaimDoesNotSilentlyEvict(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	held, _ := s.Claim(created.ID, created.Version, owner(provider.Claude, "c1"))
	// Even with the owner long gone, plain Claim must refuse.
	_, err := s.Claim(created.ID, held.Version, owner(provider.Codex, "x1"))
	if !errors.Is(err, ErrOwned) {
		t.Errorf("Claim took an owned task: %v. A caller reaching for Claim wants a "+
			"free task; letting it evict would make every claim a potential eviction.", err)
	}
}

func TestMarkLostIsRecordedOncePerLoss(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	held, _ := s.Claim(created.ID, created.Version, owner(provider.Claude, "c1"))
	_ = held
	for i := 0; i < 5; i++ {
		if _, err := s.MarkLost(created.ID, "not in the registry"); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Get(created.ID)
	n := 0
	for _, e := range got.Events {
		if e.Kind == EventOwnerLost {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d owner-lost events from five polls; a coordinator checking every "+
			"ten seconds would push the real history out of a bounded log", n)
	}
	// And it did not release the task.
	if !got.Owner.Held() || got.State != StateClaimed {
		t.Errorf("MarkLost changed ownership: %s / %v", got.State, got.Owner.Held())
	}
}

func TestAnUnownedTaskHasNoOwnerHealth(t *testing.T) {
	tk := Task{ID: "t-1", Title: "x", State: StateReady}
	if got := tk.OwnerHealth(reality(time.Now(), true)); got != OwnerUnknown {
		t.Errorf("health = %s for an unowned task", got)
	}
	if s := Reconcile([]Task{tk}, reality(time.Now(), true)); len(s) != 0 {
		t.Error("Reconcile flagged an unowned task as a stale claim")
	}
}
