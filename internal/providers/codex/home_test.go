package codex

import (
	"os"
	"path/filepath"
	"testing"
)

// CODEXDETECT-005: Home resolves; it never creates.
//
// A missing home means "Codex is not configured here", which is a
// finding. Creating it would make cux the author of a directory Codex
// owns, and would turn the one code path that is supposed to have no
// side effects into one that has exactly one.
func TestHomeResolvesWithoutCreating(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv(EnvHome, "")

	want := filepath.Join(root, ".codex")
	path, exists := Home()
	if path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	if exists {
		t.Error("reported a home that does not exist")
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatal("resolving the home created it")
	}

	if err := os.MkdirAll(want, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, exists := Home(); !exists {
		t.Error("did not see a home that is there")
	}
}

// CODEX_HOME wins, and is also not created.
func TestExplicitHomeIsHonouredAndNotCreated(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)

	custom := filepath.Join(root, "elsewhere", "codex")
	t.Setenv(EnvHome, custom)

	path, exists := Home()
	if path != custom {
		t.Errorf("path = %q, want the override %q", path, custom)
	}
	if exists {
		t.Error("reported a home that does not exist")
	}
	if _, err := os.Stat(custom); !os.IsNotExist(err) {
		t.Fatal("honouring the override created it")
	}
}

// An exported-but-empty CODEX_HOME is a shell accident. Treating it as
// the current directory would read a user's working tree as their Codex
// home, which is worse than reading nothing.
func TestAnEmptyOverrideFallsBackRatherThanUsingTheCwd(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv(EnvHome, "")

	path, _ := Home()
	if path != filepath.Join(root, ".codex") {
		t.Errorf("path = %q, want the default under HOME", path)
	}
}

// A file where the home should be is not a home.
func TestAFileIsNotAHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv(EnvHome, "")

	p := filepath.Join(root, ".codex")
	if err := os.WriteFile(p, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, exists := Home(); exists {
		t.Error("reported a regular file as the Codex home")
	}
}
