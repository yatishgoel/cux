package wrapper

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/config"
	"github.com/yatishgoel/cux/internal/provider"
)

// step had no tests before #64.
//
// It is the poll loop's whole decision surface — six branches whose
// ORDER encodes three real behaviors — and it was untestable because it
// read named files from a fixed directory. The seam is what makes these
// possible, and the ordering constraints are the reason the seam returns
// a sorted slice rather than a channel.

// scriptedEvents yields one tick's worth of observations and records
// that it was asked.
type scriptedEvents struct {
	obs    []provider.Observation
	drains int
}

func (s *scriptedEvents) Drain(int) []provider.Observation {
	s.drains++
	out := s.obs
	s.obs = nil // consumed at read: a second tick sees nothing
	return out
}

func ev(t *testing.T, kind provider.EventKind, mutate func(*provider.Event)) provider.Observation {
	t.Helper()
	e, err := provider.NewEvent(provider.Claude, kind, time.Now().UTC(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(&e)
	}
	return provider.Observed(e)
}

type stepState struct {
	mu        sync.Mutex
	sessionID string
	swap      *pending
	stopped   atomic.Bool
	hadTurns  atomic.Bool
	act       *activity
	sess      *fakeSession
	out       strings.Builder
}

func runStep(t *testing.T, cfg *config.Config, obs []provider.Observation) *stepState {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	st := &stepState{act: newActivity(time.Now()), sess: &fakeSession{done: make(chan struct{})}}
	st.sess.finish()
	src := &scriptedEvents{obs: obs}
	step(4242, cfg, "", &st.mu, &st.sessionID, &st.swap, &st.stopped, &st.hadTurns, st.act, st.sess, src, &st.out)
	if src.drains != 1 {
		t.Fatalf("Drain called %d times in one tick, want 1", src.drains)
	}
	return st
}

func swapCfg() *config.Config {
	return &config.Config{AutoSwitchOnRateLimit: true, RetryOnAPIError: true}
}

// ORDER-001: a rate limit arriving with a turn failure wins.
//
// A capacity cap needs a different account; a retry would go straight
// back into the wall. The two signals can be written milliseconds apart
// in either order and this must not depend on which.
func TestRateLimitOutranksTurnFailure(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "cap reached" }),
		ev(t, provider.TurnFailed, func(e *provider.Event) { e.Detail = "api blew up" }),
	})
	if st.swap == nil {
		t.Fatal("nothing was decided")
	}
	if st.swap.retryOnly {
		t.Error("the turn failure won: a retry cannot help an exhausted account")
	}
	if st.swap.reason != "cap reached" {
		t.Errorf("reason = %q, want the rate limit's", st.swap.reason)
	}
}

// ORDER-002: a turn failure beats an explicit /switch.
//
// The turn is already dead, and the retry preserves the session the
// switch would restart.
func TestTurnFailureOutranksSwitchRequest(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		ev(t, provider.TurnFailed, func(e *provider.Event) { e.Detail = "api blew up" }),
		ev(t, provider.SwitchRequested, func(e *provider.Event) { e.Target = "b@x.test" }),
	})
	if st.swap == nil {
		t.Fatal("nothing was decided")
	}
	if !st.swap.retryOnly {
		t.Errorf("the switch won: swap = %+v", st.swap)
	}
	if st.swap.explicitTarget != "" {
		t.Errorf("the switch's target leaked into the retry: %q", st.swap.explicitTarget)
	}
}

// ORDER-003: a prompt arriving with a stop leaves the turn closed.
//
// The stop is read after the prompt that opened it. Resolved the other
// way, the session would look busy forever and never migrate while idle.
func TestPromptThenStopLeavesTheTurnClosed(t *testing.T) {
	st := runStep(t, &config.Config{}, []provider.Observation{
		ev(t, provider.PromptSubmitted, func(e *provider.Event) { e.Dispatched = true }),
		ev(t, provider.TurnCompleted, nil),
	})
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.act.turnInFlight {
		t.Error("the turn is still in flight; the prompt was resolved after the stop")
	}
	if !st.hadTurns.Load() {
		t.Error("a completed turn was not recorded")
	}
}

// The fix that makes drain-up-front safe: a stop arriving in the same
// tick as a rate limit still records that a turn happened.
//
// The rate-limit branch requests a stop and returns, so the stop's own
// branch never runs. Before #64 the stop signal survived to the next
// tick; drained up front it would simply be lost — and hadTurns is what
// makes the session resumable, so losing it discards the user's
// conversation on exactly the swap that was meant to preserve it.
func TestATurnIsRecordedEvenWhenAnEarlierBranchStopsTheSession(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "cap reached" }),
		ev(t, provider.TurnCompleted, nil),
	})
	if st.swap == nil || st.swap.reason != "cap reached" {
		t.Fatalf("the rate limit did not win: %+v", st.swap)
	}
	if !st.hadTurns.Load() {
		t.Fatal("the completed turn was dropped, so the session would relaunch fresh")
	}
}

// Presence and payload are different facts. An unreadable rate limit
// still swaps, with the default reason.
func TestAnUnreadableRateLimitStillSwaps(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		provider.Unreadable(provider.CapacityExhausted),
	})
	if st.swap == nil {
		t.Fatal("an unreadable rate limit was ignored")
	}
	if st.swap.reason != "rate-limit error from API" {
		t.Errorf("reason = %q, want the default", st.swap.reason)
	}
}

// And an unreadable stop still proves a turn happened.
func TestAnUnreadableStopStillRecordsTheTurn(t *testing.T) {
	st := runStep(t, &config.Config{}, []provider.Observation{
		provider.Unreadable(provider.TurnCompleted),
	})
	if !st.hadTurns.Load() {
		t.Fatal("a corrupt stop payload erased the fact that a turn happened")
	}
}

// The session id is LEARNED from the payload. It is the one thing the
// supervisor does not already know when it reads these.
func TestTheSessionIDComesFromThePayload(t *testing.T) {
	for _, kind := range []provider.EventKind{provider.SessionStarted, provider.TurnCompleted} {
		st := runStep(t, &config.Config{}, []provider.Observation{
			ev(t, kind, func(e *provider.Event) {
				e.Session = provider.SessionRef{Provider: provider.Claude, ID: "sid-from-hook"}
			}),
		})
		st.mu.Lock()
		got := st.sessionID
		st.mu.Unlock()
		if got != "sid-from-hook" {
			t.Errorf("%v: session id = %q, want the payload's", kind, got)
		}
	}
}

// A switch request carries the prompt cux took away, and that prompt is
// what distinguishes an intercepted swap from a user-typed one.
func TestASwitchRequestCarriesTheInterceptedPrompt(t *testing.T) {
	st := runStep(t, &config.Config{}, []provider.Observation{
		ev(t, provider.SwitchRequested, func(e *provider.Event) {
			e.Target = "b@x.test"
			e.ResumePrompt = "finish the migration"
		}),
	})
	if st.swap == nil {
		t.Fatal("no swap")
	}
	if st.swap.resumeMessage != "finish the migration" {
		t.Errorf("resumeMessage = %q; the user's prompt was dropped", st.swap.resumeMessage)
	}
	if st.swap.reason != "prompt intercepted before threshold swap" {
		t.Errorf("reason = %q, want the intercepted-prompt reason", st.swap.reason)
	}
	if st.swap.explicitTarget != "b@x.test" {
		t.Errorf("target = %q", st.swap.explicitTarget)
	}
}

// A disabled branch still consumes, so a stale signal cannot fire later
// when the user re-enables the setting.
func TestADisabledBranchStillConsumesAndSaysSo(t *testing.T) {
	st := runStep(t, &config.Config{AutoSwitchOnRateLimit: false}, []provider.Observation{
		ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "cap" }),
	})
	if st.swap != nil {
		t.Errorf("swapped with auto_switch_on_rate_limit off: %+v", st.swap)
	}
	if !strings.Contains(st.out.String(), "auto_switch_on_rate_limit is off") {
		t.Errorf("said nothing to the user: %q", st.out.String())
	}
}

// Exactly one stop request per launch, however many branches would ask.
func TestOnlyOneStopIsRequestedPerLaunch(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		ev(t, provider.CapacityExhausted, nil),
		ev(t, provider.SwitchRequested, nil),
	})
	// Give the detached Stop goroutines a moment to land.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && st.sess.stops.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := st.sess.stops.Load(); got != 1 {
		t.Errorf("Stop called %d times, want exactly 1", got)
	}
}

var _ = io.Discard

// Priority is cux's, and a source cannot change it.
//
// The same observations delivered in every possible order produce the
// same decision, because step's branch order is what resolves them. This
// is the test that would have caught the claim the first version of the
// seam's doc made — that the source decided priority — which was false
// the moment index() collapsed the slice into a map, and which would
// have had a second implementer writing an ordering table that does
// nothing.
func TestDrainOrderDoesNotChangeTheDecision(t *testing.T) {
	build := func(t *testing.T) []provider.Observation {
		return []provider.Observation{
			ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "cap reached" }),
			ev(t, provider.TurnFailed, func(e *provider.Event) { e.Detail = "api blew up" }),
			ev(t, provider.SwitchRequested, func(e *provider.Event) { e.Target = "b@x.test" }),
		}
	}
	// Every permutation of three, written out rather than generated so
	// the cases are readable in a failure.
	orders := [][]int{
		{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0},
	}
	for _, order := range orders {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			all := build(t)
			shuffled := make([]provider.Observation, 0, len(order))
			for _, i := range order {
				shuffled = append(shuffled, all[i])
			}
			st := runStep(t, swapCfg(), shuffled)
			if st.swap == nil {
				t.Fatal("nothing was decided")
			}
			// The rate limit wins whatever order they arrive in.
			if st.swap.retryOnly || st.swap.reason != "cap reached" {
				t.Errorf("order %v changed the decision: %+v", order, st.swap)
			}
			if st.swap.explicitTarget != "" {
				t.Errorf("order %v let the switch target through: %q", order, st.swap.explicitTarget)
			}
		})
	}
}

// And the one thing slice order DOES decide: which of two same-kind
// observations survives the collapse.
//
// Unreachable through Claude, whose transport is one file per kind — a
// second hook write overwrites the first. Pinned anyway, because it is
// the rule a queued transport will meet on its first busy tick, and
// because the loss is silent.
func TestTheFirstOfTwoSameKindObservationsWins(t *testing.T) {
	st := runStep(t, swapCfg(), []provider.Observation{
		ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "first" }),
		ev(t, provider.CapacityExhausted, func(e *provider.Event) { e.Detail = "second" }),
	})
	if st.swap == nil {
		t.Fatal("nothing was decided")
	}
	if st.swap.reason != "first" {
		t.Errorf("reason = %q, want the first observation's", st.swap.reason)
	}
}
