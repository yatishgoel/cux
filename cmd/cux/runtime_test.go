package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/claude"
	"github.com/yatishgoel/cux/internal/wrapper"
)

// DISPATCH-010: runtime selection fails closed.
//
// This is the production dispatch — the one cmd/cux calls before every
// wrapped session — not a copy of it. An unrecognised provider must be
// refused by name. A default arm returning Claude would mean a future
// Codex session silently launching claude against Claude's credentials,
// which is a far worse failure than an error message.
func TestRuntimeForFailsClosed(t *testing.T) {
	for _, id := range []provider.ID{"", "codex", "gemini", "CLAUDE", "claude "} {
		rt, err := runtimeFor(provider.Context{Provider: id}, "/usr/bin/cux")
		if err == nil {
			t.Errorf("provider %q got a runtime", id)
			continue
		}
		if rt != nil {
			t.Errorf("provider %q: refused but still returned a runtime", id)
		}
		if id != "" && !strings.Contains(err.Error(), string(id)) {
			t.Errorf("provider %q: error %q does not name it", id, err)
		}
	}
}

// A provider cux knows about but has no runtime for is still refused.
// provider.Codex parses — it is in the vocabulary — so Parse alone is
// not what protects this.
func TestAKnownProviderWithNoRuntimeIsStillRefused(t *testing.T) {
	pctx, err := provider.NewContext(provider.Codex)
	if err != nil {
		t.Fatalf("Codex should be a valid context: %v", err)
	}
	rt, err := runtimeFor(pctx, "/usr/bin/cux")
	if err == nil {
		t.Fatal("Codex obtained a runtime")
	}
	if rt != nil {
		t.Error("Codex was refused but still got a runtime")
	}
	if !strings.Contains(err.Error(), "codex") {
		t.Errorf("error = %q, want it to name codex", err)
	}
}

// DISPATCH-011: Claude resolves, and honours CUX_CLAUDE_BIN.
func TestClaudeResolvesThroughTheOverride(t *testing.T) {
	bin := writeFakeBin(t, "claude")
	t.Setenv("CUX_CLAUDE_BIN", bin)

	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := runtimeFor(pctx, "/usr/bin/cux")
	if err != nil {
		t.Fatalf("claude did not resolve: %v", err)
	}
	if rt == nil {
		t.Fatal("claude resolved to a nil runtime")
	}
}

// The loop guard is the adapter's, and it still fires. cux launching
// itself as the agent forks a wrapper that wraps a wrapper.
func TestClaudeRefusesToLaunchCux(t *testing.T) {
	self := writeFakeBin(t, "cux")
	t.Setenv("CUX_CLAUDE_BIN", self)

	pctx, _ := provider.NewContext(provider.Claude)
	if _, err := runtimeFor(pctx, self); err == nil {
		t.Fatal("cux agreed to launch itself")
	} else if !strings.Contains(err.Error(), "loop") {
		t.Errorf("error = %q, want it to name the loop", err)
	}

	// And by suffix, for a shim called cux earlier on PATH.
	if _, err := claude.NewRuntime("/somewhere/else"); err == nil {
		t.Fatal("a binary named cux was accepted")
	}
}

// The message a user sees when Claude Code is not installed. Pinned
// because it is the first thing a new user hits, and it names the escape
// hatch.
func TestMissingClaudeSaysHowToFixIt(t *testing.T) {
	t.Setenv("CUX_CLAUDE_BIN", "")
	t.Setenv("PATH", t.TempDir())

	pctx, _ := provider.NewContext(provider.Claude)
	_, err := runtimeFor(pctx, "/usr/bin/cux")
	if err == nil {
		t.Fatal("claude resolved with an empty PATH")
	}
	want := "`claude` not found on PATH — install Claude Code first, or set CUX_CLAUDE_BIN"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// The start-failure message a user sees, reassembled across the seam:
// the supervisor wraps with "wrapper: " and the adapter with
// "start claude: ". Neither half pins the whole on its own, so an edit
// to either could change the composed string silently — which is the
// class of drift #60 shipped.
func TestTheStartFailureMessageIsUnchangedAcrossTheSeam(t *testing.T) {
	// Executable, so resolution succeeds and the failure lands at exec.
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte("not a program"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CUX_CLAUDE_BIN", bin)

	pctx, _ := provider.NewContext(provider.Claude)
	rt, err := runtimeFor(pctx, "/usr/bin/cux")
	if err != nil {
		t.Fatal(err)
	}
	ss, err := sessionsFor(pctx)
	if err != nil {
		t.Fatal(err)
	}
	es, err := eventsFor(pctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrapper.Run(pctx, rt, ss, es, nil, io.Discard)
	if err == nil {
		t.Fatal("running a non-program succeeded")
	}
	if !strings.HasPrefix(err.Error(), "wrapper: start claude: ") {
		t.Errorf("error = %q, want it to start with \"wrapper: start claude: \"", err)
	}
}

func writeFakeBin(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	p := dir + "/" + name
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}
