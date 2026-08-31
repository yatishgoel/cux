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
	// A fake binary is spawned and waited for, so the probe's
	// production 5s deadline would also be measuring how busy the
	// machine is. See stretchProbeTimeout.
	stretchProbeTimeout(t)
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
		// Present in the binary, not promised by it. Support records
		// what cux may build on, and an already-enabled experimental
		// feature is not waiting on configuration — calling it
		// ConfigGated said two false things at once.
		{StageExperimental, true, provider.Unsupported},
		{StageExperimental, false, provider.Unsupported},
		{StageUnderDevelopment, true, provider.Unsupported},
		{StageDeprecated, true, provider.Unsupported},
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

// `codex features enable` and `codex features disable` WRITE
// config.toml; `--config`/-c overrides any setting; `--enable` and
// `--disable` exist as options on `list` itself. Every one of them is
// one token away from an argv that is already correct.
//
// So the guard is not "the constant looks right". It is that run itself
// refuses an argv nobody vouched for, before exec. Review proved the
// previous arrangement — a comment plus a test inspecting the constant —
// stayed green while a one-line edit ran `features enable` on every
// probe.
func TestRunRefusesAnyArgvNobodyVouchedFor(t *testing.T) {
	// The fake records that it ran at all. The refusal has to happen
	// BEFORE exec — a guard that lets the child start and then discards
	// its output has already written the user's config.toml.
	ran := filepath.Join(t.TempDir(), "ran")
	path := fakeCodex(t, "echo \"$*\" >> "+ran+"\necho ok")
	didRun := func() bool {
		_, err := os.Stat(ran)
		return err == nil
	}

	for _, argv := range [][]string{
		{"features", "enable", "hooks"},
		{"features", "disable", "hooks"},
		{"features", "list", "--enable", "hooks"},
		{"login"},
		{"logout"},
		{"app-server"},
		{"-c", "cli_auth_credentials_store=keyring"},
		{"features"},
		{},
	} {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			out, err := run(context.Background(), path, argv...)
			if err == nil {
				t.Fatalf("run(%v) was allowed, output %q", argv, out)
			}
			if !strings.Contains(err.Error(), "refusing to run") {
				t.Errorf("err = %v, want a refusal", err)
			}
			if didRun() {
				b, _ := os.ReadFile(ran)
				t.Fatalf("the binary was executed before the refusal, with %q", strings.TrimSpace(string(b)))
			}
		})
	}

	// And the two that ARE vouched for still work, or the whitelist has
	// achieved safety by refusing everything.
	for _, argv := range [][]string{{"--version"}, {"features", "list"}} {
		if _, err := run(context.Background(), path, argv...); err != nil {
			t.Errorf("run(%v) was refused: %v", argv, err)
		}
	}
	if !didRun() {
		t.Error("no argv reached the binary at all — the whitelist refuses everything")
	}
}

// The whitelist must not quietly acquire a mutating entry.
func TestTheWhitelistNamesOnlyReadOnlyProbes(t *testing.T) {
	want := map[string]bool{"--version": true, "features list": true}
	if len(allowedProbes) != len(want) {
		t.Fatalf("allowedProbes = %v, want exactly %v", allowedProbes, want)
	}
	for argv := range allowedProbes {
		if !want[argv] {
			t.Errorf("allowedProbes gained %q — adding one is deliberate and this is where it is noticed", argv)
		}
		for _, forbidden := range []string{"enable", "disable", "--config", "-c", "login", "logout", "app-server"} {
			if strings.Contains(argv, forbidden) {
				t.Errorf("allowedProbes entry %q contains the mutating token %q", argv, forbidden)
			}
		}
	}
	if got := strings.Join(featuresArgv, " "); !allowedProbes[got] {
		t.Errorf("featuresArgv is %q, which the whitelist does not allow", got)
	}
}

// What the fake is actually asked, byte for byte. The constant above
// says what cux intends; this says what it does.
func TestTheProbeAsksForNothingButFeaturesList(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "argv")
	path := filepath.Join(dir, "codex")
	// APPENDS. A truncating redirect keeps only the last invocation, so
	// a probe that ran `features enable` and then `features list` looked
	// identical to one that ran only `list` — review proved exactly that
	// sabotage green against the earlier version of this test.
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\ncat <<'TABLE'\n%sTABLE\n", record, realTable)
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
	var invocations []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line != "" {
			invocations = append(invocations, line)
		}
	}
	if len(invocations) != 1 {
		t.Fatalf("the binary was run %d times: %v — a capability probe runs once",
			len(invocations), invocations)
	}
	if invocations[0] != "features list" {
		t.Fatalf("the probe ran %q, want exactly %q", invocations[0], "features list")
	}
}

// The probe reads no stdin and carries no credentials.
//
// The credential half asserted a property nothing implemented until
// review set CODEX_API_KEY and watched it fail: the child inherited the
// parent's environment wholesale, and the test passed only because the
// developer's shell happened not to export the variable. That is worse
// than no test — it is a green check on an absent guarantee, on the one
// machine population that has Codex installed.
func TestTheProbeNeitherReadsStdinNorCarriesCredentials(t *testing.T) {
	// Exported here on purpose: the test must fail without the filter.
	t.Setenv("CODEX_API_KEY", "sk-must-not-be-inherited")
	t.Setenv("OPENAI_API_KEY", "sk-must-not-be-inherited")

	probeWith(t, "if [ -t 0 ]; then echo 'tty stdin' >&2; exit 9; fi\n"+
		"if [ -n \"$CODEX_API_KEY\" ] || [ -n \"$OPENAI_API_KEY\" ]; then\n"+
		"  echo 'inherited ambient credentials' >&2; exit 8\nfi\n"+
		"if [ -z \"$PATH\" ]; then echo 'lost PATH' >&2; exit 7; fi\n"+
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

// The defect this slice exists to prevent, produced by the function
// whose doc promises otherwise: with a partly-unreadable table, a name
// whose row was the unreadable one is ABSENT from the parsed set, and
// reporting absence as Unsupported says "this binary does not have it"
// when the truth is "cux could not read that row".
func TestAPartialTableDoesNotDemoteUnansweredFeatures(t *testing.T) {
	// hooks' row is the unreadable one.
	probeWith(t, "cat <<'TABLE'\napps   stable   true\nhooks   stable   MAYBE\nTABLE")

	got, err := Capabilities(context.Background(), []string{"apps", "hooks", "never_existed"})
	if err == nil {
		t.Fatal("a partial table was reported as clean")
	}
	if got["apps"] != provider.Supported {
		t.Errorf("apps = %v, want Supported — its row was readable", got["apps"])
	}
	if got["hooks"] != provider.Unresolved {
		t.Errorf("hooks = %v, want Unresolved — its row is the one cux could not read", got["hooks"])
	}
	// And a name absent from an INCOMPLETE table is equally unresolved:
	// cux cannot tell "not there" from "in the row I lost".
	if got["never_existed"] != provider.Unresolved {
		t.Errorf("never_existed = %v, want Unresolved while the table is partial", got["never_existed"])
	}
}

// A column header is an ordinary thing for a table command to grow.
// Reporting it forever would have every consumer discard a good answer
// because Codex added a caption.
func TestALeadingHeaderRowIsToleratedWithoutHidingRealDamage(t *testing.T) {
	withHeader := "NAME                STAGE     ENABLED\napps   stable   true\nhooks   stable   true\n"
	got, err := parseFeatures(withHeader)
	if err != nil {
		t.Fatalf("a header row was reported as damage: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("parsed %d rows, want 2", len(got))
	}

	// Narrow on purpose: a broken first row alongside any other failure
	// is still reported, so the tolerance cannot swallow real damage.
	_, err = parseFeatures(withHeader + "broken row\n")
	if err == nil {
		t.Error("a header plus a genuinely broken row was reported as clean")
	}
}

// Names and stages both reach diagnostics, so a hostile or merely broken
// binary must not be able to repaint a terminal through either.
func TestNeitherColumnCanRepaintTheTerminal(t *testing.T) {
	got, err := parseFeatures("\x1b[2J\x1b[Hpwned   \x1b[31mstable\x1b[0m   true\n")
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("parsed %d rows, want 1", len(got))
	}
	for label, s := range map[string]string{"name": got[0].Name, "stage": got[0].RawStage} {
		if strings.ContainsRune(s, 0x1b) {
			t.Errorf("a raw escape byte survived in the %s column", label)
		}
	}
}

// The counts quoted in the doc comments and the inventory are stated as
// fact. This is what backs them: real output from the installed 0.146.0,
// captured read-only, so a future release cannot make those numbers
// stale without something failing.
func TestTheRecordedCountsMatchRealOutput(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "codex-features-0.146.0.txt"))
	if err != nil {
		t.Fatalf("reading the golden table: %v", err)
	}
	got, err := parseFeatures(string(b))
	if err != nil {
		t.Fatalf("real output did not parse cleanly: %v", err)
	}
	if len(got) != 100 {
		t.Errorf("parsed %d features from 0.146.0, want the 100 recorded", len(got))
	}

	byStage := map[string]int{}
	removedButEnabled := 0
	for _, f := range got {
		byStage[f.RawStage]++
		if f.Stage == StageUnrecognised {
			t.Errorf("real output carries a stage cux does not recognise: %q", f.RawStage)
		}
		if f.Stage == StageRemoved && f.Enabled {
			removedButEnabled++
		}
	}
	want := map[string]int{
		"stable": 33, "removed": 32, "under development": 30,
		"deprecated": 3, "experimental": 2,
	}
	for stage, n := range want {
		if byStage[stage] != n {
			t.Errorf("stage %q: %d features, want the %d recorded", stage, byStage[stage], n)
		}
	}
	// The mapping's sharp edge, and the reason removed beats enabled:
	// 8% of this table says "gone" and "on" at the same time.
	if removedButEnabled != 8 {
		t.Errorf("%d features are removed-but-enabled, want the 8 recorded", removedButEnabled)
	}
	// Named individually because CODEXCAP-004 cites them.
	for _, name := range []string{"steer", "tui_app_server", "sqlite", "collaboration_modes"} {
		found := false
		for _, f := range got {
			if f.Name == name && f.Stage == StageRemoved && f.Enabled {
				found = true
			}
		}
		if !found {
			t.Errorf("%s is cited as removed-but-enabled and is not", name)
		}
	}
}

// The default arm of Support exists for a Stage added without a case.
// Iterating only the named stages never enters it, so the comment saying
// it answers Unresolved was unpinned — and review showed replacing it
// with `return provider.Supported` left the suite green.
func TestAStageWithNoCaseAtAllAnswersUnresolved(t *testing.T) {
	future := Feature{Name: "from_a_later_codex", Stage: StageRemoved + 1, Enabled: true}
	if got := future.Support(); got != provider.Unresolved {
		t.Errorf("a Stage with no case answered %v, want Unresolved", got)
	}
}
