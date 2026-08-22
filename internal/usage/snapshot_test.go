package usage

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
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

	// The model axis is 4-way, not 2-way: "plan reports Sonnet but not
	// Opus" is a real shape, which is why modelCapped iterates both. It
	// also varies their VALUES rather than pinning Opus at 100, so a
	// conversion bug conditioned on the value cannot hide.
	//
	// The reset axis is applied per window rather than shared, so a
	// reading where one window has rolled over and another has not is
	// generated — the partial clearing Settled performs.
	var out []AccountUsage
	for _, u5 := range []bool{false, true} {
		for _, u7 := range []bool{false, true} {
			for _, opus := range []bool{false, true} {
				for _, sonnet := range []bool{false, true} {
					for i, v := range utils {
						for j, r := range resets {
							other := resets[(j+1)%len(resets)]
							a := AccountUsage{PolledAt: time.Now().UTC()}
							if u5 {
								a.FiveHour = win(v, r)
							}
							if u7 {
								a.SevenDay = win(100-v, other)
							}
							if opus {
								a.SevenDayOpus = win(utils[(i+3)%len(utils)], r)
							}
							if sonnet {
								a.SevenDaySonnet = win(utils[(i+7)%len(utils)], other)
							}
							out = append(out, a)
						}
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
		// Token expired WITH windows. A poll cannot produce this — Fetch
		// returns the flag with no windows and the monitor replaces the
		// entry wholesale — but a hand-edited or legacy cache file can,
		// and the flag must travel independently of the windows.
		AccountUsage{TokenExpired: true, FiveHour: win(50, nil), SevenDay: win(60, at(time.Hour)), PolledAt: time.Now().UTC()},
		// One window rolled over, another not, with model windows on
		// both sides of the boundary.
		AccountUsage{
			FiveHour: win(100, at(-time.Minute)), SevenDay: win(100, at(time.Hour)),
			SevenDayOpus: win(100, at(-time.Minute)), SevenDaySonnet: win(40, at(time.Hour)),
			PolledAt: time.Now().UTC(),
		},
		// Only Sonnet, only Opus — each without the other.
		AccountUsage{FiveHour: win(10, nil), SevenDaySonnet: win(100, nil), PolledAt: time.Now().UTC()},
		AccountUsage{FiveHour: win(10, nil), SevenDayOpus: win(60, nil), PolledAt: time.Now().UTC()},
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
	// Positively, not just negatively. The previous version only ranged
	// over the deprioritising set asserting nothing foreign was in it —
	// which passes when the set is EMPTY, and empty is exactly what a
	// forgotten role produces, because WindowIgnored is the zero value.
	// The precise mistake the design invites was the one the test could
	// not see.
	depr := s.WithRole(provider.WindowDeprioritising)
	if len(depr) != 2 {
		t.Fatalf("expected 2 deprioritising windows, got %d — a model window with no role set falls into WindowIgnored", len(depr))
	}
	got := map[string]bool{}
	for _, w := range depr {
		got[w.ID] = true
	}
	for _, want := range []string{WindowSevenDaySonnet, WindowSevenDayOpus} {
		if !got[want] {
			t.Errorf("%s is not deprioritising", want)
		}
	}
	if len(s.WithRole(provider.WindowIgnored)) != 0 {
		t.Error("a Claude window was left unclassified")
	}

	// And the behavior that role exists to protect.
	over, reason := IsOverThresholdAt(u, Thresholds{FiveHour: 90, SevenDay: 90}, time.Now().UTC())
	if over {
		t.Fatalf("an account at 10/20 percent reported over threshold because a model window is full: %q", reason)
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
		t.Fatal("both windows at 100% did not report over threshold")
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

// USAGENEUTRAL-009: Duration and Label are carried correctly.
//
// Both were written by the conversion and read by nothing, so swapping
// the "7d opus" and "7d sonnet" labels — a user-visible mislabelling —
// or giving the 5-hour window a seven-day duration passed the whole
// suite. Cheap to pin, and Label is what a human is shown.
func TestWindowLabelsAndDurationsAreCorrect(t *testing.T) {
	u := AccountUsage{
		FiveHour: win(1, nil), SevenDay: win(2, nil),
		SevenDaySonnet: win(3, nil), SevenDayOpus: win(4, nil),
		PolledAt: time.Now().UTC(),
	}
	want := map[string]struct {
		label string
		dur   time.Duration
	}{
		WindowFiveHour:       {"5h", 5 * time.Hour},
		WindowSevenDay:       {"7d", 7 * 24 * time.Hour},
		WindowSevenDaySonnet: {"7d sonnet", 7 * 24 * time.Hour},
		WindowSevenDayOpus:   {"7d opus", 7 * 24 * time.Hour},
	}
	for _, w := range u.Snapshot(ref()).Windows {
		exp, ok := want[w.ID]
		if !ok {
			t.Errorf("unexpected window %q", w.ID)
			continue
		}
		if w.Label != exp.label {
			t.Errorf("%s label = %q, want %q", w.ID, w.Label, exp.label)
		}
		if w.Duration != exp.dur {
			t.Errorf("%s duration = %v, want %v", w.ID, w.Duration, exp.dur)
		}
		delete(want, w.ID)
	}
	for id := range want {
		t.Errorf("window %s was not emitted", id)
	}
}

// USAGENEUTRAL-010: a window whose role disagrees with its id is not
// converted back into a decisive field.
//
// FromSnapshot used to switch on the id alone, so a window marked
// ignored but named five_hour was written straight into the field
// IsOverThreshold reads — laundering a window cux had decided not to act
// on into one that fires swaps. The conversion between a role-annotated
// shape and a role-free one is precisely where the annotation can be
// lost, so it is checked rather than trusted.
func TestRoleLaunderingIsRefused(t *testing.T) {
	laundered := provider.UsageSnapshot{
		Account:  ref(),
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: WindowFiveHour, Role: provider.WindowIgnored, Utilization: 100},
			{ID: WindowSevenDayOpus, Role: provider.WindowDecisive, Utilization: 100},
		},
	}
	back := FromSnapshot(laundered)
	if back.FiveHour != nil {
		t.Errorf("a window marked ignored was written into FiveHour as %+v", *back.FiveHour)
	}
	if back.SevenDayOpus != nil {
		t.Errorf("a model window marked decisive was written into SevenDayOpus as %+v", *back.SevenDayOpus)
	}
	if over, reason := IsOverThresholdAt(back, Thresholds{FiveHour: 100, SevenDay: 100}, time.Now().UTC()); over {
		t.Fatalf("a laundered window produced a threshold decision: %q", reason)
	}

	// The legitimate shape still converts.
	ok := provider.UsageSnapshot{
		Account:  ref(),
		PolledAt: time.Now().UTC(),
		Windows:  []provider.UsageWindow{{ID: WindowFiveHour, Role: provider.WindowDecisive, Utilization: 100}},
	}
	if got := FromSnapshot(ok); got.FiveHour == nil || got.FiveHour.Utilization != 100 {
		t.Error("a correctly-roled window did not convert")
	}
}

// USAGECACHE-002: Claude's keys are byte-identical; everyone else is
// namespaced.
//
// usage-cache.json already holds Claude's keys and `cux usage show`
// prints them, so moving them would make every entry a user has miss.
// And store.Account.CacheKey falls back to the bare email whenever an
// account has no uuid and no org — which is every personal Claude
// account — so without a namespace a Codex account sharing an email
// shares the entry, and the fresher poll answers for both.
func TestCacheKeysAreProviderNamespacedExceptClaude(t *testing.T) {
	const key = "a@x.test"

	if got := CacheKeyFor(provider.Claude, key); got != key {
		t.Errorf("Claude key = %q, want it unchanged as %q", got, key)
	}

	codex := CacheKeyFor(provider.Codex, key)
	if codex == key {
		t.Fatal("a Codex account with the same email collides with Claude's entry")
	}
	if !strings.Contains(codex, string(provider.Codex)) {
		t.Errorf("codex key = %q, want it to name the provider", codex)
	}

	// Distinct providers, distinct keys, for the same account identity.
	seen := map[string]provider.ID{}
	for _, id := range append(provider.All(), provider.ID("gemini")) {
		k := CacheKeyFor(id, key)
		if other, dup := seen[k]; dup {
			t.Errorf("%s and %s share the cache key %q", id, other, k)
		}
		seen[k] = id
	}

	// The separator cannot be produced by a real key, so a crafted email
	// cannot forge another provider's namespace.
	forged := CacheKeyFor(provider.Claude, string(provider.Codex)+"\x00"+key)
	if forged == codex {
		t.Error("a Claude key forged a Codex namespace")
	}
}

// USAGECACHE-003: a cache written by an earlier cux still reads, and
// what this cux writes for Claude is byte-identical to what that one
// wrote.
//
// usage-cache.json is a user-facing contract — `cux usage show` prints
// it — so the format could be extended and not replaced. This is the
// test that says so.
func TestAnExistingClaudeCacheStillReadsAndWritesIdentically(t *testing.T) {
	// Exactly what a pre-#82 cux wrote: four named windows, no
	// "windows" key, keys unprefixed.
	const legacy = `{
  "a@x.test": {
    "five_hour": {"utilization": 12.5, "resets_at": "2026-01-01T00:00:00Z"},
    "seven_day": {"utilization": 40},
    "polled_at": "2026-01-01T00:00:00Z"
  },
  "uuid-1|org-1": {
    "seven_day_opus": {"utilization": 90},
    "polled_at": "2026-01-01T00:00:00Z",
    "token_expired": true
  }
}`
	var c Cache
	if err := json.Unmarshal([]byte(legacy), &c); err != nil {
		t.Fatalf("a cache from an earlier cux does not decode: %v", err)
	}
	if len(c) != 2 {
		t.Fatalf("decoded %d entries, want 2", len(c))
	}

	a := c["a@x.test"]
	if a.FiveHour == nil || a.FiveHour.Utilization != 12.5 || a.FiveHour.ResetsAt == nil {
		t.Errorf("five_hour lost: %+v", a.FiveHour)
	}
	if a.SevenDay == nil || a.SevenDay.Utilization != 40 {
		t.Errorf("seven_day lost: %+v", a.SevenDay)
	}
	if len(a.Other) != 0 {
		t.Errorf("a legacy entry gained %d unmodelled windows", len(a.Other))
	}
	if b := c["uuid-1|org-1"]; !b.TokenExpired || b.SevenDayOpus == nil {
		t.Errorf("seat entry lost detail: %+v", b)
	}

	// Re-encoding a Claude entry produces no new keys.
	out, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	for k := range got {
		switch k {
		case "five_hour", "seven_day", "seven_day_sonnet", "seven_day_opus", "polled_at", "token_expired":
		default:
			t.Errorf("a Claude entry gained the key %q; the on-disk format is not what it was", k)
		}
	}
	if _, extra := got["windows"]; extra {
		t.Error("a Claude entry emitted an empty windows key")
	}
}

// USAGECACHE-004: an arbitrary window round-trips through the cache
// without loss, including its role.
//
// Role especially: dropping it would let a deprioritising window be read
// back as decisive, which is the laundering FromSnapshot already refuses
// for the named four.
func TestArbitraryWindowsRoundTripThroughTheCache(t *testing.T) {
	resets := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	snap := provider.UsageSnapshot{
		PolledAt: time.Date(2026, 5, 6, 0, 0, 0, 0, time.UTC),
		Windows: []provider.UsageWindow{
			{ID: "primary", Label: "primary", Role: provider.WindowIgnored,
				Utilization: 73.5, ResetsAt: &resets, Duration: 5 * time.Hour},
			{ID: "secondary", Label: "secondary", Role: provider.WindowDeprioritising,
				Utilization: 12},
		},
	}

	// snapshot -> cache shape -> JSON -> cache shape -> snapshot
	entry := FromSnapshot(snap)
	if entry.WindowCount() != 2 {
		t.Fatalf("conversion kept %d of 2 windows", entry.WindowCount())
	}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var back AccountUsage
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Equal(entry) {
		t.Fatalf("a round trip through JSON changed the entry:\n got %+v\nwant %+v", back, entry)
	}

	out := back.Snapshot(provider.AccountRef{})
	if len(out.Windows) != 2 {
		t.Fatalf("rebuilt snapshot has %d windows", len(out.Windows))
	}
	for i, w := range out.Windows {
		want := snap.Windows[i]
		if w.ID != want.ID || w.Label != want.Label || w.Role != want.Role ||
			w.Utilization != want.Utilization || w.Duration != want.Duration {
			t.Errorf("window %d = %+v, want %+v", i, w, want)
		}
		if (w.ResetsAt == nil) != (want.ResetsAt == nil) {
			t.Errorf("window %d reset time lost", i)
		} else if w.ResetsAt != nil && !w.ResetsAt.Equal(*want.ResetsAt) {
			t.Errorf("window %d resets at %v, want %v", i, w.ResetsAt, want.ResetsAt)
		}
	}
}

// An unmodelled window never reaches Claude's threshold logic.
//
// Codex usage is read-only in Phase 6, and a window that arrived with no
// field of its own must not start driving swap decisions by the back
// door.
func TestUnmodelledWindowsDoNotDriveThresholds(t *testing.T) {
	entry := FromSnapshot(provider.UsageSnapshot{
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: "primary", Role: provider.WindowIgnored, Utilization: 100},
			{ID: "secondary", Role: provider.WindowIgnored, Utilization: 100},
		},
	})
	over, reason := IsOverThreshold(entry, Thresholds{FiveHour: 80, SevenDay: 80})
	if over {
		t.Errorf("an unmodelled window drove a threshold decision: %q", reason)
	}
}

// Claude's keys pass through verbatim — including a pathological one.
//
// An earlier version escaped the separator, which made the invariant
// "Claude keys are unchanged" false for exactly one input. The length
// prefix closes the collision without touching any key, so the
// invariant is now unconditional and the residual risk is bounded by
// validation instead — see TestRealCacheKeysContainNoSeparator.
func TestClaudeKeysArePassedThroughUnconditionally(t *testing.T) {
	for _, key := range []string{"a@x.test", "uuid|org", "", "a\x00b", "5\x00codexa@x.test"} {
		if got := CacheKeyFor(provider.Claude, key); got != key {
			t.Errorf("CacheKeyFor(claude, %q) = %q, want it unchanged", key, got)
		}
	}
}

// Injectivity is a property of the function, not of its callers.
//
// Two earlier versions were not injective. The first escaped nothing, so
// a Claude key that looked namespaced forged one. The second escaped the
// separator and then joined with it, which merges runs — ("a", "\x00")
// and ("a\x00", "") both mapped to "a\x00\x00\x00". A length prefix
// makes the id unambiguously recoverable.
func TestNoTwoProviderKeyPairsShareACacheKey(t *testing.T) {
	ids := []provider.ID{provider.Codex, "gemini", "", "a\x00", "a", "10", "1"}
	keys := []string{"a@x.test", "", "a\x00b", "b", "codex\x00a@x.test", "\x00", "0\x00a"}

	seen := map[string][2]string{}
	for _, id := range ids {
		for _, k := range keys {
			got := CacheKeyFor(id, k)
			if prev, dup := seen[got]; dup {
				t.Errorf("(%q,%q) and (%q,%q) both map to %q", id, k, prev[0], prev[1], got)
			}
			seen[got] = [2]string{string(id), k}
		}
	}
}

// The one collision the design accepts, and why it cannot be reached.
//
// A Claude key is returned verbatim, so one shaped like a namespaced key
// — digits, a NUL, a provider id — would collide. Closing that would
// mean tagging Claude's keys too, moving every entry in every existing
// usage-cache.json.
//
// The trade holds because no real key contains a NUL. That is asserted
// here rather than left as a comment about a validator in another file.
func TestRealCacheKeysContainNoSeparator(t *testing.T) {
	for _, email := range []string{"a@x.test", "first.last+tag@sub.example.co.uk", "A_b-c%d@e.io"} {
		if err := store.ValidateEmail(email); err != nil {
			t.Fatalf("fixture %q is not a valid email: %v", email, err)
		}
		if strings.Contains(email, "\x00") {
			t.Errorf("a valid email contains the separator: %q", email)
		}
	}
	// And the validator refuses one that does.
	if err := store.ValidateEmail("a\x00b@x.test"); err == nil {
		t.Error("ValidateEmail admitted a NUL, which would let a key forge a namespace")
	}
}
