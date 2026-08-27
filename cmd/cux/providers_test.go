package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/status"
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
