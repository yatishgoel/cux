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

// CheckoutAt creates a disposable checkout at a commit.
//
// # A local clone, not a linked worktree
//
// A worktree was the first design and it is the weaker one. Its `.git`
// is a FILE pointing back into the author's repository, so the two
// share object storage, refs and metadata -- and a reviewer's runtime
// that decides to write anything git-shaped is writing into the
// author's repository, which is exactly what this function exists to
// prevent.
//
// `clone --local` hardlinks the objects, so it costs about what a
// worktree does, and the result is an independent repository: its own
// .git directory, its own refs, nothing shared that a confused reviewer
// can reach. Close becomes a plain RemoveAll with no worktree
// bookkeeping to leak.
//
// It also removed a stall. The first live cross-provider review pointed
// a Codex runtime at a linked worktree; the model answered and the turn
// never reached a terminal state. A worktree is an unusual repository
// shape and cux has no reason to make a provider's runtime deal with
// one when an ordinary clone is available -- that is a hypothesis about
// the cause, but the change is right on its own terms.
//
// repo is any directory inside the repository. The caller must Close.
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
	if out, err := work.RunGitForTest(repo, "clone", "--local", "--no-checkout",
		"--quiet", repo, dir); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("integrate: cloning for review: %v\n%s", err, out)
	}
	if out, err := work.RunGitForTest(dir, "checkout", "--quiet", "--detach", sha); err != nil {
		_ = os.RemoveAll(tmp)
		return nil, fmt.Errorf("integrate: checking out %s for review: %v\n%s", short(sha), err, out)
	}
	return &Checkout{Dir: dir, Head: sha, repo: repo, tmp: tmp}, nil
}

// Close removes the checkout.
//
// One RemoveAll, because a clone owns everything under it. Nothing here
// touches the source repository -- there is no shared state left to
// clean up, which is the other reason a clone beats a worktree.
func (c *Checkout) Close() {
	if c == nil {
		return
	}
	_ = os.RemoveAll(c.tmp)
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
