package wrapper

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"errors"
	"github.com/yatishgoel/cux/internal/config"
	"github.com/yatishgoel/cux/internal/history"
	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/usage"
)

// Tests for drain-mode 5-hour recovery.
//
// This is the one Phase 2 change that ADDS behavior rather than
// correcting it, so the tests are weighted toward the guards — the cases
// where cux must decide to do nothing — rather than the happy path.

// rebalanceFixture stands up a two-account drain pool with b@x.test live
// (the temp account) and a@x.test as the recovered priority.
func rebalanceFixture(t *testing.T, priorityFive float64) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CUX_CREDS_BACKEND", "file")
	t.Setenv("CUX_CONFIG_FILE", filepath.Join(t.TempDir(), "config.json"))

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// b@x.test is live: the session was moved here earlier.
	if err := os.WriteFile(filepath.Join(claudeDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"emailAddress":"b@x.test","accountUuid":"u2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// RefreshAll runs inside the evaluator; make it fail so the seeded
	// cache survives and the test stays hermetic.
	usageRefreshFails(t)

	state := &store.State{
		ActiveSlot: 2,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}
	fresh := func(five, seven float64) usage.AccountUsage {
		u := accountUsage(five, seven)
		u.PolledAt = time.Now().UTC()
		return u
	}
	if err := usage.SaveCache(usage.Cache{
		"a@x.test": fresh(priorityFive, 20), // priority: recovered when low
		"b@x.test": fresh(30, 40),           // temp seat, plenty of room
	}); err != nil {
		t.Fatal(err)
	}
	if err := history.Clear(); err != nil {
		t.Fatal(err)
	}
}

func drainCfg(order ...string) *config.Config {
	c := config.Defaults()
	c.AutoRebalance = true
	c.Strategy.Kind = "drain"
	c.Strategy.Order = order
	return &c
}

// REBAL-001: the happy path. The priority account has recovered, so a
// recovery is proposed with the rebalance trigger and an explicit target.
func TestRebalanceReturnsToARecoveredPriorityAccount(t *testing.T) {
	rebalanceFixture(t, 5) // a@x.test recovered

	p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), "")
	if p == nil {
		t.Fatal("no recovery proposed when the priority account is healthy")
	}
	if p.trigger != history.TriggerRebalance {
		t.Errorf("trigger = %q, want %q", p.trigger, history.TriggerRebalance)
	}
	if p.explicitTarget == "" {
		t.Error("explicitTarget is empty; a recovery must name its destination")
	}
	if p.reason == "" {
		t.Error("reason is empty")
	}
}

// REBAL-003: off unless opted in. This is the guard that keeps a
// stabilization release from moving sessions nobody asked it to move.
func TestRebalanceIsOffByDefault(t *testing.T) {
	rebalanceFixture(t, 5)

	def := config.Defaults()
	if def.AutoRebalance {
		t.Fatal("auto_rebalance defaults to true; it must default to false")
	}

	c := drainCfg("a@x.test", "b@x.test")
	c.AutoRebalance = false
	if p := evaluateRebalanceSwap(c, ""); p != nil {
		t.Fatalf("recovery proposed while disabled: %+v", p)
	}
}

// REBAL-004: drain only. Balanced and manual strategies never recover.
func TestRebalanceOnlyAppliesToDrainStrategy(t *testing.T) {
	for _, kind := range []string{"balanced", "manual"} {
		t.Run(kind, func(t *testing.T) {
			rebalanceFixture(t, 5)
			c := drainCfg("a@x.test", "b@x.test")
			c.Strategy.Kind = kind
			if p := evaluateRebalanceSwap(c, ""); p != nil {
				t.Fatalf("%s strategy proposed a recovery: %+v", kind, p)
			}
		})
	}
}

// REBAL-005: a manual switch is the user overriding cux. Never hop away
// from a seat they chose — via the in-session target or the cross-wrapper
// guard in state.json.
func TestRebalanceRespectsAManualSwitch(t *testing.T) {
	t.Run("in-session manual target", func(t *testing.T) {
		rebalanceFixture(t, 5)
		if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), "b@x.test"); p != nil {
			t.Fatalf("recovery proposed despite a manual target: %+v", p)
		}
	})

	t.Run("cross-wrapper manual guard", func(t *testing.T) {
		rebalanceFixture(t, 5)
		if err := store.Mutate(func(st *store.State) error {
			st.ManualSwitchEmail = "b@x.test"
			st.ManualSwitchAt = time.Now().UTC()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p != nil {
			t.Fatalf("recovery proposed despite a manual switch in state: %+v", p)
		}
	})
}

// REBAL-006: anti-flap. A recovery inside the cooldown is refused, and the
// cooldown is read from history so it survives the relaunch a recovery
// causes and is shared between concurrent sessions.
func TestRebalanceDoesNotFlapWithinTheCooldown(t *testing.T) {
	rebalanceFixture(t, 5)

	if err := history.Append(history.Entry{
		Timestamp: time.Now().UTC().Add(-1 * time.Minute),
		From:      "a@x.test", To: "b@x.test",
		Trigger: history.TriggerRebalance,
	}); err != nil {
		t.Fatal(err)
	}
	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p != nil {
		t.Fatalf("recovery proposed %v after the last one: %+v", time.Minute, p)
	}

	// Past the cooldown it is allowed again.
	if err := history.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := history.Append(history.Entry{
		Timestamp: time.Now().UTC().Add(-rebalanceCooldown - time.Minute),
		From:      "a@x.test", To: "b@x.test",
		Trigger: history.TriggerRebalance,
	}); err != nil {
		t.Fatal(err)
	}
	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p == nil {
		t.Fatal("recovery refused after the cooldown elapsed")
	}
}

// REBAL-007: other swap triggers do not start the cooldown. A threshold
// or rate-limit swap is not a recovery and must not suppress one.
func TestRebalanceCooldownOnlyCountsRebalances(t *testing.T) {
	rebalanceFixture(t, 5)

	for _, trig := range []history.Trigger{history.TriggerThreshold, history.TriggerRateLimit, history.TriggerManual} {
		if err := history.Append(history.Entry{
			Timestamp: time.Now().UTC().Add(-time.Second),
			From:      "a@x.test", To: "b@x.test", Trigger: trig,
		}); err != nil {
			t.Fatal(err)
		}
	}

	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p == nil {
		t.Fatal("a non-rebalance swap suppressed a recovery")
	}
}

// REBAL-008: a priority account that has NOT recovered produces nothing.
func TestRebalanceDoesNothingWhenPriorityIsStillExhausted(t *testing.T) {
	rebalanceFixture(t, 100) // a@x.test still at its hard limit

	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p != nil {
		t.Fatalf("recovery proposed onto an exhausted account: %+v", p)
	}
}

// REBAL-009: a stale reading cannot justify a recovery. The entire claim
// is that another account recovered; a reading too old to support that
// must not cost a process restart (issue #39).
func TestRebalanceRefusesAStaleReading(t *testing.T) {
	rebalanceFixture(t, 5)

	stale := func(five, seven float64) usage.AccountUsage {
		u := accountUsage(five, seven)
		u.PolledAt = time.Now().UTC().Add(-usage.StaleAfter - time.Hour)
		return u
	}
	if err := usage.SaveCache(usage.Cache{
		"a@x.test": stale(5, 20),
		"b@x.test": stale(30, 40),
	}); err != nil {
		t.Fatal(err)
	}

	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p != nil {
		t.Fatalf("recovery proposed on a stale reading: %+v", p)
	}
}

// REBAL-010: the recovery is scoped to the project's seat pool. An
// account outside the project must never be a destination.
func TestRebalanceRespectsTheProjectPool(t *testing.T) {
	rebalanceFixture(t, 5)

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// Bind this directory to a project holding only the live seat.
	if err := store.Mutate(func(st *store.State) error {
		if err := st.AddProject("solo", cwd); err != nil {
			return err
		}
		return st.AssignProjectSlot("solo", 2)
	}); err != nil {
		t.Fatal(err)
	}

	if p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), ""); p != nil {
		t.Fatalf("recovery proposed to a seat outside the project pool: %+v", p)
	}
}

// REBAL-002: ShouldRebalance is reachable from production.
//
// Replaces the Phase 1 dead-code guards, which asserted the opposite:
// that nothing called it and TriggerRebalance was never emitted. Both
// were true until #15 and are the reason the documented feature did not
// exist. Keeping an assertion here means a future refactor that
// disconnects it again fails loudly rather than silently returning cux to
// advertising behavior it does not have.
func TestRebalanceIsWiredIntoProduction(t *testing.T) {
	rebalanceFixture(t, 5)

	p := evaluateRebalanceSwap(drainCfg("a@x.test", "b@x.test"), "")
	if p == nil {
		t.Fatal("evaluateRebalanceSwap produced nothing; ShouldRebalance may be disconnected again")
	}
	if p.trigger != history.TriggerRebalance {
		t.Fatalf("trigger = %q; TriggerRebalance is no longer emitted", p.trigger)
	}
}

// usageRefreshFails installs a usage source that always errors, so a
// test that only needs "the refresh did not succeed" says so directly.
//
// These call sites used to point CUX_USAGE_ENDPOINT at a dead httptest
// server. That worked because internal/usage owned the HTTP client;
// since #63 the endpoint belongs to internal/providers/claude, which an
// orchestrator's tests have no business importing. A source that refuses
// is what those tests actually wanted — it cannot accidentally succeed,
// and it does not depend on an env var this package no longer owns.
func usageRefreshFails(t *testing.T) {
	t.Helper()
	prev := monitor.InstalledUsageSource(provider.Claude)
	monitor.SetUsageSource(provider.Claude, refusingUsageSource{})
	t.Cleanup(func() { monitor.SetUsageSource(provider.Claude, prev) })
}

type refusingUsageSource struct{}

func (refusingUsageSource) Poll(provider.UsageRequest) (provider.UsageSnapshot, error) {
	return provider.UsageSnapshot{}, errors.New("usage endpoint unavailable in test")
}
