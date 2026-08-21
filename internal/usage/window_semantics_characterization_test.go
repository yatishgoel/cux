package usage

import (
	"testing"
	"time"
)

// Characterization tests for the two window-semantics facts that
// usage_test.go does not pin, and that a named-window generalisation
// (Phase 4) would most easily get wrong.

// USAGE-001: the threshold comparison is `>=`, not `>`. A reading sitting
// exactly ON the configured threshold fires.
func TestThresholdComparisonIsInclusive(t *testing.T) {
	th := Thresholds{FiveHour: 90, SevenDay: 95}

	exactly5h := AccountUsage{FiveHour: &Window{Utilization: 90}}
	if over, _ := IsOverThreshold(exactly5h, th); !over {
		t.Error("5h exactly at the threshold should be over (>= semantics)")
	}

	justUnder5h := AccountUsage{FiveHour: &Window{Utilization: 89.9}}
	if over, why := IsOverThreshold(justUnder5h, th); over {
		t.Errorf("5h just under the threshold fired: %s", why)
	}

	exactly7d := AccountUsage{SevenDay: &Window{Utilization: 95}}
	if over, _ := IsOverThreshold(exactly7d, th); !over {
		t.Error("7d exactly at the threshold should be over (>= semantics)")
	}
}

// USAGE-002: the 7-day window is evaluated BEFORE the 5-hour window, so
// when both are over their thresholds the reported reason names 7d.
// Surfaced to users in swap narration and history.
func TestSevenDayReasonWinsWhenBothWindowsAreOver(t *testing.T) {
	th := Thresholds{FiveHour: 50, SevenDay: 50}
	both := AccountUsage{
		FiveHour: &Window{Utilization: 99},
		SevenDay: &Window{Utilization: 60},
	}

	over, why := IsOverThreshold(both, th)
	if !over {
		t.Fatal("expected over-threshold")
	}
	if !contains(why, "7d") {
		t.Fatalf("reason = %q, want it to name the 7d window", why)
	}
}

// USAGE-003: the hard-limit rule outranks the configured threshold AND
// the window ordering — a 5h window at 100 fires even when thresholds
// are set to the reactive-only value of 100.
func TestHardLimitOutranksReactiveOnlyThresholds(t *testing.T) {
	reactiveOnly := Thresholds{FiveHour: 100, SevenDay: 100}

	at100 := AccountUsage{FiveHour: &Window{Utilization: 100}}
	over, why := IsOverThreshold(at100, reactiveOnly)
	if !over {
		t.Fatal("a window at 100% must fire even under reactive-only thresholds")
	}
	if !contains(why, "hard limit") {
		t.Fatalf("reason = %q, want it to say hard limit", why)
	}

	at99 := AccountUsage{FiveHour: &Window{Utilization: 99}}
	if over, why := IsOverThreshold(at99, reactiveOnly); over {
		t.Errorf("99%% under reactive-only thresholds fired: %s", why)
	}
}

// USAGE-004: model-specific windows do NOT participate in the threshold
// decision. An account whose Opus or Sonnet window is fully exhausted is
// still "under threshold" as far as IsOverThreshold is concerned.
//
// This is deliberate — a user's thresholds express intent about
// account-wide budget, not per-model sub-limits — and the preference is
// instead expressed in strategy.modelCapped, which DEPRIORITISES rather
// than disqualifies. Pinned here because a naive "iterate all named
// windows" generalisation would silently change swap behavior.
func TestModelWindowsDoNotDriveThresholdDecisions(t *testing.T) {
	th := Thresholds{FiveHour: 90, SevenDay: 90}

	modelExhausted := AccountUsage{
		FiveHour:       &Window{Utilization: 10},
		SevenDay:       &Window{Utilization: 20},
		SevenDayOpus:   &Window{Utilization: 100},
		SevenDaySonnet: &Window{Utilization: 100},
	}

	if over, why := IsOverThreshold(modelExhausted, th); over {
		t.Fatalf("model windows drove a threshold decision (%s); "+
			"see docs/behavior-inventory.md (USAGE-004)", why)
	}
}

// USAGE-005: a future reset stamp leaves a window intact, and Settled
// never invents data for a window that was already nil.
func TestSettledLeavesFutureWindowsAndNilWindowsAlone(t *testing.T) {
	now := time.Now()
	future := now.Add(3 * time.Hour)

	u := AccountUsage{
		FiveHour: &Window{Utilization: 77, ResetsAt: &future},
		// SevenDay deliberately nil.
		PolledAt: now,
	}

	got := u.Settled(now)
	if got.FiveHour == nil || got.FiveHour.Utilization != 77 {
		t.Error("a window resetting in the future must survive Settled")
	}
	if got.SevenDay != nil {
		t.Error("Settled invented a window that was nil")
	}
}

// USAGE-006: Settled is a value transform — it must not mutate the
// receiver, because callers render the raw reading and decide on the
// settled one.
func TestSettledDoesNotMutateTheReceiver(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)

	u := AccountUsage{
		FiveHour: &Window{Utilization: 100, ResetsAt: &past},
		PolledAt: now,
	}

	_ = u.Settled(now)

	if u.FiveHour == nil {
		t.Fatal("Settled mutated the receiver; the original reading was cleared")
	}
	if u.FiveHour.Utilization != 100 {
		t.Fatalf("receiver utilization = %v, want 100 untouched", u.FiveHour.Utilization)
	}
}

// USAGE-007: an entry that was never polled has an UNKNOWN age, not an
// age of zero, and is therefore not "stale". The distinction is what
// stops a pre-polled_at cache file from disabling the whole pool.
func TestNeverPolledIsUnknownNotStale(t *testing.T) {
	now := time.Now()
	never := AccountUsage{FiveHour: &Window{Utilization: 50}}

	if _, ok := never.Age(now); ok {
		t.Error("an unpolled entry reported a knowable age")
	}
	if never.StaleReading(now) {
		t.Error("an unpolled entry must not read as stale")
	}

	old := AccountUsage{
		FiveHour: &Window{Utilization: 50},
		PolledAt: now.Add(-StaleAfter - time.Minute),
	}
	if !old.StaleReading(now) {
		t.Error("an entry older than StaleAfter must read as stale")
	}

	// Exactly at the boundary is stale (>= semantics).
	boundary := AccountUsage{
		FiveHour: &Window{Utilization: 50},
		PolledAt: now.Add(-StaleAfter),
	}
	if !boundary.StaleReading(now) {
		t.Error("an entry exactly at StaleAfter must read as stale (>= semantics)")
	}
}
