package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// probeWith points CUX_CODEX_BIN at a fake answering with the given
// script. Reuses detect_test.go's fakeCodex: one fixture builder, so a
// change to how the fake is made cannot leave half the package testing
// something else.
//
// No real Codex is involved anywhere in this file.
func probeWith(t *testing.T, script string) {
	t.Helper()
	t.Setenv(EnvBin, fakeCodex(t, script))
}

// realTable is the shape 0.146.0 actually prints: whitespace-aligned
// columns whose middle field contains a space.
const realTable = `apply_patch_freeform                 removed            false
apps                                 stable             true
artifact                             under development  false
browser_use                          stable             true
chronicle                            under development  false
code_mode_host                       stable             true
hooks                                stable             true
legacy_thing                         deprecated         false
remote_control                       experimental       false
sandbox_v2                           stable             false
`

func TestTheRealTableShapeIsParsed(t *testing.T) {
	got, err := parseFeatures(realTable)
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if len(got) != 10 {
		t.Fatalf("parsed %d rows, want 10", len(got))
	}

	byName := map[string]Feature{}
	for _, f := range got {
		byName[f.Name] = f
	}
	for _, want := range []Feature{
		{Name: "apps", Stage: StageStable, RawStage: "stable", Enabled: true},
		{Name: "apply_patch_freeform", Stage: StageRemoved, RawStage: "removed", Enabled: false},
		{Name: "legacy_thing", Stage: StageDeprecated, RawStage: "deprecated", Enabled: false},
		{Name: "remote_control", Stage: StageExperimental, RawStage: "experimental", Enabled: false},
		{Name: "sandbox_v2", Stage: StageStable, RawStage: "stable", Enabled: false},
	} {
		if got := byName[want.Name]; got != want {
			t.Errorf("%s = %+v, want %+v", want.Name, got, want)
		}
	}
}

// "under development" contains a space. A three-way split silently
// mis-parses 30 of the 100 rows on 0.146.0 — the single most likely way
// to get this wrong.
func TestAStageContainingASpaceIsNotSplit(t *testing.T) {
	got, err := parseFeatures(realTable)
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	for _, f := range got {
		if f.Name != "artifact" && f.Name != "chronicle" {
			continue
		}
		if f.Stage != StageUnderDevelopment {
			t.Errorf("%s stage = %v (raw %q), want under development", f.Name, f.Stage, f.RawStage)
		}
		if f.RawStage != "under development" {
			t.Errorf("%s raw stage = %q, want the whole phrase", f.Name, f.RawStage)
		}
	}
}

// A stage invented by a future Codex must not land on whichever stage
// happens to be first, and must never read as stable.
func TestAStageCuxHasNeverSeenIsNotGuessedAt(t *testing.T) {
	got, err := parseFeatures("preview_thing   limited preview   true\n")
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("parsed %d rows, want 1", len(got))
	}
	f := got[0]
	if f.Stage != StageUnrecognised {
		t.Errorf("stage = %v, want StageUnrecognised", f.Stage)
	}
	if f.RawStage != "limited preview" {
		t.Errorf("raw stage = %q, want it kept verbatim so cux can say what it saw", f.RawStage)
	}
	if s := f.Support(); s != provider.Unresolved {
		t.Errorf("support = %v, want Unresolved — an unknown stage is not an answer", s)
	}
}

// The mapping, stated honestly. Experimental and under-development are
// present in the binary but are not what it promises, and a swap must
// not be built on something that may vanish next release.
func TestEveryStageMapsWithoutFlattery(t *testing.T) {
	cases := []struct {
		stage   Stage
		enabled bool
		want    provider.Support
	}{
		{StageStable, true, provider.Supported},
		{StageStable, false, provider.ConfigGated},
		{StageExperimental, true, provider.ConfigGated},
		{StageUnderDevelopment, true, provider.ConfigGated},
		{StageDeprecated, true, provider.ConfigGated},
		{StageRemoved, false, provider.Unsupported},
		{StageRemoved, true, provider.Unsupported},
		{StageUnrecognised, true, provider.Unresolved},
	}
	for _, c := range cases {
		f := Feature{Stage: c.stage, Enabled: c.enabled}
		if got := f.Support(); got != c.want {
			t.Errorf("stage=%v enabled=%v -> %v, want %v", c.stage, c.enabled, got, c.want)
		}
	}

	// The load-bearing half: nothing outside stable-and-enabled may
	// answer Supported, whatever else changes.
	for _, c := range cases {
		f := Feature{Stage: c.stage, Enabled: c.enabled}
		stableAndOn := c.stage == StageStable && c.enabled
		if !stableAndOn && f.Support() == provider.Supported {
			t.Errorf("stage=%v enabled=%v answered Supported", c.stage, c.enabled)
		}
	}
}

// A removed feature that config still reports as enabled is still gone.
func TestARemovedFeatureIsUnsupportedEvenWhenEnabled(t *testing.T) {
	f := Feature{Name: "collaboration_modes", Stage: StageRemoved, Enabled: true}
	if got := f.Support(); got != provider.Unsupported {
		t.Errorf("support = %v, want Unsupported", got)
	}
}

// The whole point: a probe that could not run must not look like a
// capability that is genuinely absent.
func TestAFailedProbeIsUnresolvedNotUnsupported(t *testing.T) {
	cases := map[string]string{
		"non-zero exit": "exit 3",
		"empty output":  "exit 0",
		"only garbage":  "echo 'not a table at all'",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			probeWith(t, body)

			got, err := Capabilities(context.Background(), []string{"hooks", "apps"})
			if err == nil {
				t.Fatal("a failed probe reported success")
			}
			for _, cap := range []string{"hooks", "apps"} {
				if got[cap] != provider.Unresolved {
					t.Errorf("%s = %v, want Unresolved — cux could not ask, which is not the same as no",
						cap, got[cap])
				}
			}
		})
	}
}

func TestAnAbsentBinaryIsUnresolvedNotUnsupported(t *testing.T) {
	t.Setenv(EnvBin, "")
	t.Setenv("PATH", t.TempDir())

	got, err := Capabilities(context.Background(), []string{"hooks"})
	if err == nil {
		t.Fatal("an absent binary reported success")
	}
	if got["hooks"] != provider.Unresolved {
		t.Errorf("hooks = %v, want Unresolved", got["hooks"])
	}
}

// A feature the probe ANSWERED about and does not list is a real no.
// Conflating that with a failed probe throws away the distinction the
// whole slice exists to preserve.
func TestAFeatureTheBinaryDoesNotListIsAGenuineNo(t *testing.T) {
	probeWith(t, "cat <<'TABLE'\n"+realTable+"TABLE")

	got, err := Capabilities(context.Background(), []string{"hooks", "no_such_feature"})
	if err != nil {
		t.Fatalf("probing: %v", err)
	}
	if got["hooks"] != provider.Supported {
		t.Errorf("hooks = %v, want Supported", got["hooks"])
	}
	if got["no_such_feature"] != provider.Unsupported {
		t.Errorf("no_such_feature = %v, want Unsupported — the binary answered", got["no_such_feature"])
	}
}

// A partly-readable table is reported as partial. A caller told "42
// features" when the binary listed 100 would draw conclusions from a
// table it does not know is incomplete.
func TestAPartlyUnreadableTableIsReportedNotSilentlyHalved(t *testing.T) {
	mixed := "apps   stable   true\nbroken row with no state\nhooks   stable   true\n"

	got, err := parseFeatures(mixed)
	if err == nil {
		t.Fatal("a partly unreadable table was reported as clean")
	}
	if len(got) != 2 {
		t.Fatalf("parsed %d rows, want the 2 readable ones", len(got))
	}
	if !strings.Contains(err.Error(), "1 of 3") {
		t.Errorf("err = %v, want it to say how much was lost", err)
	}
}

// Without a trailing true/false there is no way to know where the stage
// ends, so the row must not be guessed at.
func TestARowWithNoStateIsRefusedRatherThanGuessed(t *testing.T) {
	if _, err := parseFeatures("apps   stable   maybe\n"); err == nil {
		t.Fatal("a row with no readable state was accepted")
	}
}

// The probe's own deadline is pinned by CODEXDETECT-004/009 against the
// shared run helper. What is specific here is that Features passes the
// CALLER's context through rather than swallowing it — a capability
// probe that ignores a 300ms budget is a probe that hangs a status
// command.
func TestAHungProbeHonoursTheCallersDeadline(t *testing.T) {
	probeWith(t, "sleep 30")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := Features(ctx)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a hung probe returned success")
	}
	if elapsed >= probeTimeout {
		t.Errorf("took %v — the caller's %v deadline was ignored in favour of the probe's own %v",
			elapsed, 300*time.Millisecond, probeTimeout)
	}
	if !strings.Contains(err.Error(), "cancelled by the caller") {
		t.Errorf("err = %v, want it to name whose deadline ended the probe", err)
	}
}

// `codex features enable|disable` WRITE config.toml, and --enable /
// --disable exist as options on `list` itself. The argv must be
// incapable of naming them — enforced, not remembered.
func TestTheProbeCanOnlyEverRunFeaturesList(t *testing.T) {
	if got := strings.Join(featuresArgv, " "); got != "features list" {
		t.Fatalf("argv = %q, want exactly %q", got, "features list")
	}
	for _, forbidden := range []string{"enable", "disable", "--enable", "--disable", "-c", "--config"} {
		for _, arg := range featuresArgv {
			if arg == forbidden {
				t.Errorf("argv contains the mutating argument %q", forbidden)
			}
		}
	}
}

// What the fake is actually asked, byte for byte. The constant above
// says what cux intends; this says what it does.
func TestTheProbeAsksForNothingButFeaturesList(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	path := filepath.Join(dir, "codex")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\ncat <<'TABLE'\n%sTABLE\n", record, realTable)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fake: %v", err)
	}
	t.Setenv(EnvBin, path)

	if _, err := Features(context.Background()); err != nil {
		t.Fatalf("probing: %v", err)
	}

	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("reading the recorded argv: %v", err)
	}
	got := strings.Fields(string(b))
	if len(got) != 2 || got[0] != "features" || got[1] != "list" {
		t.Fatalf("the probe ran %v, want exactly [features list]", got)
	}
}

// The probe must not reach the network, bind a socket, start an
// app-server, or authenticate. A fake that would notice is the only
// honest way to assert it from here.
func TestTheProbeNeitherReadsStdinNorNeedsAuth(t *testing.T) {
	probeWith(t, "if [ -t 0 ]; then echo 'tty stdin' >&2; exit 9; fi\n"+
		"if [ -n \"$CODEX_API_KEY\" ]; then echo 'used ambient auth' >&2; exit 8; fi\n"+
		"cat <<'TABLE'\n"+realTable+"TABLE")

	got, err := Features(context.Background())
	if err != nil {
		t.Fatalf("probing: %v", err)
	}
	if len(got) != 10 {
		t.Errorf("parsed %d rows, want 10", len(got))
	}
}

// Output is bounded, like every other probe in this package.
func TestProbeOutputIsBounded(t *testing.T) {
	probeWith(t, "yes 'flood   stable   true' | head -c 400000")

	got, err := Features(context.Background())
	if err != nil && len(got) == 0 {
		t.Fatalf("probing: %v", err)
	}
	// maxProbeOutput is 64 KiB and each row is ~25 bytes, so an unbounded
	// read would yield far more than this.
	if len(got) > maxProbeOutput/10 {
		t.Errorf("parsed %d rows from a flooding child — output is not bounded", len(got))
	}
}

func TestNamesAreSortedForStableDiagnostics(t *testing.T) {
	got := Names([]Feature{{Name: "zeta"}, {Name: "alpha"}, {Name: "mid"}})
	want := []string{"alpha", "mid", "zeta"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Names = %v, want %v", got, want)
		}
	}
}

// No Codex at all is errNotInstalled. A CUX_CODEX_BIN naming something
// unusable is NOT — that distinction was a 6A review fix, and reporting
// a typo'd override as "no Codex installed" is a silent lie.
func TestNoCodexAtAllIsDistinguishableFromABadOverride(t *testing.T) {
	t.Setenv(EnvBin, "")
	t.Setenv("PATH", t.TempDir())

	_, err := Features(context.Background())
	if !errors.Is(err, errNotInstalled) {
		t.Fatalf("err = %v, want errNotInstalled", err)
	}

	t.Setenv(EnvBin, filepath.Join(t.TempDir(), "nope"))
	_, err = Features(context.Background())
	if err == nil {
		t.Fatal("an unusable override reported success")
	}
	if errors.Is(err, errNotInstalled) {
		t.Errorf("err = %v — a bad override was reported as no Codex installed", err)
	}
}
