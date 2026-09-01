package integrate

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/yatishgoel/cux/internal/work"
)

// A reviewer gets its own checkout, and never the author's.
//
// # Why structural rather than a rule
//
// §21 says a reviewer must not edit, commit or push. §44 and §45 say
// prefer isolation. Those are the same requirement stated twice, and
// the reason to make it structural is that a model told "do not edit"
// will still try to fix what it finds -- helpfully, and in somebody
// else's working tree.
//
// A detached worktree at the candidate's commit means the worst a
// confused reviewer can do is dirty a directory this process is about
// to delete.
//
// # The shape comes from the sabotage runner
//
// Not the code -- that is a command with its own concerns -- but the
// arrangement it arrived at after twice damaging development state:
// detached at a SHA, under the OS temp directory rather than inside the
// repository, removed with --force plus prune on every exit path. The
// post-mortem is docs/sabotage-harness-incident.md.

// Checkout is a temporary detached worktree.
type Checkout struct {
	// Dir is where it is. Safe to write in; nothing here is kept.
	Dir string

	// Head is the commit checked out.
	Head string

	repo string
	tmp  string
}

// CheckoutAt creates a disposable worktree at a commit.
//
// repo is any directory inside the repository. The caller must call
// Close, and should defer it: a leaked worktree stays registered in git
// metadata pointing at a directory that may be gone.
func CheckoutAt(repo, sha string) (*Checkout, error) {
	if sha == "" {
		return nil, fmt.Errorf("integrate: cannot check out an unnamed commit")
	}
	if !work.HasCommit(repo, sha) {
		// A clear message, because the ordinary cause is a candidate
		// captured in another worktree whose commits were never pushed
		// anywhere this clone can see.
		return nil, fmt.Errorf("integrate: this repository does not have commit %s; "+
			"it cannot be reviewed here", short(sha))
	}
	tmp, err := os.MkdirTemp("", "cux-review-")
	if err != nil {
		return nil, fmt.Errorf("integrate: temporary directory: %w", err)
	}
	dir := filepath.Join(tmp, "tree")
	if out, err := work.RunGitForTest(repo, "worktree", "add", "--detach", "--quiet", dir, sha); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("integrate: creating the review worktree: %v\n%s", err, out)
	}
	return &Checkout{Dir: dir, Head: sha, repo: repo, tmp: tmp}, nil
}

// Close removes the worktree.
//
// --force because a reviewer may have dirtied it, which is exactly what
// the isolation is for; prune afterwards so git keeps no record
// pointing at a directory that is gone.
//
// Deletes ONLY what CheckoutAt created. Nothing here touches the
// repository, the developer's tree, or any other worktree.
func (c *Checkout) Close() {
	if c == nil {
		return
	}
	_, _ = work.RunGitForTest(c.repo, "worktree", "remove", "--force", c.Dir)
	_ = os.RemoveAll(c.tmp)
	_, _ = work.RunGitForTest(c.repo, "worktree", "prune")
}

// Mergeable reports whether a candidate still merges into its target.
//
// # Why a temporary worktree and not the developer's index
//
// §28 forbids modifying the developer's working tree to test
// mergeability, and `git merge --no-commit` in the active checkout does
// exactly that -- it leaves conflict markers in real files and a
// half-merged index, and a crash between the merge and the abort leaves
// them there.
//
// So the test happens somewhere disposable: check out the target,
// attempt the merge, read the answer, delete everything.
//
// nil means the question could not be answered. Distinct from false,
// and the caller must not collapse them: "cannot tell" reported as
// "conflicts" would block a clean candidate, and reported as "merges"
// would let a conflicting one look ready.
func Mergeable(repo string, c Candidate) *bool {
	if c.Facts.Head == "" || c.Facts.Target == "" {
		return nil
	}
	target := work.RevParse(repo, c.Facts.Target)
	if target == "" || !work.HasCommit(repo, c.Facts.Head) {
		return nil
	}
	co, err := CheckoutAt(repo, target)
	if err != nil {
		return nil
	}
	defer co.Close()

	// --no-commit --no-ff: perform the merge in the index and working
	// tree of the throwaway checkout and stop. A conflict exits
	// non-zero, which is the answer.
	_, err = work.RunGitForTest(co.Dir, "-c", "user.email=cux@example.invalid",
		"-c", "user.name=cux", "merge", "--no-commit", "--no-ff", c.Facts.Head)
	ok := err == nil
	// Abort regardless, so the worktree removal is not fighting a
	// merge in progress.
	_, _ = work.RunGitForTest(co.Dir, "merge", "--abort")
	return &ok
}
