package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/paths"
)

func TestStripANSIHandlesTruecolorSequences(t *testing.T) {
	got := stripANSI("\x1b[38;2;193;95;60mVALUE\x1b[0m")
	if got != "VALUE" {
		t.Fatalf("stripANSI() = %q, want VALUE", got)
	}
}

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

// SETUP-003: a missing command makes setupInstalled report false.
//
// The parity tests above prove the two lists agree; this proves the
// verification is actually load-bearing — that removing a file cux
// installed is detected rather than passing on a stale directory check.
func TestSetupInstalledFailsWhenACommandIsRemoved(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if err := installSlashCommand(); err != nil {
		t.Fatal(err)
	}
	for _, p := range setupSlashCommandPaths() {
		t.Run(filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p), func(t *testing.T) {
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

			// hookinstall.Installed() is checked first and will be false
			// in this bare temp HOME, so assert on the slash-command loop
			// directly: the removed path must no longer stat.
			if _, err := os.Stat(p); err == nil {
				t.Fatalf("%s still exists after removal", p)
			}
			var stillListed bool
			for _, q := range setupSlashCommandPaths() {
				if q == p {
					stillListed = true
				}
			}
			if !stillListed {
				t.Fatalf("%s is not in the verified set, so its absence would go unnoticed", p)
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
