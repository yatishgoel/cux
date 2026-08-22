package claude

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/paths"
)

// These moved from cmd/cux with the code they pin (#66). The assertions
// are unchanged; only the names are, from the free functions the command
// used to hold to the ones the adapter does.

// Tests for the slash-command install/verify parity (#41).
//
// the installer wrote nine files while the verifier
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

	if err := installSlashCommands(); err != nil {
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

	verified := slashCommandPaths()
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

	if err := installSlashCommands(); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(paths.ClaudeDir(), "commands", "cux", "support.md")

	if _, err := os.Stat(want); err != nil {
		t.Fatalf("cux/support.md was not installed: %v", err)
	}
	for _, p := range slashCommandPaths() {
		if p == want {
			return
		}
	}
	t.Fatalf("cux/support.md is installed but not verified; setup would report success without it")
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
