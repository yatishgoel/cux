package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/hookinstall"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/providers/claude"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// realBackupRoot is where cux's state ACTUALLY lives on this machine,
// resolved before TestMain redirects HOME. Kept so a test can prove the
// redirect happened rather than trusting it.
//
// The exact root, not "somewhere under the real home". The first
// version compared paths.BackupRoot() against a HOME prefix, which is
// wrong whenever TMPDIR sits inside HOME — a container with HOME=/tmp
// fails it, and so would any user with TMPDIR=$HOME/tmp. The property
// is "not the real state root", and that is one path, knowable exactly.
var realBackupRoot = paths.BackupRoot()

// TestMain points the whole binary at an empty world before a single
// test runs.
//
// isolate() already did this per-test, but per-test isolation is opt-in,
// and one file in this package never opted in: runtime_test.go called
// wrapper.Run with only CUX_CLAUDE_BIN set. wrapper.Run launches a
// fire-and-forget usage refresh, so `go test ./cmd/cux/` read the
// developer's real ~/.cux, registered a session in their real registry,
// attempted a live usage poll with their real credentials, and rewrote
// their real usage-cache.json. That path can also refresh an OAuth token
// and update the stored blob — a unit test reaching a rotating
// credential is the one thing this project exists to prevent.
//
// It surfaced as a flake, not as the hazard it is: the refresh goroutine
// outlives the test that started it, so it wrote into whichever
// t.TempDir() HOME a *later* test had installed by then, and raced that
// test's cleanup ("TempDir RemoveAll cleanup: directory not empty").
// Chasing the flake is what found the real-credential read behind it.
//
// A guard here rather than a fourth isolate() call because the failure
// mode is a test forgetting to isolate. Opt-out is the only version of
// this that holds for tests nobody has written yet.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "cux-cmd-test-home-")
	if err != nil {
		panic("cux tests: cannot create an isolated HOME: " + err.Error())
	}
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	os.Setenv(codex.EnvHome, filepath.Join(home, "no-codex"))
	os.Setenv(codex.EnvBin, "")
	// And the ownership domain, which is anchored on the PASSWD home and
	// so does not follow the HOME redirect above (#122).
	os.Setenv(ownership.EnvDomain, filepath.Join(home, "ownership-domain"))

	code := m.Run()

	// Not deferred: os.Exit does not run defers.
	os.RemoveAll(home)
	os.Exit(code)
}

// The guard above is worth exactly as much as this test says it is. If
// the redirect were removed, cux's state root would sit under the
// developer's real home and this fails.
func TestTheSuiteCannotReachTheRealCuxState(t *testing.T) {
	if realBackupRoot == "" {
		t.Skip("no real state root to be protected from")
	}
	if got := paths.BackupRoot(); filepath.Clean(got) == filepath.Clean(realBackupRoot) {
		t.Fatalf("cux state root is the real one (%s): this suite can read and rewrite real credentials", got)
	}
}

func TestRenderSupportIncludesURL(t *testing.T) {
	out := renderSupport(false)
	if !strings.Contains(out, upstreamURL) {
		t.Fatalf("support output missing URL: %q", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("plain support output contained ANSI escape bytes: %q", out)
	}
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
	integ := claude.NewIntegration()
	if _, err := integ.Install(); err != nil {
		t.Fatal(err)
	}

	ok, err := setupInstalled()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("setupInstalled reported false immediately after a successful install")
	}

	for _, p := range slashCommandFiles(t) {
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

// slashCommandFiles lists what the integration installed, by walking the
// directory it wrote into.
//
// Walked rather than asked, deliberately. The point of SETUP-003 is that
// removing a file the installer wrote is DETECTED, and asking the
// adapter which files it checks would let the two agree with each other
// while both being wrong — which is exactly the #41 defect these tests
// exist for.
func slashCommandFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(paths.ClaudeDir(), "commands")
	var out []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("the integration installed no slash commands; this test would pass vacuously")
	}
	return out
}
