package usage

import (
	"testing"
	"time"

	"github.com/inulute/cux/internal/provider"
)

func ref() provider.AccountRef {
	return provider.AccountRef{Provider: provider.Claude, AccountID: "u1", WorkspaceID: "o1", Email: "a@x.test"}
}

func win(util float64, resets *time.Time) *Window {
	return &Window{Utilization: util, ResetsAt: resets}
}

func at(d time.Duration) *time.Time {
	t := time.Now().UTC().Add(d)
	return &t
}

// everyReading enumerates readings across the axes every Claude decision
// depends on: each window present or absent, at the values where the
// comparisons change, with and without a reset in the past.
func everyReading() []AccountUsage {
	utils := []float64{0, 49, 50, 79, 80, 84.9, 85, 99, 99.9, 100, 100.1}
	resets := []*time.Time{nil, at(-time.Hour), at(time.Hour)}

	var out []AccountUsage
	for _, u5 := range []bool{false, true} {
		for _, u7 := range []bool{false, true} {
			for _, um := range []bool{false, true} {
				for _, v := range utils {
					for _, r := range resets {
						a := AccountUsage{PolledAt: time.Now().UTC()}
						if u5 {
							a.FiveHour = win(v, r)
						}
						if u7 {
							a.SevenDay = win(100-v, r)
						}
						if um {
							a.SevenDayOpus = win(100, r)
							a.SevenDaySonnet = win(v, r)
						}
						out = append(out, a)
					}
				}
			}
		}
	}
	// Shapes the generator above cannot produce, because it derives the
	// 7d value from the 5h one.
	out = append(out,
		// Both account-wide windows at the hard limit. The hard-limit
		// branch is checked 5h-before-7d while the soft branch is
		// 7d-before-5h — opposite orders — so this is the only reading
		// where that ordering is observable, and it is observable only
		// through the reason string.
		AccountUsage{FiveHour: win(100, nil), SevenDay: win(100, nil), PolledAt: time.Now().UTC()},
		AccountUsage{FiveHour: win(100, at(time.Hour)), SevenDay: win(100, at(-time.Hour)), PolledAt: time.Now().UTC()},
		// Both at the same soft threshold.
		AccountUsage{FiveHour: win(85, nil), SevenDay: win(85, nil), PolledAt: time.Now().UTC()},
		// Every window present and full.
		AccountUsage{
			FiveHour: win(100, nil), SevenDay: win(100, nil),
			SevenDaySonnet: win(100, nil), SevenDayOpus: win(100, nil),
			PolledAt: time.Now().UTC(),
		},
		// Nothing at all, and a token-expired reading (windows absent,
		// not zero).
		AccountUsage{PolledAt: time.Now().UTC()},
		AccountUsage{TokenExpired: true, PolledAt: time.Now().UTC()},
	)
	return out
}

func everyThreshold() []Thresholds {
	var out []Thresholds
	for _, f := range []int{0, 50, 80, 85, 99, 100} {
		for _, s := range []int{0, 50, 80, 85, 99, 100} {
			out = append(out, Thresholds{FiveHour: f, SevenDay: s})
		}
	}
	return out
}

// USAGENEUTRAL-001: converting to the neutral shape and back preserves
// every threshold decision, reason string included.
//
// This is the parity requirement. Phase 5 will move these decisions onto
// the neutral shape; a conversion that lost anything would change swap
// behavior silently, because the decision would still return a plausible
// answer.
//
// The reason string is asserted, not just the boolean: it is written into
// swap history and shown by `cux history`, and it is the only place the
// hard-limit branch's 5h-before-7d ordering is observable.
func TestRoundTripPreservesEveryThresholdDecision(t *testing.T) {
	now := time.Now().UTC()
	for _, u := range everyReading() {
		back := FromSnapshot(u.Snapshot(ref()))
		for _, th := range everyThreshold() {
			wantOver, wantReason := IsOverThresholdAt(u, th, now)
			gotOver, gotReason := IsOverThresholdAt(back, th, now)
			if wantOver != gotOver || wantReason != gotReason {
				t.Fatalf("round trip changed the decision for %+v at %+v:\n  before: %v %q\n  after:  %v %q",
					u, th, wantOver, wantReason, gotOver, gotReason)
			}
		}
	}
}

// USAGENEUTRAL-002: the round trip preserves staleness and settling too.
//
// Both gate decisions independently of the threshold comparison — a
// stale reading refuses a swap outright, and Settled clears elapsed
// windows including the model ones.
func TestRoundTripPreservesStalenessAndSettling(t *testing.T) {
	now := time.Now().UTC()
	for _, u := range everyReading() {
		for _, polled := range []time.Time{{}, now, now.Add(-StaleAfter), now.Add(-StaleAfter - time.Hour), now.Add(-time.Minute)} {
			u.PolledAt = polled
			back := FromSnapshot(u.Snapshot(ref()))

			if got, want := back.StaleReading(now), u.StaleReading(now); got != want {
				t.Fatalf("StaleReading changed for polledAt=%v: %v -> %v", polled, want, got)
			}
			gotAge, gotOK := back.Age(now)
			wantAge, wantOK := u.Age(now)
			if gotOK != wantOK || gotAge != wantAge {
				t.Fatalf("Age changed for polledAt=%v: (%v,%v) -> (%v,%v)", polled, wantAge, wantOK, gotAge, gotOK)
			}
			if got, want := FromSnapshot(u.Settled(now).Snapshot(ref())), u.Settled(now); !sameWindows(got, want) {
				t.Fatalf("Settled changed across the round trip for %+v", u)
			}
		}
	}
}

func sameWindows(a, b AccountUsage) bool {
	eq := func(x, y *Window) bool {
		if x == nil || y == nil {
			return x == nil && y == nil
		}
		if x.Utilization != y.Utilization {
			return false
		}
		if x.ResetsAt == nil || y.ResetsAt == nil {
			return x.ResetsAt == nil && y.ResetsAt == nil
		}
		return x.ResetsAt.Equal(*y.ResetsAt)
	}
	return eq(a.FiveHour, b.FiveHour) && eq(a.SevenDay, b.SevenDay) &&
		eq(a.SevenDaySonnet, b.SevenDaySonnet) && eq(a.SevenDayOpus, b.SevenDayOpus)
}

// USAGENEUTRAL-003: an absent window stays absent.
//
// A nil window means "the plan does not report this", which every
// decision treats as no information. Emitting it as a zero-valued window
// would turn unknown into empty, which reads as room — and a zero
// utilisation is the most permissive value there is.
func TestAbsentWindowsStayAbsent(t *testing.T) {
	u := AccountUsage{FiveHour: win(50, nil), PolledAt: time.Now().UTC()}
	s := u.Snapshot(ref())

	if len(s.Windows) != 1 {
		t.Fatalf("a reading with one window produced %d neutral windows", len(s.Windows))
	}
	for _, id := range []string{WindowSevenDay, WindowSevenDaySonnet, WindowSevenDayOpus} {
		if _, ok := s.Window(id); ok {
			t.Errorf("absent window %s was emitted", id)
		}
	}
	if back := FromSnapshot(s); back.SevenDay != nil || back.SevenDayOpus != nil || back.SevenDaySonnet != nil {
		t.Error("an absent window came back non-nil")
	}
}

// USAGENEUTRAL-004: the model windows are deprioritising, never decisive.
//
// The single most load-bearing assertion in this slice. USAGE-004
// records that model windows do not drive threshold decisions; this pins
// that the neutral shape carries the distinction rather than flattening
// it, since a flat list of named windows is the obvious wrong answer.
func TestModelWindowsAreDeprioritisingNotDecisive(t *testing.T) {
	u := AccountUsage{
		FiveHour:       win(10, nil),
		SevenDay:       win(20, nil),
		SevenDayOpus:   win(100, nil),
		SevenDaySonnet: win(100, nil),
		PolledAt:       time.Now().UTC(),
	}
	s := u.Snapshot(ref())

	decisive := s.WithRole(provider.WindowDecisive)
	if len(decisive) != 2 {
		t.Fatalf("expected 2 decisive windows, got %d", len(decisive))
	}
	for _, w := range decisive {
		if w.ID != WindowFiveHour && w.ID != WindowSevenDay {
			t.Errorf("%s is decisive; only the account-wide windows may be", w.ID)
		}
	}
	for _, w := range s.WithRole(provider.WindowDeprioritising) {
		if w.ID != WindowSevenDaySonnet && w.ID != WindowSevenDayOpus {
			t.Errorf("%s is deprioritising unexpectedly", w.ID)
		}
	}

	// And the behavior that role exists to protect.
	over, reason := IsOverThresholdAt(u, Thresholds{FiveHour: 90, SevenDay: 90}, time.Now().UTC())
	if over {
		t.Fatalf("an account at 10%%/20%% reported over threshold because a model window is full: %q", reason)
	}
}

// USAGENEUTRAL-005: a naive "max over all windows" generalisation WOULD
// change behavior.
//
// The counterfactual, asserted rather than described. If this test ever
// starts failing it means the naive rule and the real one agree, which
// would mean the roles had stopped mattering — and the reader should
// find out from a test rather than from a swap.
func TestNaiveMaxOverAllWindowsWouldChangeBehavior(t *testing.T) {
	u := AccountUsage{
		FiveHour:     win(10, nil),
		SevenDay:     win(20, nil),
		SevenDayOpus: win(100, nil),
		PolledAt:     time.Now().UTC(),
	}
	s := u.Snapshot(ref())

	naive := 0.0
	for _, w := range s.Windows {
		if w.Utilization > naive {
			naive = w.Utilization
		}
	}
	if naive < 100 {
		t.Fatalf("premise broken: max over all windows is %v, expected the model window to dominate", naive)
	}

	roleAware := 0.0
	for _, w := range s.WithRole(provider.WindowDecisive) {
		if w.Utilization > roleAware {
			roleAware = w.Utilization
		}
	}
	if roleAware >= 100 {
		t.Fatal("the decisive windows also reach a hard limit; the case no longer distinguishes the two rules")
	}

	over, _ := IsOverThresholdAt(u, Thresholds{FiveHour: 100, SevenDay: 100}, time.Now().UTC())
	if over {
		t.Fatal("current behavior already treats this account as over threshold")
	}
}

// USAGENEUTRAL-006: an unknown window is carried but ignored.
//
// The endpoint has added windows over time and cux tolerates ones it
// does not model. A neutral snapshot can show a user the full reading
// while cux still acts only on what it has a rule for — and the zero
// value of WindowRole is ignored, so a window nobody classified cannot
// be promoted into a decision by omission.
func TestUnknownWindowIsCarriedButIgnored(t *testing.T) {
	s := provider.UsageSnapshot{
		Account:  ref(),
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: WindowFiveHour, Role: provider.WindowDecisive, Utilization: 10},
			{ID: "some_future_window", Utilization: 100},
		},
	}
	if got := len(s.WithRole(provider.WindowDecisive)); got != 1 {
		t.Fatalf("%d decisive windows, want 1", got)
	}
	if got := len(s.WithRole(provider.WindowIgnored)); got != 1 {
		t.Fatalf("%d ignored windows, want 1", got)
	}
	// Converting back drops it, mirroring the decoder.
	if back := FromSnapshot(s); back.FiveHour == nil || back.FiveHour.Utilization != 10 {
		t.Error("the known window did not survive the round trip")
	}
}

// USAGENEUTRAL-007: the snapshot carries a provider-qualified account.
func TestSnapshotCarriesItsAccount(t *testing.T) {
	s := AccountUsage{PolledAt: time.Now().UTC()}.Snapshot(ref())
	if s.Account.Provider != provider.Claude {
		t.Errorf("Account.Provider = %q", s.Account.Provider)
	}
	if err := s.Account.Valid(); err != nil {
		t.Errorf("snapshot carries an unusable account ref: %v", err)
	}
}

// USAGENEUTRAL-008: with both account-wide windows at the hard limit,
// the reason names the 5-hour window.
//
// Not a new rule — this is what the code does today, pinned because
// nothing pinned it. The hard-limit branch checks 5h before 7d while the
// soft branch checks 7d before 5h, and the inventory describes the
// ordering as 7d-first without qualification. The difference is visible
// only in the reason string, which is written into swap history, so a
// Phase 5 refactor that reordered the hard-limit checks would change
// user-visible output and pass the entire suite.
func TestHardLimitTieReportsTheFiveHourWindow(t *testing.T) {
	u := AccountUsage{FiveHour: win(100, nil), SevenDay: win(100, nil), PolledAt: time.Now().UTC()}

	over, reason := IsOverThresholdAt(u, Thresholds{FiveHour: 100, SevenDay: 100}, time.Now().UTC())
	if !over {
		t.Fatal("both windows at 100%% did not report over threshold")
	}
	if reason != "5h utilization at hard limit (100%)" {
		t.Fatalf("reason = %q, want the 5h hard-limit reason; the hard-limit branch checks 5h first", reason)
	}

	// And the soft branch is the other way round, which is the asymmetry
	// worth knowing about.
	soft := AccountUsage{FiveHour: win(90, nil), SevenDay: win(90, nil), PolledAt: time.Now().UTC()}
	_, softReason := IsOverThresholdAt(soft, Thresholds{FiveHour: 85, SevenDay: 85}, time.Now().UTC())
	if softReason != "7d utilization 90% \u2265 threshold 85%" {
		t.Fatalf("soft reason = %q, want the 7d reason; the soft branch checks 7d first", softReason)
	}
}
