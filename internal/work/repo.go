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
