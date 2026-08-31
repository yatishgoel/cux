package work

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGit replaces the git seam with scripted answers.
func fakeGit(t *testing.T, answers map[string]string) {
	t.Helper()
	orig := RunGitForTest
	t.Cleanup(func() { RunGitForTest = orig })
	RunGitForTest = func(dir string, args ...string) (string, error) {
		key := strings.Join(args, " ")
		if v, ok := answers[key]; ok {
			if v == "" {
				return "", os.ErrNotExist
			}
			return v, nil
		}
		return "", os.ErrNotExist
	}
}

// A repository keeps its identity when it moves on disk.
//
// A workspace id built from a path splits one project's history the
// first time somebody re-clones or renames a directory.
func TestARepositoryKeepsItsIdentityWhenItMoves(t *testing.T) {
	here := t.TempDir()
	there := t.TempDir()

	fakeGit(t, map[string]string{
		"rev-parse --show-toplevel":    here,
		"remote get-url origin":        "https://github.com/example/repo.git",
		"rev-parse --git-common-dir":   filepath.Join(here, ".git"),
		"rev-parse --absolute-git-dir": filepath.Join(here, ".git"),
	})
	a := Workspace(here)

	fakeGit(t, map[string]string{
		"rev-parse --show-toplevel":    there,
		"remote get-url origin":        "https://github.com/example/repo.git",
		"rev-parse --git-common-dir":   filepath.Join(there, ".git"),
		"rev-parse --absolute-git-dir": filepath.Join(there, ".git"),
	})
	b := Workspace(there)

	if a.ID != b.ID {
		t.Errorf("the same repository in two places has two identities: %s vs %s", a.ID, b.ID)
	}
	if !a.Git || a.Remote == "" {
		t.Errorf("git facts were not captured: %+v", a)
	}
}

// Two spellings of one remote are one repository.
//
// git@host:owner/repo.git and https://host/owner/repo are the same
// thing, and userinfo is stripped because a remote URL sometimes
// carries a token.
func TestTwoSpellingsOfOneRemoteAgree(t *testing.T) {
	for _, pair := range [][2]string{
		{"https://github.com/example/repo.git", "git@github.com:example/repo.git"},
		{"https://github.com/example/repo", "https://github.com/example/repo.git"},
		{"https://github.com/Example/Repo", "https://github.com/example/repo"},
		{"https://ghp_secrettoken@github.com/example/repo.git", "https://github.com/example/repo"},
	} {
		a, b := normaliseRemote(pair[0]), normaliseRemote(pair[1])
		if a != b {
			t.Errorf("%q and %q normalised to %q and %q", pair[0], pair[1], a, b)
		}
		if strings.Contains(a, "secrettoken") {
			t.Errorf("a credential survived into the workspace identity: %q", a)
		}
	}
}

// Two worktrees of one repository are two workspaces.
//
// They share a remote and they are two places work happens; merging
// them would attribute one's sessions to the other.
func TestTwoWorktreesOfOneRepositoryAreTwoWorkspaces(t *testing.T) {
	main := t.TempDir()
	linked := t.TempDir()

	fakeGit(t, map[string]string{
		"rev-parse --show-toplevel":    main,
		"remote get-url origin":        "https://github.com/example/repo.git",
		"rev-parse --git-common-dir":   filepath.Join(main, ".git"),
		"rev-parse --absolute-git-dir": filepath.Join(main, ".git"),
	})
	a := Workspace(main)

	// A linked worktree: its own git dir, sharing the main common dir.
	fakeGit(t, map[string]string{
		"rev-parse --show-toplevel":    linked,
		"remote get-url origin":        "https://github.com/example/repo.git",
		"rev-parse --git-common-dir":   filepath.Join(main, ".git"),
		"rev-parse --absolute-git-dir": filepath.Join(main, ".git", "worktrees", "wt"),
	})
	b := Workspace(linked)

	if a.ID == b.ID {
		t.Error("a linked worktree shares the main checkout's workspace identity")
	}
	if b.Worktree == "" {
		t.Errorf("the linked worktree was not recognised: %+v", b)
	}
	if a.Worktree != "" {
		t.Errorf("the main checkout was reported as a worktree: %+v", a)
	}
}

// A directory that is not a repository still has an identity, and says
// it is the weaker kind.
func TestANonRepositoryStillHasAnIdentity(t *testing.T) {
	dir := t.TempDir()
	fakeGit(t, map[string]string{})

	w := Workspace(dir)
	if w.ID == "" {
		t.Fatal("no identity at all")
	}
	if w.Git {
		t.Error("a non-repository claimed git facts")
	}
	// And it is stable.
	if again := Workspace(dir); again.ID != w.ID {
		t.Errorf("unstable: %s then %s", w.ID, again.ID)
	}
}

// A symlinked path is the same workspace as its target.
func TestASymlinkedPathIsTheSameWorkspace(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	fakeGit(t, map[string]string{})

	if a, b := Workspace(real), Workspace(link); a.ID != b.ID {
		t.Errorf("a symlink produced a different workspace: %s vs %s", a.ID, b.ID)
	}
}
