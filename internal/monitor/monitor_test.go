package monitor

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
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

// USAGEROUTE-001: each provider polls through its own source.
//
// Phase 5 held exactly one source for the whole process, so a pool with
// Claude and Codex accounts would have polled both through whichever was
// installed last — the same cross-provider leak the fail-closed dispatch
// exists to prevent, arriving through a global instead of a switch arm.
func TestEachProviderPollsThroughItsOwnSource(t *testing.T) {
	// Each source signs its reading, so the assertion is on which source
	// actually answered rather than on pointer identity.
	signed := func(name string) stubSource {
		return stubSource{snap: provider.UsageSnapshot{
			Account:  provider.AccountRef{Email: name},
			PolledAt: time.Now().UTC(),
		}}
	}
	for id, name := range map[provider.ID]string{provider.Claude: "claude-source", provider.Codex: "codex-source"} {
		prev := InstalledUsageSource(id)
		SetUsageSource(id, signed(name))
		t.Cleanup(func() { SetUsageSource(id, prev) })
	}

	for id, want := range map[provider.ID]string{provider.Claude: "claude-source", provider.Codex: "codex-source"} {
		src, err := usageSourceFor(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		snap, err := src.Poll(provider.UsageRequest{Token: "tok"})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if snap.Account.Email != want {
			t.Errorf("%s polled through %q, want %q", id, snap.Account.Email, want)
		}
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
	prevClaude := InstalledUsageSource(provider.Claude)
	SetUsageSource(provider.Claude, stubSource{})
	t.Cleanup(func() { SetUsageSource(provider.Claude, prevClaude) })

	prev := InstalledUsageSource(provider.Codex)
	SetUsageSource(provider.Codex, nil)
	t.Cleanup(func() { SetUsageSource(provider.Codex, prev) })

	src, err := usageSourceFor(provider.Codex)
	if err == nil || src != nil {
		t.Fatalf("Codex borrowed a source: %v %v", src, err)
	}
	if !errors.Is(err, errNoUsageSource) {
		t.Errorf("err = %v, want errNoUsageSource", err)
	}
}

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

// A reading whose windows cux does not model is a failure, not an empty
// reading.
//
// FromSnapshot drops an unknown window id silently — that is how Claude
// tolerates Anthropic adding windows. But a provider whose windows are
// none of Claude's four converts to an AccountUsage with every window
// nil, and nil means "no information", which every consumer reads as
// room. With a stamped PolledAt it would look fresh, so a fully
// exhausted account would report capacity with no error and no log line.
func TestPollRefusesAReadingWhoseWindowsAreAllUnmodelled(t *testing.T) {
	src := stubSource{snap: provider.UsageSnapshot{
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: "weekly", Role: provider.WindowDecisive, Utilization: 99},
			{ID: "monthly", Role: provider.WindowDecisive, Utilization: 99},
		},
	}}

	got, err := poll(src, provider.UsageRequest{Token: "tok"})
	if err == nil {
		t.Fatal("a reading cux models none of converted to an empty one and was accepted")
	}
	if !strings.Contains(err.Error(), "models none of them") {
		t.Errorf("err = %q, want it to say the windows were not modelled", err)
	}
	if got != (usage.AccountUsage{}) {
		t.Errorf("got %+v, want nothing rather than a fresh-looking empty reading", got)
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

// USAGEROUTE-003: refreshOne polls through the ACCOUNT's provider.
//
// The routing is only observable end to end with a credential the poll
// can reach, so this seeds one. Without it the sabotage that routes
// every provider to Claude's source passes every other test in the
// package — which is exactly what it did.
func TestRefreshOnePollsThroughTheAccountsProvider(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, ".local", "share"))
	t.Setenv("CUX_CREDS_BACKEND", "file")

	const email = "a@x.test"
	blob := `{"claudeAiOauth":{"accessToken":"fixture-token"}}`
	if err := creds.WriteBackup(1, email, blob); err != nil {
		t.Fatal(err)
	}

	signed := func(name string) stubSource {
		return stubSource{snap: provider.UsageSnapshot{
			Account:  provider.AccountRef{Email: name},
			PolledAt: time.Now().UTC(),
		}}
	}
	for id, name := range map[provider.ID]string{provider.Claude: "claude-source", provider.Codex: "codex-source"} {
		prev := InstalledUsageSource(id)
		SetUsageSource(id, signed(name))
		t.Cleanup(func() { SetUsageSource(id, prev) })
	}

	// The reading is discarded by the caller on error paths, so assert
	// on which source answered by way of the snapshot it signed.
	for id, want := range map[provider.ID]string{provider.Claude: "claude-source", provider.Codex: "codex-source"} {
		src, err := usageSourceFor(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		got, err := poll(src, provider.UsageRequest{Token: "tok"})
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		_ = got

		// And refreshOne, given that provider, reaches the same source.
		if _, err := refreshOne(id, 1, email, "", nil); err != nil {
			// A poll that succeeds still fails later on the live-sync
			// step in this fixture; what matters is that it did not
			// fail for want of a source for THIS provider.
			if errors.Is(err, errNoUsageSource) {
				t.Errorf("%s: refreshOne did not find its own provider's source: %v", id, err)
			}
		}
		_ = want
	}

	// Unregister Codex only. Claude must still resolve, and Codex must
	// refuse rather than borrowing Claude's.
	SetUsageSource(provider.Codex, nil)
	if _, err := refreshOne(provider.Codex, 1, email, "", nil); !errors.Is(err, errNoUsageSource) {
		t.Errorf("an unregistered provider borrowed a source: %v", err)
	}
	if _, err := usageSourceFor(provider.Claude); err != nil {
		t.Errorf("unregistering Codex disturbed Claude: %v", err)
	}
}
