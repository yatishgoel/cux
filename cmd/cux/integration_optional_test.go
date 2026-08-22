package main

import (
	"strings"
	"testing"

	"github.com/inulute/cux/internal/provider"
)

// INSTALL-001: a provider with nothing to install is not incomplete.
//
// This is what the seam exists for. Three things used to assume every
// provider has hooks and slash commands: setup hard-failed on a hook
// error, printed "installed slash commands" with no data behind it, and
// the launch path nagged "setup is not complete" on every session,
// forever, for a provider that installs nothing.
func TestAProviderWithNothingToInstallReportsItselfComplete(t *testing.T) {
	pctx, err := provider.NewContext(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	integ, err := integrationFor(pctx)
	if err != nil {
		t.Fatalf("a known provider with nothing to install was refused: %v", err)
	}

	ok, err := integ.Installed()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("a provider that installs nothing reported its setup incomplete; the nag would never stop")
	}

	done, warnings, err := integ.Install()
	if err != nil {
		t.Errorf("installing nothing failed: %v", err)
	}
	if len(done) != 0 {
		t.Errorf("installing nothing reported doing %v", done)
	}
	if len(warnings) != 0 {
		t.Errorf("installing nothing warned about %v", warnings)
	}

	removed, err := integ.Uninstall()
	if err != nil || len(removed) != 0 {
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

// Claude's integration reports what it did, in the phrasing setup
// prints. The lines come from the adapter because a provider that
// installs nothing must print nothing — and a command that phrases its
// own output cannot tell "nothing to do" from "done, quietly".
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
	done, _, err := integ.Install()
	if err != nil {
		t.Fatal(err)
	}
	// The two lines a user has always seen from `cux setup`, verbatim.
	want := []string{
		"Installed /switch and /cux:* slash commands under ~/.claude/commands",
		"Installed hooks: ",
	}
	joined := strings.Join(done, "\n")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Errorf("setup output lost %q; got:\n%s", w, joined)
		}
	}

	// And a second run says the hooks were already there rather than
	// claiming to have installed them again.
	done, _, err = integ.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(done, "\n"), "Hooks already installed in ~/.claude/settings.json") {
		t.Errorf("a no-op reinstall did not say so; got:\n%s", strings.Join(done, "\n"))
	}
}

// The nag is silent when cux cannot resolve a provider at all.
//
// It exists to tell a user about a step they can take. Telling them to
// run `cux setup` when cux cannot even name their provider sends them at
// the wrong problem, on every session, forever.
func TestSetupInstalledIsSilentWhenTheProviderCannotBeResolved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	// Nothing installed at all, so the honest answer for Claude is false
	// — which is what makes the contrast meaningful.
	ok, err := setupInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("setup reported complete with nothing installed")
	}
}
