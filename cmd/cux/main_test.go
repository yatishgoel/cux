package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/hookinstall"
	"github.com/inulute/cux/internal/paths"
)

func TestRenderSupportIncludesURL(t *testing.T) {
	out := renderSupport(false)
	if !strings.Contains(out, donateURL) {
		t.Fatalf("support output missing URL: %q", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain support output contained ANSI escape bytes: %q", out)
	}
}

// Tests for the slash-command install/verify parity (#41).
//
// installSlashCommand wrote nine files while setupSlashCommandPaths
// checked eight, so cux/support.md was installed but never verified and
// `cux setup` could report success with that command missing. Both now
// derive from slashCommands(); these tests fail if they diverge again.

// SETUP-001: every file the installer writes is a file the verifier checks.
//
// Written against the two real functions rather than against
// slashCommands() directly, so re-introducing a hand-written list in
// either one still fails.
func TestVerifiedSlashCommandsMatchInstalledOnes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if err := installSlashCommand(); err != nil {
		t.Fatal(err)
	}

	// What landed on disk.
	root := filepath.Join(paths.ClaudeDir(), "commands")
	var written []string
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(p, ".md") {
			written = append(written, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(written)

	verified := setupSlashCommandPaths()
	sort.Strings(verified)

	if len(written) != len(verified) {
		t.Fatalf("installer wrote %d commands but the verifier checks %d\n wrote:    %v\n verifies: %v",
			len(written), len(verified), written, verified)
	}
	for i := range written {
		if written[i] != verified[i] {
			t.Errorf("mismatch at %d: installed %q, verified %q", i, written[i], verified[i])
		}
	}
}

// SETUP-002: the defect itself. support.md is installed AND verified.
//
// Pinned by name so a regression says which command went unchecked
// rather than surfacing as an anonymous count mismatch.
func TestSupportSlashCommandIsBothInstalledAndVerified(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if err := installSlashCommand(); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(paths.ClaudeDir(), "commands", "cux", "support.md")

	if _, err := os.Stat(want); err != nil {
		t.Fatalf("cux/support.md was not installed: %v", err)
	}
	for _, p := range setupSlashCommandPaths() {
		if p == want {
			return
		}
	}
	t.Fatalf("cux/support.md is installed but not verified; setup would report success without it")
}

// SETUP-003: setupInstalled reports false when any one installed command
// is missing.
//
// The parity tests above prove the two lists agree; this proves the
// verification is load-bearing — that a missing file is actually
// detected rather than passing on a directory check.
//
// It calls setupInstalled for real, which means hooks must be installed
// too (setupInstalled checks those first and would short-circuit on
// false). hookinstall writes only under paths.ClaudeDir(), so the temp
// HOME contains it.
//
// An earlier version of this test never called setupInstalled at all: it
// removed a file, asserted os.Stat failed, then asserted the path was
// still in setupSlashCommandPaths() — a list it had just ranged over. It
// asserted nothing, and would have passed with zero subtests if
// setupSlashCommandPaths() ever returned empty, which is precisely the
// mutation it claims to guard against.
func TestSetupInstalledFailsWhenACommandIsRemoved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if _, err := hookinstall.Install(); err != nil {
		t.Fatal(err)
	}
	if err := installSlashCommand(); err != nil {
		t.Fatal(err)
	}

	ok, err := setupInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("setupInstalled reported false immediately after a successful install")
	}

	for _, p := range setupSlashCommandPaths() {
		rel, err := filepath.Rel(filepath.Join(paths.ClaudeDir(), "commands"), p)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(filepath.ToSlash(rel), func(t *testing.T) {
			body, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.WriteFile(p, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}()

			ok, err := setupInstalled()
			if err != nil {
				t.Fatalf("setupInstalled errored with %s removed: %v", rel, err)
			}
			if ok {
				t.Fatalf("setupInstalled reported true with %s missing; its absence would go unnoticed", rel)
			}
		})
	}
}

// SETUP-004: every embedded body is non-empty and the set has no
// duplicate destinations.
func TestSlashCommandsAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for rel, body := range slashCommands() {
		if len(body) == 0 {
			t.Errorf("%s has an empty body", rel)
		}
		p := slashCommandPath(rel)
		if seen[p] {
			t.Errorf("%s resolves to a path already used: %s", rel, p)
		}
		seen[p] = true
		if strings.Contains(rel, "..") {
			t.Errorf("%s contains a parent reference", rel)
		}
	}
	if len(slashCommands()) == 0 {
		t.Fatal("no slash commands are declared")
	}
}
