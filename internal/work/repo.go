package work

import "strings"

// Repository interrogation, kept here because this package already owns
// the git seam (RunGitForTest) and a second one would let two halves of
// cux describe different repositories -- the confusion WorkspaceRef
// exists to prevent.

// Head returns the current commit and branch of the repository at dir.
//
// Empty strings when there is no git, no commits yet, or a detached
// HEAD with no branch. Never an error: a workspace without git is a
// weaker identity, not a broken one, and every caller here has a
// sensible answer for "unknown".
func Head(dir string) (head, branch string) {
	if h, err := RunGitForTest(dir, "rev-parse", "HEAD"); err == nil {
		head = strings.TrimSpace(h)
	}
	if b, err := RunGitForTest(dir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		branch = strings.TrimSpace(b)
		if branch == "HEAD" {
			branch = "" // detached; the commit is the honest answer
		}
	}
	return head, branch
}

// ChangedSince reports which of paths have changed between since and
// the working tree.
//
// # Why nil and empty mean different things
//
// nil means the question could not be answered -- no git, or a commit
// this clone does not have, which happens routinely after a rebase or
// on a fresh shallow clone. Empty means it was answered and nothing
// moved.
//
// Callers must not collapse the two. Treating "cannot tell" as "changed"
// marks knowledge doubtful because a lookup failed, and a staleness
// marker that fires on unanswerable questions is one readers learn to
// ignore.
func ChangedSince(dir, since string, paths []string) []string {
	if since == "" || len(paths) == 0 {
		return nil
	}
	// Does this clone even have that commit? Without the check, a
	// diff against an unknown revision errors and looks the same as a
	// diff that found nothing.
	if _, err := RunGitForTest(dir, "cat-file", "-e", since+"^{commit}"); err != nil {
		return nil
	}
	args := append([]string{"diff", "--name-only", since, "--"}, paths...)
	out, err := RunGitForTest(dir, args...)
	if err != nil {
		return nil
	}
	changed := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			changed[l] = true
		}
	}
	// Intersected with what was ASKED about, not returned raw. git
	// answers in repository-relative paths and may report a rename's
	// other half; a caller comparing against its own anchor list would
	// otherwise see a path it never anchored to.
	out2 := []string{}
	for _, p := range paths {
		if changed[p] {
			out2 = append(out2, p)
		}
	}
	return out2
}

// The verbs Phase 15 needs, on the same seam.
//
// Here rather than in a new package for the reason repo.go's header
// already gives: a second git seam lets two halves of cux describe
// different repositories. There are already two (this and
// handoff.runGit); a third would be worse, and every one of these is a
// question about the repository work.WorkspaceRef already identifies.

// MergeBase returns the common ancestor of two revisions.
//
// Empty when there is none, or when either revision is unknown to this
// clone -- which happens routinely after a rebase or on a shallow
// clone, and is not the same as "they have diverged".
func MergeBase(dir, a, b string) string {
	out, err := RunGitForTest(dir, "merge-base", a, b)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// RevParse resolves a revision to a full SHA. Empty when unknown.
func RevParse(dir, rev string) string {
	out, err := RunGitForTest(dir, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// HasCommit reports whether this clone holds a commit.
//
// Distinct from RevParse returning empty for a malformed revision: the
// caller usually wants to tell "you gave me nonsense" from "your
// history does not contain that", and only the second is recoverable
// by fetching.
func HasCommit(dir, sha string) bool {
	if sha == "" {
		return false
	}
	_, err := RunGitForTest(dir, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// ChangedBetween returns the paths that differ between two commits.
//
// nil when the question cannot be answered -- the same distinction
// ChangedSince draws, and for the same reason: treating "cannot tell"
// as "nothing changed" would make an empty candidate look complete.
func ChangedBetween(dir, from, to string) []string {
	if from == "" || to == "" {
		return nil
	}
	out, err := RunGitForTest(dir, "diff", "--name-only", from, to)
	if err != nil {
		return nil
	}
	return splitLines(out)
}

// CommitsBetween returns the commit SHAs in to that are not in from,
// oldest last (git's own order).
func CommitsBetween(dir, from, to string) []string {
	if from == "" || to == "" {
		return nil
	}
	out, err := RunGitForTest(dir, "rev-list", from+".."+to)
	if err != nil {
		return nil
	}
	return splitLines(out)
}

// StatusLines returns the porcelain status lines, or nil when git
// cannot answer.
//
// Not "Status": work.Status is already the work-item lifecycle enum,
// and one of the two would have had to be renamed for a shorter name
// nobody needed.
//
// -uall so an untracked file in a new directory is named rather than
// collapsed to its directory. The sabotage harness learned that one the
// hard way, and a candidate built from a tree with unlisted untracked
// files would claim to be clean.
func StatusLines(dir string) []string {
	out, err := RunGitForTest(dir, "status", "--porcelain=v1", "-uall")
	if err != nil {
		return nil
	}
	return splitLines(out)
}

// Diff returns the textual diff between two commits, bounded by the
// caller.
//
// Returns the diff and whether it was TRUNCATED, rather than silently
// cutting: a reviewer handed a truncated diff with no indication would
// approve code it never saw, and that is the failure this whole phase
// is arranged around.
func Diff(dir, from, to string, maxBytes int) (text string, truncated bool) {
	if from == "" || to == "" {
		return "", false
	}
	out, err := RunGitForTest(dir, "diff", from, to)
	if err != nil {
		return "", false
	}
	if maxBytes > 0 && len(out) > maxBytes {
		return out[:maxBytes], true
	}
	return out, false
}

func splitLines(out string) []string {
	var res []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			res = append(res, l)
		}
	}
	return res
}
