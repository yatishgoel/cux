package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/provider"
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
