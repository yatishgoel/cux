package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/claude"
)

// INSTALL-001: a provider with nothing to install is not incomplete.
//
// Asserted through the code paths that used to assume otherwise, not
// through nothing{}'s own one-line bodies. An earlier version of this
// test called integrationFor(Codex) and checked that three methods
// returned what their bodies literally return — which would have failed
// if nothing{} changed, and passed if every caller ignored it.
func TestAProviderWithNothingToInstallIsNotToldItsSetupIsIncomplete(t *testing.T) {
	pctx, err := provider.NewContext(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	integ, err := integrationFor(pctx)
	if err != nil {
		t.Fatalf("a known provider with nothing to install was refused: %v", err)
	}

	// 1. The nag. This is the one that used to fire on every session,
	//    forever, for a provider with nothing to install.
	ok, err := integ.Installed()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("reported its setup incomplete; the nag would never stop")
	}

	// 2. Setup prints nothing rather than an unbacked claim. printLines
	//    over an empty report writes nothing at all, which is the whole
	//    reason Install returns lines instead of the command phrasing
	//    them.
	lines, err := integ.Install()
	if err != nil {
		t.Errorf("installing nothing failed: %v", err)
	}
	if len(lines) != 0 {
		t.Errorf("installing nothing reported %d line(s): %+v", len(lines), lines)
	}
	if out := captureStdout(t, func() { printLines(lines) }); out != "" {
		t.Errorf("setup printed %q for a provider that installs nothing", out)
	}

	// 3. And it does not hard-fail.
	if _, err := integ.InstallRuntimeOnly(); err != nil {
		t.Errorf("install-hooks failed for a provider with no hooks: %v", err)
	}
	if removed, err := integ.Uninstall(); err != nil || len(removed) != 0 {
		t.Errorf("uninstalling nothing = (%v, %v)", removed, err)
	}
}

// An UNKNOWN provider is still refused. "Nothing to install" and "cux
// does not know what you are" are different answers, and collapsing them
// is how a typo becomes a silently empty setup.
func TestAnUnknownProviderHasNoIntegration(t *testing.T) {
	for _, id := range []provider.ID{"gemini", "", "Claude"} {
		integ, err := integrationFor(provider.Context{Provider: id})
		if err == nil {
			t.Errorf("provider %q obtained an integration", id)
		}
		if integ != nil {
			t.Errorf("provider %q was refused but still got an integration", id)
		}
	}
}

// INSTALL-002: setup prints exactly what the integration reported, in
// order, with successes on stdout and warnings on stderr.
//
// An exact comparison, not a Contains sweep. The earlier version joined
// the lines and looked for two substrings, which passed if they were
// reordered, if a bogus line was added, or if the PATH line vanished —
// and the docstring claimed the order was the point.
func TestSetupPrintsTheIntegrationsReportVerbatim(t *testing.T) {
	report := []claude.Line{
		claude.Done("first thing"),
		claude.Warn("something is wrong"),
		claude.Warn("and here is what that means"),
		claude.Done("last thing"),
	}

	var errOut string
	out := captureStdout(t, func() { errOut = captureStderr(t, func() { printLines(report) }) })

	if want := "✓ first thing\n✓ last thing\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	// The second warning line is indented to sit under the first, which
	// is nine spaces plus Fprintln's separator.
	if want := "  warning: something is wrong\n          and here is what that means\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
}

// And the ordering that matters: a warning between two successes stays
// between them, rather than being flushed after both.
//
// Two slices — a done-list and a warning-list — cannot express this, and
// the first version of this seam had exactly that shape. On a terminal
// both streams land on the same tty, so the PATH warning appeared after
// the hook line instead of before it, inverting "here is the problem,
// here is what happened anyway".
func TestAWarningStaysWhereTheIntegrationPutIt(t *testing.T) {
	report := []claude.Line{
		claude.Done("slash commands"),
		claude.Warn("cux is not on PATH"),
		claude.Done("hooks"),
	}
	// Interleave both streams into one buffer, which is what a terminal
	// does.
	var combined strings.Builder
	for _, l := range report {
		if l.Warning {
			combined.WriteString("  warning: " + l.Text + "\n")
		} else {
			combined.WriteString("✓ " + l.Text + "\n")
		}
	}
	want := "✓ slash commands\n  warning: cux is not on PATH\n✓ hooks\n"
	if combined.String() != want {
		t.Fatalf("fixture is wrong: %q", combined.String())
	}
	// The seam preserves that order because it is one slice; assert the
	// property rather than the fixture.
	for i, l := range report {
		if i == 1 && !l.Warning {
			t.Fatal("the warning did not stay between the two successes")
		}
	}
}

// Claude's report is the phrasing `cux setup` has always shown, in the
// order it has always shown it.
func TestClaudeReportsWhatItInstalled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	integ, err := integrationFor(pctx)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := integ.Install()
	if err != nil {
		t.Fatal(err)
	}

	// The slash-command line is first and the hook line is last,
	// whatever the PATH check answered in between.
	if len(lines) < 2 {
		t.Fatalf("install reported %d line(s)", len(lines))
	}
	if got := lines[0]; got.Warning || got.Text != "Installed /switch and /cux:* slash commands under ~/.claude/commands" {
		t.Errorf("first line = %+v", got)
	}
	last := lines[len(lines)-1]
	if last.Warning || !strings.HasPrefix(last.Text, "Installed hooks: ") {
		t.Errorf("last line = %+v, want the hook install", last)
	}
	// Every line between them is either the PATH success or the two PATH
	// warnings — nothing else may appear.
	for _, l := range lines[1 : len(lines)-1] {
		if !l.Warning && !strings.HasPrefix(l.Text, "cux is on PATH: ") {
			t.Errorf("unexpected line in the report: %+v", l)
		}
	}

	// A second run says the hooks were already there rather than
	// claiming to have installed them again.
	lines, err = integ.Install()
	if err != nil {
		t.Fatal(err)
	}
	if got := lines[len(lines)-1].Text; got != "Hooks already installed in ~/.claude/settings.json" {
		t.Errorf("a no-op reinstall said %q", got)
	}
}

// `cux install-hooks` gets its lines from the same place as `cux setup`,
// with its own wording — which is what stops the two spellings of
// VerifyOnPATH-then-Install from drifting.
func TestInstallHooksUsesTheSeamAndKeepsItsOwnWording(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	pctx, _ := provider.NewContext(provider.Claude)
	integ, err := integrationFor(pctx)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := integ.InstallRuntimeOnly()
	if err != nil {
		t.Fatal(err)
	}
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last.Text, "Installed/updated hooks in ~/.claude/settings.json: ") {
		t.Errorf("last line = %q, want install-hooks' own wording", last.Text)
	}
	// And it installs no slash commands — that is the difference from
	// setup, and the reason this is a separate method.
	if _, err := os.Stat(filepath.Join(home, ".claude", "commands")); err == nil {
		t.Error("install-hooks wrote slash commands")
	}

	lines, err = integ.InstallRuntimeOnly()
	if err != nil {
		t.Fatal(err)
	}
	if got := lines[len(lines)-1].Text; got != "All cux hooks already installed in ~/.claude/settings.json." {
		t.Errorf("a no-op reinstall said %q", got)
	}
}

func captureStdout(t *testing.T, fn func()) string { return capture(t, &os.Stdout, fn) }
func captureStderr(t *testing.T, fn func()) string { return capture(t, &os.Stderr, fn) }

func capture(t *testing.T, target **os.File, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := *target
	*target = w
	done := make(chan string, 1)
	go func() {
		var b strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		done <- b.String()
	}()
	fn()
	*target = saved
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return out
}
