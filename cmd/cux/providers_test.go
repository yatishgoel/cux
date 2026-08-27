package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/status"
	"github.com/yatishgoel/cux/internal/usage"
)

// render captures exactly what a user would see.
//
// printProviders takes an io.Writer for this reason: a diagnostic whose
// output can only be checked by swapping os.Stdout is one nobody writes
// assertions for.
func render(s status.Snapshot, warnings []string, refreshed bool) string {
	var b strings.Builder
	printProviders(&b, s, warnings, refreshed)
	return b.String()
}

func twoProviderSnapshot() status.Snapshot {
	reset := time.Date(2026, 8, 27, 18, 0, 0, 0, time.UTC)
	return status.Snapshot{
		TakenAt: time.Date(2026, 8, 27, 10, 0, 0, 0, time.UTC),
		Providers: []status.ProviderStatus{
			{
				Provider: provider.Claude, Installed: status.Unknown, Login: status.Present,
				RuntimeControl: status.ControlFull,
				Accounts: []status.Account{{
					Ref:    provider.AccountRef{Provider: provider.Claude, AccountID: "cl-1", Email: "me@example.test"},
					Active: true,
					Usage: &status.Usage{
						PolledAt: time.Date(2026, 8, 27, 9, 55, 0, 0, time.UTC),
						Windows: []provider.UsageWindow{{
							ID: "five_hour", Label: "5h", Role: provider.WindowDecisive,
							Utilization: 31.5, ResetsAt: &reset,
						}},
					},
				}},
			},
			{
				Provider: provider.Codex, Installed: status.Present, Version: "codex-cli 0.146.0",
				Login: status.Present, RuntimeControl: status.ControlNone,
				ControlNote: "cux can read this installation and cannot drive it",
				Accounts: []status.Account{{
					Ref: provider.AccountRef{
						Provider: provider.Codex, AccountID: "cx-1", WorkspaceID: "ws-1",
						Email: "me@example.test",
					},
				}},
				Capabilities: map[string]provider.Support{
					"hooks":          provider.Supported,
					"remote_control": provider.Unsupported,
				},
				Diagnostics: []status.Diagnostic{{Summary: "usage poll: rejected"}},
			},
		},
	}
}

func TestProvidersRendersBothProvidersAndTheirDifference(t *testing.T) {
	out := render(twoProviderSnapshot(), nil, false)

	for _, want := range []string{"CLAUDE", "CODEX", "codex-cli 0.146.0", "me@example.test", "5h"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not mention %q", want)
		}
	}
	if !strings.Contains(out, "full") || !strings.Contains(out, "none") {
		t.Error("the two providers' runtime control does not appear")
	}
}

// A bare "none" tells a reader nothing about what they can do next.
func TestProvidersNeverPrintsRuntimeControlWithoutItsReason(t *testing.T) {
	out := render(twoProviderSnapshot(), nil, false)

	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "runtime control") && strings.Contains(l, "none") {
			line = l
		}
	}
	if line == "" {
		t.Fatal("Codex's runtime control line is missing")
	}
	if !strings.Contains(line, "cannot drive it") {
		t.Errorf("runtime control printed without its note: %q", line)
	}
}

// Found by running the command against a real Codex login: the poll
// returned 401, the reason was printed two lines below, and this line
// still told the user to run the thing they had just run.
func TestProvidersDoesNotSuggestTheRefreshThatJustRan(t *testing.T) {
	s := twoProviderSnapshot()

	if !strings.Contains(render(s, nil, false), "run `cux providers --refresh`") {
		t.Error("without --refresh, the hint should point at it")
	}
	after := render(s, nil, true)
	if strings.Contains(after, "run `cux providers --refresh`") {
		t.Error("after --refresh, the output still suggests running --refresh")
	}
	if !strings.Contains(after, "see the note below") {
		t.Error("after a failed refresh, nothing points at the reason")
	}
}

// Nothing cux could not determine may render as absent.
func TestProvidersPrintsUnknownRatherThanNothing(t *testing.T) {
	if !strings.Contains(render(twoProviderSnapshot(), nil, false), "unknown") {
		t.Error("an undetermined install state did not render as unknown")
	}
}

// A rejected credential is stated, not shown as a zero reading.
func TestProvidersSaysWhenACredentialWasRejected(t *testing.T) {
	s := twoProviderSnapshot()
	s.Providers[1].Accounts[0].Usage = &status.Usage{
		PolledAt: time.Now().UTC(), AuthExpired: true,
	}
	out := render(s, nil, true)
	if !strings.Contains(out, "rejected this credential") {
		t.Error("an expired credential rendered as an ordinary empty reading")
	}
	if strings.Contains(out, "0.0%") {
		t.Error("a rejected credential rendered as zero usage, which reads as plenty of room")
	}
}

func TestProvidersShowsWarningsAndDiagnostics(t *testing.T) {
	out := render(twoProviderSnapshot(), []string{"a refresh warning"}, true)
	for _, want := range []string{"a refresh warning", "usage poll: rejected"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not carry %q", want)
		}
	}
}

// The JSON is a deliberate shape: every enum is a word, never the int
// behind it. `"installed": 1` would be worse than useless.
func TestProvidersJSONRendersEnumsAsWords(t *testing.T) {
	b, err := json.Marshal(viewOf(twoProviderSnapshot(), nil))
	if err != nil {
		t.Fatal(err)
	}
	out := string(b)
	for _, want := range []string{
		`"installed":"unknown"`, `"installed":"present"`,
		`"runtimeControl":"full"`, `"runtimeControl":"none"`,
		`"hooks":"supported"`, `"remote_control":"unsupported"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("JSON does not contain %s", want)
		}
	}
	if strings.Contains(out, `"installed":1`) || strings.Contains(out, `"installed":0`) {
		t.Error("an enum rendered as its integer")
	}
}

// The key is what keeps two providers' identical-looking accounts apart,
// so a report claiming they are distinct should show what makes them so.
func TestProvidersJSONCarriesDistinctAccountKeys(t *testing.T) {
	v := viewOf(twoProviderSnapshot(), nil)

	var keys []string
	for _, p := range v.Providers {
		for _, a := range p.Accounts {
			if a.Key == "" {
				t.Errorf("%s account carries no key", p.Provider)
			}
			keys = append(keys, a.Key)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("got %d keys, want 2", len(keys))
	}
	// The same email is in both fixtures; the keys must still differ.
	if keys[0] == keys[1] {
		t.Fatalf("two providers' accounts share the key %q", keys[0])
	}
}

// A window's role travels as a word, not a boolean: cux models three
// roles and the middle one is the reason — "deprioritising" is neither
// decisive nor ignored, and a bool would have to lie about it.
func TestProvidersJSONSaysWhatEachWindowMayDecide(t *testing.T) {
	v := viewOf(twoProviderSnapshot(), nil)

	var seen int
	for _, p := range v.Providers {
		for _, a := range p.Accounts {
			if a.Usage == nil {
				continue
			}
			for _, w := range a.Usage.Windows {
				seen++
				if w.Role == "" {
					t.Errorf("window %q carries no role", w.ID)
				}
				if w.ID == "five_hour" && w.Role != "decisive" {
					t.Errorf("five_hour role = %q, want decisive", w.Role)
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no windows were rendered, so this asserts nothing")
	}
}

// A misspelled flag must be refused, not ignored. A stale report printed
// because --refesh was silently dropped is the failure this command
// exists to avoid.
func TestProvidersRefusesAnUnknownFlag(t *testing.T) {
	if _, _, err := parseProvidersArgs([]string{"--refesh"}); err == nil {
		t.Fatal("a misspelled flag was accepted")
	}
	opts, _, err := parseProvidersArgs([]string{"--json", "--refresh"})
	if err != nil {
		t.Fatalf("valid flags refused: %v", err)
	}
	if !opts.asJSON || !opts.refresh {
		t.Errorf("flags not parsed: %+v", opts)
	}
	if _, wantHelp, _ := parseProvidersArgs([]string{"--help"}); !wantHelp {
		t.Error("--help was not recognised")
	}
	for _, flag := range []string{"--json", "--refresh"} {
		if !strings.Contains(providersHelp, flag) {
			t.Errorf("help does not mention %s", flag)
		}
	}
}

// Mandatory: this is the artifact most likely to be pasted into an issue.
func TestProvidersOutputCarriesNoCredentialMaterial(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	seedCodexLoginWithEmail(t, home, "person@example.test")
	t.Setenv("PATH", filepath.Join(home, "nothing"))

	// The premise, asserted rather than assumed.
	b, err := os.ReadFile(filepath.Join(home, "codex-home", "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), statusSecret) {
		t.Fatal("the fixture carries no sentinel, so this test would assert nothing")
	}

	var out strings.Builder
	if code := runProviders(&out, providersOptions{}); code != 0 {
		t.Fatalf("runProviders exited %d", code)
	}
	var jsonOut strings.Builder
	if code := runProviders(&jsonOut, providersOptions{asJSON: true}); code != 0 {
		t.Fatalf("runProviders --json exited %d", code)
	}

	for _, s := range []string{out.String(), jsonOut.String()} {
		for _, needle := range []string{statusSecret, "access-", "refresh-", "eyJ"} {
			if strings.Contains(s, needle) {
				t.Fatalf("credential material reached the report (%d bytes)", len(s))
			}
		}
	}
	// And it did report something, or the sweep proves nothing.
	if !strings.Contains(out.String(), "CODEX") {
		t.Error("the report did not mention Codex, so this asserts nothing")
	}
}

// A provider that is missing or unreadable is an ANSWER, not a failure —
// exiting non-zero would make this unusable in the pipelines people put
// diagnostics in.
func TestProvidersExitsZeroWhenAProviderIsAbsent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("PATH", filepath.Join(home, "nothing"))

	var out strings.Builder
	if code := runProviders(&out, providersOptions{}); code != 0 {
		t.Fatalf("exited %d on a machine with neither provider", code)
	}
	if !strings.Contains(out.String(), "CLAUDE") || !strings.Contains(out.String(), "CODEX") {
		t.Error("both providers should still be reported, as absent")
	}
}

// --- the wiring, which a renderer test cannot reach -------------------

// withProviderSeams swaps the three things runProviders calls out to and
// restores them afterwards.
func withProviderSeams(t *testing.T, snap status.Snapshot, refreshErrs []error) (*int, *int, *int) {
	t.Helper()
	savedRefresh, savedPlain, savedUsage := refreshClaudeUsage, assembleSnapshot, assembleWithUsage
	t.Cleanup(func() {
		refreshClaudeUsage, assembleSnapshot, assembleWithUsage = savedRefresh, savedPlain, savedUsage
	})

	var refreshes, plain, polled int
	refreshClaudeUsage = func() (usage.Cache, []error) {
		refreshes++
		return usage.Cache{}, refreshErrs
	}
	assembleSnapshot = func(context.Context) status.Snapshot { plain++; return snap }
	assembleWithUsage = func(context.Context) status.Snapshot { polled++; return snap }
	return &refreshes, &plain, &polled
}

// Without --refresh nothing may leave the machine.
func TestProvidersWithoutRefreshNeitherRefreshesNorPolls(t *testing.T) {
	isolate(t)
	refreshes, plain, polled := withProviderSeams(t, twoProviderSnapshot(), nil)

	var out strings.Builder
	if code := runProviders(&out, providersOptions{}); code != 0 {
		t.Fatalf("exited %d", code)
	}
	if *refreshes != 0 {
		t.Errorf("refreshed Claude %d times without --refresh", *refreshes)
	}
	if *polled != 0 {
		t.Errorf("polled Codex %d times without --refresh", *polled)
	}
	if *plain != 1 {
		t.Errorf("assembled the snapshot %d times, want 1", *plain)
	}
}

// --refresh must actually poll Codex — the behaviour PROVIDERS-002
// names, which review deleted with the suite still green.
func TestProvidersWithRefreshPollsCodexExactlyOnce(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)
	refreshes, plain, polled := withProviderSeams(t, twoProviderSnapshot(), nil)

	var out strings.Builder
	if code := runProviders(&out, providersOptions{refresh: true}); code != 0 {
		t.Fatalf("exited %d", code)
	}
	if *polled != 1 {
		t.Errorf("polled Codex %d times under --refresh, want exactly 1", *polled)
	}
	if *plain != 0 {
		t.Errorf("also assembled the un-polled snapshot %d times — that is the double-probe bug", *plain)
	}
	if *refreshes != 1 {
		t.Errorf("refreshed Claude %d times, want 1", *refreshes)
	}
}

// A Codex-only machine must not enter the Claude sweep, which creates
// cux's data directory and takes the lock for nothing.
func TestProvidersDoesNotSweepWhenThereAreNoClaudeAccounts(t *testing.T) {
	isolate(t)
	refreshes, _, polled := withProviderSeams(t, twoProviderSnapshot(), nil)

	var out strings.Builder
	runProviders(&out, providersOptions{refresh: true})

	if *refreshes != 0 {
		t.Errorf("swept for Claude %d times with no Claude accounts", *refreshes)
	}
	if *polled != 1 {
		t.Errorf("Codex was polled %d times, want 1 — the gate must not stop Codex", *polled)
	}
}

// A refresh that quietly failed and left stale numbers on screen is
// worse than no refresh.
func TestProvidersShowsRefreshFailures(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)
	withProviderSeams(t, twoProviderSnapshot(), []error{errors.New("token rotation failed")})

	var out strings.Builder
	runProviders(&out, providersOptions{refresh: true})
	if !strings.Contains(out.String(), "token rotation failed") {
		t.Error("a refresh error was swallowed")
	}

	var jsonOut strings.Builder
	runProviders(&jsonOut, providersOptions{refresh: true, asJSON: true})
	var v snapshotView
	if err := json.Unmarshal([]byte(jsonOut.String()), &v); err != nil {
		t.Fatalf("--json did not emit a JSON document: %v", err)
	}
	if len(v.Warnings) == 0 {
		t.Error("the JSON carries no warning for a failed refresh")
	}
}

// --- rendering details the reviewer showed were unpinned --------------

func TestProvidersMarksTheActiveAccount(t *testing.T) {
	out := render(twoProviderSnapshot(), nil, false)

	var claudeLine string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "me@example.test") && strings.Contains(l, "cl-1") {
			claudeLine = l
		}
	}
	if claudeLine == "" {
		t.Fatal("the Claude account line is missing")
	}
	if !strings.Contains(claudeLine, "*") {
		t.Errorf("the active account carries no marker: %q", claudeLine)
	}
}

func TestProvidersShowsTheWorkspaceAndShortensLongIds(t *testing.T) {
	s := twoProviderSnapshot()
	s.Providers[1].Accounts[0].Ref.AccountID = "user-0123456789abcdefghij"
	out := render(s, nil, false)

	if !strings.Contains(out, "workspace") {
		t.Error("the workspace is not shown")
	}
	if strings.Contains(out, "user-0123456789abcdefghij") {
		t.Error("a long id was printed in full rather than shortened")
	}
	if !strings.Contains(out, "…") {
		t.Error("no id was shortened")
	}
}

func TestProvidersOrdersProbedFeaturesDeterministically(t *testing.T) {
	s := twoProviderSnapshot()
	s.Providers[1].Capabilities = map[string]provider.Support{
		"zeta": provider.Supported, "alpha": provider.Supported, "mid": provider.Unsupported,
	}
	first := render(s, nil, false)
	for i := 0; i < 8; i++ {
		if got := render(s, nil, false); got != first {
			t.Fatalf("feature order is not stable across runs")
		}
	}
	// Only the feature block: "mid" occurs inside ordinary prose
	// elsewhere in the report, and matching that would compare the wrong
	// positions.
	var names []string
	inBlock := false
	for _, l := range strings.Split(first, "\n") {
		if strings.Contains(l, "probed features") {
			inBlock = true
			continue
		}
		if !inBlock {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 2 {
			break
		}
		names = append(names, f[0])
	}
	want := []string{"alpha", "mid", "zeta"}
	if len(names) != len(want) {
		t.Fatalf("read features %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("features are not sorted: %v", names)
		}
	}
}

// A window cux has no rule for must say so, not claim to be decisive.
func TestProvidersJSONReportsIgnoredWindowsHonestly(t *testing.T) {
	s := twoProviderSnapshot()
	s.Providers[1].Accounts[0].Usage = &status.Usage{
		PolledAt: time.Now().UTC(),
		Windows: []provider.UsageWindow{
			{ID: "primary", Label: "5h", Role: provider.WindowIgnored, Utilization: 42.5},
		},
	}
	v := viewOf(s, nil)

	var codexWindow windowView
	for _, p := range v.Providers {
		if p.Provider != "codex" {
			continue
		}
		codexWindow = p.Accounts[0].Usage.Windows[0]
	}
	if codexWindow.Role != "ignored" {
		t.Errorf("a Codex window's role = %q, want ignored — every Codex window is, this phase", codexWindow.Role)
	}
	if codexWindow.Utilization != 42.5 {
		t.Errorf("utilization = %v, want 42.5 — the single most important number in the view",
			codexWindow.Utilization)
	}
}

// A consumer that has to tell "no providers" from "the field was
// missing" is one this command created work for.
func TestProvidersJSONNeverEmitsNullSlices(t *testing.T) {
	v := viewOf(status.Snapshot{
		TakenAt: time.Now().UTC(),
		Providers: []status.ProviderStatus{
			{Provider: provider.Codex, Installed: status.Absent},
		},
	}, nil)
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"accounts":null`) {
		t.Error("a provider with no accounts emitted a null slice")
	}
	if strings.Contains(string(b), `"providers":null`) {
		t.Error("an empty snapshot emitted a null providers slice")
	}
}

// Provider-supplied identity text is decoded from an unsigned JWT and
// must not be able to drive a terminal.
func TestProvidersNeutralisesHostileIdentityText(t *testing.T) {
	hostile := "a\x1b[2J\x1b]0;PWNED\x07b" + strings.Repeat("X", 400)
	s := twoProviderSnapshot()
	s.Providers[1].Accounts[0].Ref.Email = hostile
	s.Providers[1].Accounts[0].Ref.AccountID = hostile
	s.Providers[1].Version = hostile

	out := render(s, nil, false)
	for _, bad := range []string{"\x1b[2J", "\x1b]0;", "\x07"} {
		if strings.Contains(out, bad) {
			t.Errorf("a terminal control sequence (%q) survived into the report", bad)
		}
	}
	if strings.Contains(out, strings.Repeat("X", 400)) {
		t.Error("an unbounded identity string was printed in full")
	}
}

// Every provider gets an `accounts` line, whatever the count.
//
// This regressed once during review churn: a provider WITH accounts
// printed them under no label while a provider without them printed
// "accounts none", so the two read as different kinds of answer rather
// than one field with different values. Pinned because it came back.
func TestProvidersAlwaysLabelsTheAccountCount(t *testing.T) {
	out := render(twoProviderSnapshot(), nil, false)

	var labels []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "accounts") {
			labels = append(labels, strings.TrimSpace(l))
		}
	}
	if len(labels) != 2 {
		t.Fatalf("got %d accounts lines, want one per provider: %v", len(labels), labels)
	}
	// Both providers in the fixture have exactly one account.
	for _, l := range labels {
		if !strings.Contains(l, "1") {
			t.Errorf("accounts line does not carry the count: %q", l)
		}
	}

	// And the empty case still says "none" rather than "0".
	empty := status.Snapshot{
		TakenAt: time.Now().UTC(),
		Providers: []status.ProviderStatus{
			{Provider: provider.Codex, Installed: status.Absent},
		},
	}
	if !strings.Contains(render(empty, nil, false), "none") {
		t.Error("a provider with no accounts did not say none")
	}
}
