// Package work is cux's own orchestration identity: which workspace,
// which objective, which native sessions have served it, and how it
// moved between them.
//
// # What this is NOT
//
// It is not a session, and it never claims to be one. A native session
// belongs to a provider and has that provider's semantics: a Claude
// transcript is not a Codex thread, and cux does not have a type that
// pretends otherwise. What cux owns is the LINEAGE -- the fact that
// this objective was served by a Claude session, then by a Codex
// thread, then by another Claude session -- and lineage is not
// continuity. See docs/cux-orchestration-model.md.
//
// It is also not memory. There are no prompts here and no model
// output; a work record holds identifiers, an objective somebody typed,
// and timestamps.
package work

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorkspaceRef is the stable anchor everything else hangs from.
//
// # Why not the working directory
//
// Because a path is not an identity. The same checkout reached through
// a symlink is the same workspace; a repository moved on disk is the
// same workspace; two worktrees of one repository are DIFFERENT
// workspaces that share a remote. A cwd string gets all three wrong.
//
// So the identity is built from what git can verify, and falls back to
// a canonical path only where there is no git to ask.
type WorkspaceRef struct {
	// ID is the stable identifier. Derived, never stored by a caller.
	ID string

	// Root is the canonical directory: for a git checkout the toplevel,
	// otherwise the resolved path.
	Root string

	// Remote is the repository's origin URL when it has one. Part of
	// the identity because it survives the checkout moving, and two
	// clones of one repository are meaningfully the same project.
	Remote string

	// Worktree is the git worktree's own directory when this is a
	// linked worktree. It SEPARATES workspaces that share a remote:
	// two worktrees of one repo are two places work happens, and
	// merging them would attribute one's sessions to the other.
	Worktree string

	// Git says whether any of the git fields are real.
	Git bool
}

// Describe renders a workspace for a human, without a path if a
// repository name will do.
func (w WorkspaceRef) Describe() string {
	if w.Remote != "" {
		name := w.Remote
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		name = strings.TrimSuffix(name, ".git")
		if w.Worktree != "" && w.Worktree != w.Root {
			return name + " (" + filepath.Base(w.Worktree) + ")"
		}
		return name
	}
	return filepath.Base(w.Root)
}

// RunGitForTest is the seam a test replaces.
//
// Exported because handoff's own tests need one workspace answer to
// agree with the git answers they script; two independent fakes would
// let a test pass with the two halves describing different
// repositories, which is precisely the confusion this package exists
// to prevent.
var RunGitForTest = func(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// Workspace identifies the workspace containing dir.
//
// Never fails: a directory that is not a repository, or a machine with
// no git, still has an identity. It is just a weaker one, and Git says
// which kind it is so nothing downstream has to guess.
func Workspace(dir string) WorkspaceRef {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		resolved = filepath.Clean(dir)
	}
	w := WorkspaceRef{Root: resolved}

	top, err := RunGitForTest(resolved, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		// No git. The canonical path is the whole identity, which is
		// weaker but honest -- and stated as weaker by Git being false.
		w.ID = hash("path", resolved)
		return w
	}
	if canonical, cerr := filepath.EvalSymlinks(top); cerr == nil {
		top = canonical
	}
	w.Git = true
	w.Root = top

	// The COMMON directory distinguishes a linked worktree from the
	// main one: they share it, so a worktree's own path is what makes
	// it a separate place.
	if common, cerr := RunGitForTest(top, "rev-parse", "--git-common-dir"); cerr == nil {
		if gitDir, gerr := RunGitForTest(top, "rev-parse", "--absolute-git-dir"); gerr == nil {
			if !sameDir(common, gitDir) {
				w.Worktree = top
			}
		}
	}
	remote, rerr := RunGitForTest(top, "remote", "get-url", "origin")
	if rerr == nil {
		w.Remote = normaliseRemote(remote)
	}

	switch {
	case w.Remote != "" && w.Worktree != "":
		// A worktree of a known repository: both, so two worktrees of
		// one repo are two workspaces rather than one.
		w.ID = hash("worktree", w.Remote, w.Worktree)
	case w.Remote != "":
		// A repository, wherever it happens to live. Surviving a move
		// is the point.
		w.ID = hash("repo", w.Remote)
	default:
		w.ID = hash("checkout", top)
	}
	return w
}

// normaliseRemote makes two spellings of one repository agree.
//
// git@host:owner/repo.git and https://host/owner/repo are the same
// repository, and a workspace identity that disagreed would split one
// project's history in half the first time somebody re-cloned.
func normaliseRemote(raw string) string {
	r := strings.TrimSpace(raw)
	if r == "" {
		return ""
	}
	r = strings.TrimSuffix(r, ".git")
	if i := strings.Index(r, "://"); i >= 0 {
		r = r[i+3:]
		if at := strings.Index(r, "@"); at >= 0 && at < strings.Index(r+"/", "/") {
			r = r[at+1:] // strip any userinfo, which is sometimes a token
		}
	} else if at := strings.Index(r, "@"); at >= 0 {
		r = r[at+1:]
		r = strings.Replace(r, ":", "/", 1)
	}
	return strings.ToLower(strings.Trim(r, "/"))
}

func sameDir(a, b string) bool {
	ca, ea := filepath.EvalSymlinks(a)
	cb, eb := filepath.EvalSymlinks(b)
	if ea == nil && eb == nil {
		return filepath.Clean(ca) == filepath.Clean(cb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// hash builds a short stable id. Not a secret and not reversible; the
// inputs are paths and remote URLs, which is why userinfo is stripped
// before it gets here.
func hash(kind string, parts ...string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00", kind)
	for _, p := range parts {
		fmt.Fprintf(h, "%s\x00", p)
	}
	return kind[:1] + hex.EncodeToString(h.Sum(nil))[:15]
}

// ProjectID is the identity durable knowledge hangs from: the PROJECT,
// not the checkout.
//
// # Why this is not WorkspaceRef.ID
//
// WorkspaceRef.ID separates two worktrees of one repository, and it is
// right to: they are two places work happens, and attributing one's
// sessions to the other would be wrong.
//
// Durable project knowledge is the opposite case. "We chose Postgres"
// and "must stay backward compatible" are true of the PROJECT. A user
// who adds a worktree to try a branch has not started a new project and
// should not have to re-teach cux what it already knows -- and keyed per
// worktree, cux would silently forget everything the moment somebody
// ran `git worktree add`.
//
// So: identity by worktree, knowledge by project. What stays
// worktree-scoped is EVIDENCE -- an observation anchored to a commit and
// some files was made in one checkout, on one branch, and says nothing
// certain about another.
//
// Falls back to WorkspaceRef.ID when there is no remote to key on. A
// local-only repository or a bare directory has no project identity
// beyond where it sits, and inventing one would merge two unrelated
// directories that happen to share a name.
func ProjectID(w WorkspaceRef) ProjectKey {
	if w.Git && w.Remote != "" {
		return ProjectKey(hash("repo", w.Remote))
	}
	return ProjectKey(w.ID)
}

// ProjectKey is a project identity, and a type rather than a string on
// purpose.
//
// # What the type buys
//
// Durable project knowledge must not fork when somebody switches Claude
// account or Codex slot. Phase 13 established that structurally --
// account and provider simply do not appear anywhere in the memory path
// -- but "does not appear" is a property of today's code that any future
// caller could quietly change, since every identifier in cux is a
// string and one string goes where another does.
//
// So the storage functions take THIS type and nothing else. An
// AccountRef key, a provider id, a slot number: none of them are a
// ProjectKey, and the compiler says so at the call site rather than a
// reviewer noticing later. Making a memory path account-dependent now
// requires writing an explicit ProjectKey(...) conversion, which is
// greppable, and which TestOnlyWorkMintsAProjectKey refuses.
//
// The one function that may produce one is ProjectID, immediately
// above, whose whole input is a WorkspaceRef.
type ProjectKey string

// String renders the key. Only for paths and display.
func (k ProjectKey) String() string { return string(k) }
