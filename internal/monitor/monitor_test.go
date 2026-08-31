package monitor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/usage"
)

func TestSyncLiveIfActiveWritesOnlyMatchingLiveAccount(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live credential file test is Linux-only")
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	t.Setenv("CUX_CREDS_BACKEND", "file")

	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := `{"oauthAccount":{"emailAddress":"active@example.com","accountUuid":"uuid-active"}}`
	if err := os.WriteFile(filepath.Join(dir, ".claude", ".claude.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := creds.WriteLive(`{"claudeAiOauth":{"accessToken":"old"}}`); err != nil {
		t.Fatal(err)
	}

	ok, err := syncLiveIfActive("other@example.com", "", `{"claudeAiOauth":{"accessToken":"wrong"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("syncLiveIfActive reported sync for non-active account")
	}
	got, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"claudeAiOauth":{"accessToken":"old"}}` {
		t.Fatalf("live credentials changed for non-active account: %s", got)
	}

	ok, err = syncLiveIfActive("active@example.com", "", `{"claudeAiOauth":{"accessToken":"fresh"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("syncLiveIfActive did not report sync for active account")
	}
	got, err = creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	if got != `{"claudeAiOauth":{"accessToken":"fresh"}}` {
		t.Fatalf("live credentials were not refreshed: %s", got)
	}
}

func TestRefreshAllCreatesDataDirBeforeLock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	t.Setenv("CUX_CREDS_BACKEND", "file")

	if _, err := os.Stat(paths.BackupRoot()); !os.IsNotExist(err) {
		t.Fatalf("backup root should not exist before refresh, stat err = %v", err)
	}

	cache, errs := RefreshAll()
	if len(errs) != 0 {
		t.Fatalf("RefreshAll returned errors: %v", errs)
	}
	if cache == nil {
		t.Fatal("RefreshAll returned nil cache")
	}
	if _, err := os.Stat(paths.LockFile()); err != nil {
		t.Fatalf("lock file was not created: %v", err)
	}
}

func TestRefreshAllReportsUnreadableUsageCache(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	t.Setenv("CUX_CREDS_BACKEND", "file")

	runtimeDir := paths.RuntimeDir()
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(runtimeDir, "usage-cache.json")
	if err := os.WriteFile(cachePath, []byte(`{bad json`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, errs := RefreshAll(); len(errs) == 0 {
		t.Fatal("RefreshAll should report corrupt usage cache")
	} else if !strings.Contains(errs[0].Error(), "usage: parse cache") {
		t.Fatalf("RefreshAll error = %v, want usage cache parse error", errs[0])
	}
}

// USAGENEUTRAL: a poll with no source installed refuses; it does not
// fall back to Claude.
//
// This is the omission the fail-closed dispatch cannot catch. A monitor
// that defaulted when nobody installed a source would poll Claude's
// endpoint with whatever credential it was handed — the same failure a
// `default:` arm produces, arriving through a missing call instead.
func TestPollWithNoSourceInstalledRefuses(t *testing.T) {
	prev := InstalledUsageSource(provider.Claude)
	SetUsageSource(provider.Claude, nil)
	t.Cleanup(func() { SetUsageSource(provider.Claude, prev) })

	if _, err := usageSourceFor(provider.Claude); err == nil {
		t.Fatal("an uninstalled monitor produced a usage source")
	} else if !errors.Is(err, errNoUsageSource) {
		t.Errorf("err = %v, want errNoUsageSource", err)
	}
}

// USAGEROUTE-001: each provider resolves its own source.
//
// Phase 5 held exactly one for the whole process, so a pool with Claude
// and Codex accounts would have polled both through whichever was
// installed last — the same cross-provider leak the fail-closed dispatch
// exists to prevent, arriving through a global instead of a switch arm.
func TestEachProviderResolvesItsOwnSource(t *testing.T) {
	calls := registerCounting(t, provider.Claude, provider.Codex)

	for id := range calls {
		src, err := usageSourceFor(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if _, err := src.Poll(provider.UsageRequest{Token: "tok"}); err != nil {
			t.Fatal(err)
		}
		if *calls[id] != 1 {
			t.Errorf("%s resolved to some other provider's source", id)
		}
		for other, n := range calls {
			if other != id && *n != 0 {
				t.Errorf("resolving %s reached %s", id, other)
			}
		}
		*calls[id] = 0
	}
}

// An unrecognised provider is refused before the lookup, and says so
// differently from a provider that is simply unregistered — one is data
// cux does not understand, the other is a wiring mistake.
func TestAnUnknownProviderIsRefusedBeforeTheLookup(t *testing.T) {
	for _, id := range []provider.ID{"", "gemini", "Claude", " codex"} {
		src, err := usageSourceFor(id)
		if err == nil {
			t.Errorf("provider %q obtained a source", id)
		}
		if src != nil {
			t.Errorf("provider %q was refused but got a source", id)
		}
		if errors.Is(err, errNoUsageSource) {
			t.Errorf("provider %q reported as unregistered; it is unrecognised", id)
		}
	}
}

// A provider cux knows but has no source for refuses, rather than
// borrowing another provider's.
func TestAKnownProviderWithNoSourceRefuses(t *testing.T) {
	// Claude registered, deliberately: with an empty map, a fallback
	// that returns "any source" has none to return and errors anyway,
	// so the test would pass while the fallback existed.
	registerCounting(t, provider.Claude)

	prev := InstalledUsageSource(provider.Codex)
	RemoveUsageSource(provider.Codex)
	t.Cleanup(func() { SetUsageSource(provider.Codex, prev) })

	src, err := usageSourceFor(provider.Codex)
	if err == nil || src != nil {
		t.Fatalf("Codex borrowed a source: %v %v", src, err)
	}
	if !errors.Is(err, errNoUsageSource) {
		t.Errorf("err = %v, want errNoUsageSource", err)
	}
}

// USAGEROUTE-003: refreshOne polls through the ACCOUNT's provider.
//
// Only observable end to end with a credential the poll can reach, so
// this seeds one — without it a sabotage routing every provider to
// Claude's source passed every other test in the package.
//
// The assertion is on which source was ASKED. An earlier version signed
// each source's snapshot and then never compared the signature, because
// usage.FromSnapshot drops the account on the way into the cache; the
// loop passed the very sabotage it was written for.
func TestRefreshOnePollsThroughTheAccountsProvider(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	t.Setenv("CUX_CREDS_BACKEND", "file")

	const email = "a@x.test"
	if err := creds.WriteBackup(provider.Claude, 1, email, `{"claudeAiOauth":{"accessToken":"fixture-token"}}`); err != nil {
		t.Fatal(err)
	}

	calls := registerCounting(t, provider.Claude, provider.Codex)

	for id := range calls {
		if _, err := refreshOne(id, 1, email, "", nil); err != nil && errors.Is(err, errNoUsageSource) {
			t.Fatalf("%s: refreshOne did not find its own provider's source: %v", id, err)
		}
		if *calls[id] != 1 {
			t.Errorf("%s: refreshOne polled through some other provider's source (asked %d times)", id, *calls[id])
		}
		for other, n := range calls {
			if other != id && *n != 0 {
				t.Errorf("refreshing %s reached %s", id, other)
			}
		}
		*calls[id] = 0
	}

	// Unregister Codex only. Claude must still resolve, and Codex must
	// refuse rather than borrowing Claude's.
	RemoveUsageSource(provider.Codex)
	if _, err := refreshOne(provider.Codex, 1, email, "", nil); !errors.Is(err, errNoUsageSource) {
		t.Errorf("an unregistered provider borrowed a source: %v", err)
	}
	if _, err := usageSourceFor(provider.Claude); err != nil {
		t.Errorf("unregistering Codex disturbed Claude: %v", err)
	}
}

// registerCounting installs a recording source for each provider and
// restores what was there.
func registerCounting(t *testing.T, ids ...provider.ID) map[provider.ID]*int {
	t.Helper()
	calls := map[provider.ID]*int{}
	for _, id := range ids {
		n := new(int)
		calls[id] = n
		prev := InstalledUsageSource(id)
		SetUsageSource(id, countingSource{n: n})
		t.Cleanup(func() { SetUsageSource(id, prev) })
	}
	return calls
}

// countingSource records that it was asked, which is the only thing the
// routing tests need to observe.
type countingSource struct{ n *int }

func (c countingSource) Poll(provider.UsageRequest) (provider.UsageSnapshot, error) {
	*c.n++
	return provider.UsageSnapshot{PolledAt: time.Now().UTC()}, nil
}

// A typed nil unregisters rather than being stored.
//
// var s *codex.UsageSource; SetUsageSource(id, s) stores a non-nil
// interface holding a nil pointer, which passes a plain nil check and
// then panics on first use — inside the detached RefreshAllCoalesced
// goroutine, which is unrecovered.
func TestATypedNilSourceUnregistersRatherThanBeingStored(t *testing.T) {
	prev := InstalledUsageSource(provider.Codex)
	t.Cleanup(func() { SetUsageSource(provider.Codex, prev) })

	SetUsageSource(provider.Codex, countingSource{n: new(int)})
	if InstalledUsageSource(provider.Codex) == nil {
		t.Fatal("a real source did not register")
	}

	var typedNil *nilPointerSource
	SetUsageSource(provider.Codex, typedNil)
	if got := InstalledUsageSource(provider.Codex); got != nil {
		t.Fatalf("a typed nil was stored as %T; the next poll would panic", got)
	}
	if _, err := usageSourceFor(provider.Codex); !errors.Is(err, errNoUsageSource) {
		t.Errorf("err = %v, want it reported as unregistered", err)
	}
}

// nilPointerSource exists only to be a typed nil with a field, so that
// calling through it would actually panic rather than happening to work
// the way an empty struct does.
type nilPointerSource struct{ endpoint string }

func (s *nilPointerSource) Poll(provider.UsageRequest) (provider.UsageSnapshot, error) {
	return provider.UsageSnapshot{Account: provider.AccountRef{Email: s.endpoint}}, nil
}

// Restored below: four tests pinning USAGESRC-001, -002 and -004 from
// Phase 5, deleted by accident while the routing tests were rewritten.
// The package-qualified inventory citations from #69 are what caught it.

// And the conversion back into the cache's shape keeps both halves of
// the 401 contract, which is what the cache is written from.
func TestPollConvertsTheSnapshotWithoutLosingTheExpiryMarker(t *testing.T) {
	stamped := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	src := stubSource{snap: provider.UsageSnapshot{TokenExpired: true, PolledAt: stamped}, err: errors.New("expired")}

	got, err := poll(src, provider.UsageRequest{Token: "tok"})
	if err == nil {
		t.Fatal("the source's error was swallowed")
	}
	if !got.TokenExpired {
		t.Error("the expiry marker was lost in conversion")
	}
	if !got.PolledAt.Equal(stamped) {
		t.Errorf("PolledAt = %v, want %v", got.PolledAt, stamped)
	}
}

type stubSource struct {
	snap provider.UsageSnapshot
	err  error
}

func (s stubSource) Poll(provider.UsageRequest) (provider.UsageSnapshot, error) { return s.snap, s.err }

// USAGECACHE-001: a reading whose windows cux has no field for is
// preserved, not refused.
//
// This test asserted the opposite through Phase 5, and correctly: such a
// reading converted to an AccountUsage with every field nil, nil means
// "no information", and every consumer reads that as room — so a fully
// exhausted account reported capacity with a fresh timestamp and no
// error. Refusing was the only safe answer available.
//
// #82 removed the premise. Unmodelled windows are kept, so the reading
// is real and the guard that remains is about LOSS.
func TestAReadingWhoseWindowsAreAllUnmodelledIsPreserved(t *testing.T) {
	src := stubSource{snap: provider.UsageSnapshot{
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: "primary", Label: "primary", Role: provider.WindowIgnored, Utilization: 99},
			{ID: "secondary", Label: "secondary", Role: provider.WindowIgnored, Utilization: 40},
		},
	}}

	got, err := poll(src, provider.UsageRequest{Token: "tok"})
	if err != nil {
		t.Fatalf("a reading cux has no fields for was refused: %v", err)
	}
	if got.WindowCount() != 2 {
		t.Fatalf("kept %d of 2 windows", got.WindowCount())
	}
	if got.WindowCount() == 0 {
		t.Error("a reading with two windows reports having none, which reads as room")
	}
	// And none of them was laundered into a field that drives Claude's
	// threshold logic.
	if got.FiveHour != nil || got.SevenDay != nil || got.SevenDaySonnet != nil || got.SevenDayOpus != nil {
		t.Error("an unmodelled window was written into one of Claude's named fields")
	}
}

// Conversion is total: every window that goes in comes out somewhere.
//
// That is what makes the guard in poll a backstop rather than a live
// branch — after #82 there is no snapshot that loses a window, because a
// known id goes to its field and everything else, including a
// role-mismatched or duplicate known id, goes to Other.
//
// Asserted as the property rather than by constructing a loss, because
// a loss can no longer be constructed. If a future converter change
// reintroduces one, this fails and the guard catches it in production.
func TestConversionKeepsEveryWindow(t *testing.T) {
	resets := time.Now().UTC().Add(time.Hour)
	cases := map[string][]provider.UsageWindow{
		"claude's four": {
			{ID: usage.WindowFiveHour, Role: provider.WindowDecisive, Utilization: 1, ResetsAt: &resets},
			{ID: usage.WindowSevenDay, Role: provider.WindowDecisive, Utilization: 2},
			{ID: usage.WindowSevenDaySonnet, Role: provider.WindowDeprioritising, Utilization: 3},
			{ID: usage.WindowSevenDayOpus, Role: provider.WindowDeprioritising, Utilization: 4},
		},
		"none of claude's": {
			{ID: "primary", Role: provider.WindowIgnored, Utilization: 90},
			{ID: "secondary", Role: provider.WindowIgnored, Utilization: 10},
		},
		"a mixture": {
			{ID: "primary", Role: provider.WindowIgnored, Utilization: 90},
			{ID: usage.WindowFiveHour, Role: provider.WindowDecisive, Utilization: 5},
		},
		"a known id with the wrong role": {
			{ID: usage.WindowFiveHour, Role: provider.WindowIgnored, Utilization: 100},
		},
		"the same known id twice": {
			{ID: usage.WindowFiveHour, Role: provider.WindowDecisive, Utilization: 10},
			{ID: usage.WindowFiveHour, Role: provider.WindowDecisive, Utilization: 20},
		},
		"an unknown role": {
			{ID: "weekly", Role: provider.WindowRole(99), Utilization: 50},
		},
		"none at all": nil,
	}
	for name, windows := range cases {
		t.Run(name, func(t *testing.T) {
			src := stubSource{snap: provider.UsageSnapshot{PolledAt: time.Now().UTC(), Windows: windows}}
			got, err := poll(src, provider.UsageRequest{Token: "tok"})
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if got.WindowCount() != len(windows) {
				t.Errorf("kept %d of %d windows", got.WindowCount(), len(windows))
			}
		})
	}
}

// A role-mismatched or duplicate known id is preserved as unmodelled,
// not dropped and not laundered into the field it names.
func TestAMismatchedKnownWindowIsKeptAsUnmodelled(t *testing.T) {
	src := stubSource{snap: provider.UsageSnapshot{
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			// Right id, wrong role: must not become Claude's 5h window.
			{ID: usage.WindowFiveHour, Role: provider.WindowDeprioritising, Utilization: 100},
		},
	}}

	got, err := poll(src, provider.UsageRequest{Token: "tok"})
	if err != nil {
		t.Fatalf("a mismatched window failed the whole poll: %v", err)
	}
	if got.FiveHour != nil {
		t.Error("a deprioritising window was laundered into the decisive five-hour field")
	}
	if got.WindowCount() != 1 {
		t.Errorf("kept %d of 1 window", got.WindowCount())
	}
	over, reason := usage.IsOverThreshold(got, usage.Thresholds{FiveHour: 80, SevenDay: 80})
	if over {
		t.Errorf("a mismatched window drove a threshold decision: %q", reason)
	}
}

// And it cannot fire for Claude, whose source builds its snapshot from
// the same table FromSnapshot reads.
func TestPollAcceptsAClaudeShapedReading(t *testing.T) {
	reading := usage.AccountUsage{
		FiveHour: &usage.Window{Utilization: 10},
		SevenDay: &usage.Window{Utilization: 20},
		PolledAt: time.Now().UTC(),
	}
	src := stubSource{snap: reading.Snapshot(provider.AccountRef{})}

	got, err := poll(src, provider.UsageRequest{Token: "tok"})
	if err != nil {
		t.Fatalf("a Claude-shaped reading was refused: %v", err)
	}
	if got.FiveHour == nil || got.FiveHour.Utilization != 10 || got.SevenDay == nil || got.SevenDay.Utilization != 20 {
		t.Errorf("converted = %+v, want the windows intact", got)
	}
}

// A reading with no windows at all is not a modelling failure — it is an
// account whose plan reports nothing, or an error path. It converts
// quietly, as it always has.
func TestPollAcceptsAReadingWithNoWindows(t *testing.T) {
	src := stubSource{snap: provider.UsageSnapshot{PolledAt: time.Now().UTC()}}
	if _, err := poll(src, provider.UsageRequest{Token: "tok"}); err != nil {
		t.Fatalf("an empty reading was refused: %v", err)
	}
}

// USAGECACHE-005: the namespace is applied at the write sites only, and
// that is safe exactly as long as every account is Claude's.
//
// monitor namespaces the three sites it owns. Roughly two dozen other
// places index the cache directly — strategy, wrapper, hooks, cmd/cux,
// and Cache.Lookup's own email fallback — and none of them namespace,
// because none of them has an account's provider in hand.
//
// That is inert today for one reason: store.Account.Ref hardcodes
// Claude, so CacheKeyFor returns every key verbatim and the mechanism is
// dormant. The moment an account carries a real provider, monitor would
// write "codex\x00a@x.test" while every reader looks up "a@x.test" and
// misses — and worse than missing, several of them fall back to the bare
// email, which for a personal Claude account IS the Claude entry's key.
// A Codex account would be shown, and swapped on, using the Claude
// account's reading.
//
// So the premise is pinned here rather than assumed. When Ref starts
// answering something else, this fails and names the work: every reader
// must namespace before any writer does.
func TestEveryCachedAccountIsClaudeWhileReadersDoNotNamespace(t *testing.T) {
	for _, a := range []store.Account{
		{},
		{Slot: 1, Email: "a@x.test"},
		{Slot: 2, Email: "b@x.test", UUID: "u", OrgUUID: "o"},
		{Slot: 3, Email: "c@x.test", OrgUUID: "o"},
	} {
		id := a.Ref().Provider
		if id != provider.Claude {
			t.Fatalf("account %+v now reports provider %q; the usage cache has ~two dozen "+
				"read sites that do not namespace, and they must be migrated in the same "+
				"change that makes Ref answer this", a, id)
		}
		if got := usage.CacheKeyFor(id, a.CacheKey()); got != a.CacheKey() {
			t.Errorf("account %+v: key %q != un-namespaced %q", a, got, a.CacheKey())
		}
	}
}

// seedAccounts writes n managed accounts so the refresh loop has
// something to iterate. They have no usable credentials, so each fetch
// fails -- which is fine: what is under test is whether the loop STOPS,
// not what it fetches.
func seedAccounts(t *testing.T, n int) {
	t.Helper()
	if err := store.Mutate(func(st *store.State) error {
		for i := 1; i <= n; i++ {
			if err := st.Add(i, fmt.Sprintf("person%d@example.test", i), fmt.Sprintf("uuid-%d", i), ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// isolateMonitor gives a test its own cux root.
func isolateMonitor(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	if err := os.MkdirAll(paths.BackupRoot(), 0o700); err != nil {
		t.Fatal(err)
	}
}

// An abandoned refresh stops instead of finishing every account.
//
// #120: the startup warm-up was a bare goroutine that outlived the Run
// that started it -- still holding the usage lock, still writing the
// cache after its caller was gone. Phase 9 makes that worse than
// untidy, because an active slot means a Codex process rewriting
// auth.json in the same home this refresh reads.
func TestAnAbandonedRefreshStopsBetweenAccounts(t *testing.T) {
	isolateMonitor(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, errs := RefreshAllCoalescedContext(ctx, 0)
	var found bool
	for _, err := range errs {
		if errors.Is(err, context.Canceled) {
			found = true
		}
	}
	if !found {
		t.Fatalf("an abandoned refresh reported no cancellation: %v", errs)
	}
}

// liveThenCancelled is a context that survives the pre-lock check and
// is cancelled by the time the account loop asks.
//
// A plain cancelled context is stopped by the check before the lock, so
// it proves nothing about the guard INSIDE the loop -- sabotage removed
// that guard and the suite stayed green. This reaches the loop.
type liveThenCancelled struct {
	context.Context
	mu    sync.Mutex
	calls int
	after int
}

func (c *liveThenCancelled) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.calls > c.after {
		return context.Canceled
	}
	return nil
}

func (c *liveThenCancelled) Done() <-chan struct{} { return nil }

// A refresh abandoned partway stops before the next account.
//
// With accounts configured, the loop is what must notice: an abandoned
// refresh with accounts left should stop, not finish more network
// round-trips for a caller that has gone.
func TestAnAbandonedRefreshStopsBeforeTheNextAccount(t *testing.T) {
	isolateMonitor(t)
	seedAccounts(t, 3)

	ctx := &liveThenCancelled{Context: context.Background(), after: 1}
	_, errs := RefreshAllCoalescedContext(ctx, 0)

	var found bool
	for _, err := range errs {
		if errors.Is(err, context.Canceled) {
			found = true
		}
	}
	if !found {
		t.Fatalf("a refresh abandoned inside the account loop reported no cancellation: %v", errs)
	}
}

// A refresh with a live context is not affected.
//
// The pair matters: "it stopped" alone would also be true of a function
// that never runs.
func TestALiveContextRefreshesNormally(t *testing.T) {
	isolateMonitor(t)

	if _, errs := RefreshAllCoalescedContext(context.Background(), 0); len(errs) > 0 {
		// No accounts configured, so no per-account errors are
		// expected; a cancellation error certainly is not.
		for _, err := range errs {
			if errors.Is(err, context.Canceled) {
				t.Fatalf("a live refresh reported cancellation: %v", err)
			}
		}
	}
}
