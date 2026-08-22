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
	SetUsageSource(nil)
	t.Cleanup(func() { SetUsageSource(nil) })

	if _, err := usageSource(); err == nil {
		t.Fatal("an uninstalled monitor produced a usage source")
	} else if !errors.Is(err, errNoUsageSource) {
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
