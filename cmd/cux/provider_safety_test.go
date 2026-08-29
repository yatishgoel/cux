package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/switcher"
)

// SAFETY-001: a provider that is not Claude cannot launch Claude, even
// when Claude is installed, on PATH, and pointed at by CUX_CLAUDE_BIN.
//
// The dangerous version of this failure is quiet: a dispatch with a
// default arm hands back the Claude runtime, a Codex session starts
// claude, and it runs against Claude's credentials and Claude's usage
// while every log line says "codex". The test therefore does not check
// for an error message — it checks that the binary was never executed.
func TestANonClaudeProviderCannotLaunchClaude(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "it-ran")
	bin := filepath.Join(dir, "claude")
	script := "#!/bin/sh\n: > " + marker + "\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// Every route to the binary is open. Only the dispatch stands
	// between a foreign provider and Claude.
	t.Setenv("CUX_CLAUDE_BIN", bin)
	t.Setenv("PATH", dir)

	for _, id := range []provider.ID{provider.Codex, "gemini", "", "Claude", " claude"} {
		rt, err := runtimeFor(provider.Context{Provider: id}, "/usr/bin/cux")
		if err == nil {
			t.Errorf("provider %q obtained a runtime", id)
		}
		if rt != nil {
			t.Errorf("provider %q got a non-nil runtime alongside its refusal", id)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a foreign provider executed the claude binary")
	}
}

// The refusal must not depend on Claude being absent. With Claude fully
// installed the answer is the same, and it names the provider that was
// refused rather than the one that was not chosen.
func TestTheRefusalNamesTheProviderNotClaude(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CUX_CLAUDE_BIN", bin)

	_, err := runtimeFor(provider.Context{Provider: provider.Codex}, "/usr/bin/cux")
	if err == nil {
		t.Fatal("codex obtained a runtime")
	}
	if !strings.Contains(err.Error(), "codex") {
		t.Errorf("error = %q, want it to name codex", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "not found on path") {
		t.Errorf("error = %q; codex was refused, not missing — this message would send a user to install Claude", err)
	}
}

// SAFETY-002: a non-Claude provider gets no session support, so it
// cannot enumerate or resume Claude's sessions.
//
// The pairing matters: a provider that were handed Claude's Sessions
// would inherit the transcript layout under ~/.claude/projects and the
// --resume grammar, which is how a session belonging to one agent gets
// continued by another.
func TestANonClaudeProviderGetsNoSessionSupport(t *testing.T) {
	for _, id := range []provider.ID{provider.Codex, "gemini", "", "Claude"} {
		ss, err := sessionsFor(provider.Context{Provider: id})
		if err == nil {
			t.Errorf("provider %q obtained session support", id)
		}
		if ss != nil {
			t.Errorf("provider %q was refused but still got session support", id)
		}
		if id != "" && err != nil && !strings.Contains(err.Error(), string(id)) {
			t.Errorf("provider %q: error %q does not name it", id, err)
		}
	}

	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := sessionsFor(pctx)
	if err != nil || ss == nil {
		t.Fatalf("claude did not get session support: %v", err)
	}
	// And the sessions it hands out are stamped, so nothing downstream
	// can mistake one for another provider's.
	if got := ss.Ref("abc"); got.Provider != provider.Claude {
		t.Errorf("Ref(\"abc\").Provider = %q, want claude", got.Provider)
	}
}

// SAFETY-003: a non-Claude provider gets no usage source.
//
// The worst version of this failure leaves the machine: a default arm
// would poll Claude's endpoint, with a real HTTP request, carrying a
// credential that is not Claude's.
func TestAnUnknownProviderGetsNoUsageSource(t *testing.T) {
	for _, id := range []provider.ID{"gemini", "", "Claude"} {
		src, err := usageSourceFor(provider.Context{Provider: id})
		if err == nil {
			t.Errorf("provider %q obtained a usage source", id)
		}
		if src != nil {
			t.Errorf("provider %q was refused but still got a usage source", id)
		}
	}
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if src, err := usageSourceFor(pctx); err != nil || src == nil {
		t.Fatalf("claude did not get a usage source: %v", err)
	}
	// Codex has one as of #116. It reads a managed slot's own home
	// through the resolver installed here, and Claude's arm is
	// untouched — the point of a fail-closed switch is that adding an
	// arm adds exactly one provider.
	cctx, err := provider.NewContext(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if src, err := usageSourceFor(cctx); err != nil || src == nil {
		t.Fatalf("codex did not get a usage source: %v", err)
	}
}

// installProviderServices is what makes the seams reachable from every
// entry point — a hook invocation, a slash command, `cux list` and the
// wrapper are all this binary. A refresh before it runs would find no
// source and refuse, so the wiring is asserted rather than assumed.
func TestInstallProviderServicesInstallsTheUsageSource(t *testing.T) {
	// Isolated like its sibling. Without this the test reaches the
	// developer's real data dir through monitor.RefreshActive, which
	// creates directories and takes the real lock file. Hygiene
	// rather than exposure, but a test that writes outside its own
	// temp dir is one nobody can run safely in parallel.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	monitor.RemoveUsageSource(provider.Claude)
	// Cleared, not reinstalled. Leaving the real source registered
	// would make a later test in this package that reaches a refresh
	// perform an outbound HTTPS call instead of refusing — the old
	// cleanup was fail-closed and reinstalling would make it fail-open.
	t.Cleanup(func() {
		for _, id := range provider.All() {
			monitor.RemoveUsageSource(id)
		}
	})

	installProviderServices()

	// RefreshActive is the narrowest entry point that reaches a poll.
	// With no accounts configured it fails before polling, so what is
	// asserted is only that it did not fail for want of a source.
	err := monitor.RefreshActive("nobody@example.test")
	if err != nil && strings.Contains(err.Error(), "no usage source") {
		t.Fatalf("installProviderServices left the usage source unset: %v", err)
	}
}

// SAFETY-004: a non-Claude provider gets no event source.
//
// The transport is cux's own hook signals, and Claude Code is what runs
// those hooks. A provider handed this source would consume events cux's
// Claude hooks wrote — one agent's turns driving another's supervisor,
// its rate limits triggering the other's swaps.
func TestANonClaudeProviderGetsNoEventSource(t *testing.T) {
	for _, id := range []provider.ID{provider.Codex, "gemini", "", "Claude"} {
		es, err := eventsFor(provider.Context{Provider: id})
		if err == nil {
			t.Errorf("provider %q obtained an event source", id)
		}
		if es != nil {
			t.Errorf("provider %q was refused but still got an event source", id)
		}
	}
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if es, err := eventsFor(pctx); err != nil || es == nil {
		t.Fatalf("claude did not get an event source: %v", err)
	}
}

// SAFETY-005: a non-Claude provider gets no credential swapper.
//
// This is the one where a default arm writes to a user's disk. Claude's
// mechanics against another provider's login would overwrite credential
// surfaces that are not its own and back up the outgoing account through
// paths that do not describe it — and unlike a wrong verifier, which is
// caught by evidence, a wrong write has already happened by the time
// anything looks.
func TestANonClaudeProviderGetsNoSwapper(t *testing.T) {
	for _, id := range []provider.ID{provider.Codex, "gemini", "", "Claude"} {
		sw, err := swapperFor(provider.Context{Provider: id})
		if err == nil {
			t.Errorf("provider %q obtained a credential swapper", id)
		}
		if sw != nil {
			t.Errorf("provider %q was refused but still got a swapper", id)
		}
	}
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if sw, err := swapperFor(pctx); err != nil || sw == nil {
		t.Fatalf("claude did not get a swapper: %v", err)
	}
}

// Every provider service is installed together, or the ones that were
// not refuse individually. A partial install is how a swap reaches the
// credential surfaces with no verifier, or a poll reaches the network
// with no source.
//
// The first version of this test asserted on SwitchTo's error against an
// EMPTY store — which returns at the no-accounts check, before
// installedSwapper is ever consulted. The assertion could not fire, so
// deleting the SetSwapper line from installProviderServices left it
// green while the inventory row cited it as the evidence. It seeds an
// account now, so the flow actually reaches the seam.
func TestInstallProviderServicesInstallsEverySeam(t *testing.T) {
	monitor.RemoveUsageSource(provider.Claude)
	switcher.SetSwapper(nil)
	t.Cleanup(func() {
		for _, id := range provider.All() {
			monitor.RemoveUsageSource(id)
		}
		switcher.SetSwapper(nil)
	})

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	// Two accounts, so SwitchTo resolves a target and reaches the
	// swapper rather than failing at the empty-store check.
	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}

	// Before the install, the seam is what refuses — which is what makes
	// the assertion after it meaningful.
	_, err := switcher.SwitchTo("b@x.test")
	if err == nil || !strings.Contains(err.Error(), "no credential swapper") {
		t.Fatalf("with nothing installed, the refusal should come from the seam; got %v", err)
	}

	installProviderServices()

	if err := monitor.RefreshActive("nobody@example.test"); err != nil &&
		strings.Contains(err.Error(), "no usage source") {
		t.Errorf("usage source not installed: %v", err)
	}
	// Now it gets far enough to fail on the missing credential backup,
	// which is the next thing wrong with this fixture — not on the seam.
	if _, err := switcher.SwitchTo("b@x.test"); err != nil &&
		strings.Contains(err.Error(), "no credential swapper") {
		t.Errorf("swapper not installed: %v", err)
	}
}

// USAGEROUTE-002: installing registers one source per provider cux has
// one for, and none for the providers it does not.
//
// The single-slot version could not express a pool holding accounts from
// two providers: the last install won, and every in-flight refresh was
// silently retargeted to it.
func TestInstallRegistersOneSourcePerProvider(t *testing.T) {
	// Isolated like its sibling. Without this the test reaches the
	// developer's real data dir through monitor.RefreshActive, which
	// creates directories and takes the real lock file. Hygiene
	// rather than exposure, but a test that writes outside its own
	// temp dir is one nobody can run safely in parallel.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))

	for _, id := range provider.All() {
		monitor.RemoveUsageSource(id)
	}
	t.Cleanup(func() {
		for _, id := range provider.All() {
			monitor.RemoveUsageSource(id)
		}
	})

	installProviderServices()

	// Claude has a source.
	if monitor.InstalledUsageSource(provider.Claude) == nil {
		t.Error("Claude has no usage source after installing")
	}
	// And Codex does too, as of #116. Before that it deliberately had
	// none, because registering a placeholder would have made an
	// account cux could not serve look served.
	if src := monitor.InstalledUsageSource(provider.Codex); src == nil {
		t.Error("Codex has no usage source after installing")
	}
}

// The Codex usage source satisfies the monitor's seam.
//
// Asserted HERE, in the one package permitted to import both an adapter
// and an orchestrator. The natural home for a compile-time interface
// check is beside the implementation — and putting it there made
// internal/providers/codex import internal/monitor, an adapter depending
// on its consumer, in a test file where it is easiest to miss. ARCH-003
// fired on the first run. That rule exists precisely because the wrong
// placement looks reasonable at the moment somebody writes it.
//
// A test function rather than a bare `var _`: the behavior inventory
// cites tests by name, and a compile-time assertion is invisible to it.
//
// This deliberately does NOT wire Codex into the monitor. Phase 6 is
// read-only and has no provider-selection surface; the assertion says
// the shapes line up, and nothing more.
func TestTheCodexUsageSourceSatisfiesTheMonitorSeam(t *testing.T) {
	var src monitor.UsageSource = codex.NewUsageSource()
	if src == nil {
		t.Fatal("the Codex usage source is nil")
	}

	// Structural satisfaction is the point of the seam: codex names no
	// monitor type, and monitor names no codex type. If either ever
	// imports the other, ARCH-003 fails before this does.
	if _, ok := src.(*codex.UsageSource); !ok {
		t.Errorf("the value behind the seam is %T, not the Codex source", src)
	}
}
