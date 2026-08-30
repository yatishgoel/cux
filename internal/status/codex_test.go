package status

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

const secret = "SENTINEL-SECRET-MUST-NOT-APPEAR-9f3c"

// noCodex points every lookup at somewhere empty, so these tests behave
// on a machine with Codex installed exactly as they do on CI without it.
func noCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(codex.EnvBin, "")
	t.Setenv("PATH", filepath.Join(dir, "nothing"))
	t.Setenv(codex.EnvHome, filepath.Join(dir, "no-home"))
	return dir
}

// fakeBin writes a stand-in for the codex binary.
func fakeBin(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	p := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAMachineWithNoCodexReportsAbsentNotUnknown(t *testing.T) {
	noCodex(t)

	got := NewCodexReporter().Report(context.Background())

	if got.Provider != provider.Codex {
		t.Errorf("provider = %q, want codex", got.Provider)
	}
	if got.Installed != Absent {
		t.Errorf("Installed = %v, want Absent — nothing on PATH is a real answer", got.Installed)
	}
	if got.Login != Absent {
		t.Errorf("Login = %v, want Absent", got.Login)
	}
	if len(got.Diagnostics) != 0 {
		t.Errorf("a clean absence produced diagnostics: %v", got.Diagnostics)
	}
}

// A broken override is NOT "no Codex". Reporting it as absent is the
// silent lie 6A's review already caught once, one layer up.
func TestAnUnreadableBinaryIsUnknownNotAbsent(t *testing.T) {
	dir := noCodex(t)
	t.Setenv(codex.EnvBin, filepath.Join(dir, "typo-in-the-path"))

	got := NewCodexReporter().Report(context.Background())

	if got.Installed != Unknown {
		t.Errorf("Installed = %v, want Unknown — a bad override is not an absent binary", got.Installed)
	}
	if len(got.Diagnostics) == 0 {
		t.Error("cux could not tell whether Codex is installed and said nothing about why")
	}
}

// Silence must not read as capability, and this is where it would.
func TestCodexAlwaysStatesThatCuxCannotDriveIt(t *testing.T) {
	noCodex(t)

	got := NewCodexReporter().Report(context.Background())

	if got.RuntimeControl != ControlNone {
		t.Errorf("RuntimeControl = %v, want ControlNone", got.RuntimeControl)
	}
	if strings.TrimSpace(got.ControlNote) == "" {
		t.Fatal("no reason was given, so a reader must infer it from silence")
	}
	// What cux can do, and -- the part that matters -- what it still
	// cannot. Phase 8 made "cannot drive it" false: cux starts an
	// app-server and enumerates threads now. The two things it must
	// still disclaim are the two status.go routes off Has.
	for _, want := range []string{"read", "swapping", "resuming"} {
		if !strings.Contains(got.ControlNote, want) {
			t.Errorf("the note %q does not say what cux can and cannot do", got.ControlNote)
		}
	}
}

// With no binary to ask, every capability is unresolved — never
// Unsupported, which reads as "this provider does not have it" when the
// truth is "cux could not ask".
func TestWithNoBinaryEveryCapabilityIsUnresolved(t *testing.T) {
	noCodex(t)

	got := NewCodexReporter().Report(context.Background())

	if len(got.Capabilities) == 0 {
		t.Fatal("no capabilities were reported at all, so a reader learns nothing")
	}
	for name, support := range got.Capabilities {
		if support != provider.Unresolved {
			t.Errorf("%s = %v with no binary installed, want Unresolved", name, support)
		}
	}
}

// The mapping from what a binary reports to what cux records.
//
// Uses the seams rather than a real subprocess: this asserts that
// removed reads as Unsupported and stable+enabled as Supported, and it
// should not be able to fail because the machine was busy. The earlier
// version spawned two children and raced the 5s probe timeout, failing
// at 8.45s under a full parallel suite (#110).
func TestAnInstalledCodexIsProbedForItsCapabilities(t *testing.T) {
	noCodex(t)

	r := &CodexReporter{
		detect: func(context.Context) codex.Installation {
			return codex.Installation{Found: true, RawVersion: "codex-cli 0.146.0"}
		},
		probe: func(_ context.Context, want []string) (map[string]provider.Support, error) {
			return map[string]provider.Support{
				"hooks":          provider.Supported,
				"remote_control": provider.Unsupported,
				"apps":           provider.Supported,
				"code_mode_host": provider.Unsupported,
			}, nil
		},
	}
	got := r.Report(context.Background())

	if got.Installed != Present {
		t.Fatalf("Installed = %v, want Present", got.Installed)
	}
	if !strings.Contains(got.Version, "0.146.0") {
		t.Errorf("Version = %q, want the reported version", got.Version)
	}
	want := map[string]provider.Support{
		"hooks":          provider.Supported,
		"remote_control": provider.Unsupported,
		"apps":           provider.Supported,
		"code_mode_host": provider.Unsupported,
	}
	for name, w := range want {
		if got.Capabilities[name] != w {
			t.Errorf("%s = %v, want %v", name, got.Capabilities[name], w)
		}
	}
}

// The seams default to the real calls, so a zero-value reporter — which
// is what NewCodexReporter returns — does the real thing. A seam that
// has to be wired to work is one somebody forgets to wire.
//
// Cheap to assert: on a machine with nothing on PATH, the real detector
// fails to resolve immediately, with no process spawned.
func TestTheDefaultSeamsAreTheRealCalls(t *testing.T) {
	noCodex(t)

	r := NewCodexReporter()
	if r.detect != nil || r.probe != nil {
		t.Fatal("NewCodexReporter pre-wired the seams; the zero value must be the real path")
	}
	got := r.Report(context.Background())
	if got.Installed != Absent {
		t.Errorf("Installed = %v, want Absent — the real detector should have run and found nothing",
			got.Installed)
	}
	for name, support := range got.Capabilities {
		if support != provider.Unresolved {
			t.Errorf("%s = %v with no binary, want Unresolved", name, support)
		}
	}
}

// A login with no binary is worth reporting: a machine can hold Codex
// credentials with nothing on PATH, and saying so beats saying nothing.
func TestALoginIsReportedEvenWithNoBinary(t *testing.T) {
	dir := noCodex(t)
	home := filepath.Join(dir, "codex-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, home)
	writeFixtureLogin(t, home)

	got := NewCodexReporter().Report(context.Background())

	if got.Installed != Absent {
		t.Errorf("Installed = %v, want Absent", got.Installed)
	}
	if got.Login != Present {
		t.Fatalf("Login = %v, want Present", got.Login)
	}
	if len(got.Accounts) != 1 {
		t.Fatalf("got %d accounts, want 1", len(got.Accounts))
	}
	ref := got.Accounts[0].Ref
	if ref.Provider != provider.Codex {
		t.Errorf("account provider = %q, want codex", ref.Provider)
	}
	if ref.AccountID == "" {
		t.Error("the account carries no id")
	}
}

// A malformed login is Unknown with a reason, never Absent. "Logged out"
// and "cux cannot read this" are different sentences.
func TestAMalformedLoginIsUnknownNotLoggedOut(t *testing.T) {
	dir := noCodex(t)
	home := filepath.Join(dir, "codex-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, home)
	if err := os.WriteFile(filepath.Join(home, "auth.json"),
		[]byte(`{"auth_mode":"chatgpt","tokens":{"id_token":"`+secret+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	got := NewCodexReporter().Report(context.Background())

	if got.Login != Unknown {
		t.Errorf("Login = %v, want Unknown", got.Login)
	}
	if len(got.Accounts) != 0 {
		t.Error("an unreadable login produced an account")
	}
	if len(got.Diagnostics) == 0 {
		t.Fatal("nothing said why the login could not be read")
	}
	for _, d := range got.Diagnostics {
		if strings.Contains(d.Summary, secret) {
			t.Error("credential material reached a diagnostic")
		}
	}
}

// Diagnostics are built from provider errors, and every provider in cux
// is required to keep those free of credential material. Asserted here
// too, because this is the layer a renderer will print.
func TestNoDiagnosticEverCarriesCredentialMaterial(t *testing.T) {
	dir := noCodex(t)
	home := filepath.Join(dir, "codex-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, home)

	fixtures := map[string]string{
		"malformed":  "{broken " + secret,
		"bad token":  `{"auth_mode":"chatgpt","tokens":{"id_token":"` + secret + `","access_token":"` + secret + `"}}`,
		"api key":    `{"auth_mode":"apikey","OPENAI_API_KEY":"sk-` + secret + `"}`,
		"wrong type": `{"tokens":{"account_id":` + secret[:0] + `123}}`,
	}
	for name, body := range fixtures {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}

			got := NewCodexReporter().Report(context.Background())
			for _, d := range got.Diagnostics {
				if strings.Contains(d.Summary, secret) {
					t.Fatalf("credential material reached a diagnostic (%d bytes)", len(d.Summary))
				}
			}
		})
	}
}

// Reporting must not disturb what it read.
func TestReportingNeverWritesToTheCodexHome(t *testing.T) {
	dir := noCodex(t)
	home := filepath.Join(dir, "codex-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, home)
	writeFixtureLogin(t, home)

	before := fingerprint(t, home)
	for i := 0; i < 3; i++ {
		NewCodexReporter().Report(context.Background())
	}
	if after := fingerprint(t, home); after != before {
		t.Error("reporting changed the Codex home")
	}
}

// A binary that resolves and cannot answer --version is Present with a
// reason, not Present with an empty field and silence.
func TestABinaryThatCannotAnswerItsVersionSaysSo(t *testing.T) {
	noCodex(t)
	t.Setenv(codex.EnvBin, fakeBin(t, `
case "$1 $2" in
  "--version ") echo "boom" >&2; exit 3 ;;
  "features list") echo "hooks   stable   true" ;;
esac`))

	got := NewCodexReporter().Report(context.Background())

	if got.Installed != Present {
		t.Errorf("Installed = %v, want Present — the binary is there", got.Installed)
	}
	if len(got.Diagnostics) == 0 {
		t.Fatal("the version probe failed and nothing said so")
	}
	if !strings.Contains(got.Diagnostics[0].Summary, "version probe") {
		t.Errorf("diagnostic = %q, want it to name what failed", got.Diagnostics[0].Summary)
	}
}

// Runtime control is derived from what cux declares, so it cannot drift
// from the capability set the rest of cux reads.
func TestCodexRuntimeControlIsDerivedNotHardcoded(t *testing.T) {
	noCodex(t)

	got := NewCodexReporter().Report(context.Background())

	if got.RuntimeControl != ControlOf(provider.Capabilities(provider.Codex)) {
		t.Errorf("RuntimeControl = %v, want it derived from the declared capability set",
			got.RuntimeControl)
	}
	if len(got.Declared) == 0 {
		t.Error("the declared capability set did not reach the report")
	}
}

// The reporter resolves what the installed binary can settle.
//
// The declaration is the same on every machine and the report is not,
// which is the whole reason the resolver runs here rather than in
// provider.Capabilities.
func TestTheReportResolvesCapabilitiesAgainstTheInstallation(t *testing.T) {
	r := &CodexReporter{
		detect: func(context.Context) codex.Installation {
			return codex.Installation{Found: true, RawVersion: "codex-cli 0.146.0"}
		},
		probe: func(context.Context, []string) (map[string]provider.Support, error) {
			return map[string]provider.Support{}, nil
		},
		resolve: func(_ context.Context, in provider.CapabilitySet) (provider.CapabilitySet, error) {
			out := provider.CapabilitySet{}
			for c, s := range in {
				out[c] = s
			}
			out[provider.RemoteAttach] = provider.Unsupported
			return out, nil
		},
	}
	got := r.Report(context.Background())
	if s := got.Declared.Support(provider.RemoteAttach); s != provider.Unsupported {
		t.Errorf("the report kept the unresolved declaration: RemoteAttach = %v", s)
	}
}

// A resolver that fails leaves a diagnostic, not a silent declaration.
//
// The report would otherwise show the static declaration as though it
// had been checked against this machine.
func TestAFailedResolutionIsReported(t *testing.T) {
	r := &CodexReporter{
		detect: func(context.Context) codex.Installation {
			return codex.Installation{Found: true, RawVersion: "codex-cli 0.146.0"}
		},
		probe: func(context.Context, []string) (map[string]provider.Support, error) {
			return map[string]provider.Support{}, nil
		},
		resolve: func(_ context.Context, in provider.CapabilitySet) (provider.CapabilitySet, error) {
			return in, errors.New("features list exploded")
		},
	}
	got := r.Report(context.Background())
	var found bool
	for _, d := range got.Diagnostics {
		if strings.Contains(d.Summary, "capability resolution") {
			found = true
		}
	}
	if !found {
		t.Errorf("a failed resolution left no diagnostic: %v", got.Diagnostics)
	}
}
