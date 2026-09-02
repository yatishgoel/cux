// Package docsguard holds no code. It keeps the documentation honest
// about what can actually be installed.
//
// §38 wants one honest install path. Before Phase 17 the docs offered
// three, and all three 404'd — including the `curl … | sh` one-liner,
// whose own URL is a 404 on a private repository, so it was a 404 piped
// into a shell. A doc that advertises a broken path is worse than a doc
// that says nothing: it sends a new user to debug their network.
package docsguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The supported path, as it must appear.
const bootstrap = "gh api repos/yatishgoel/cux/contents/scripts/install.sh"

// Paths that do not work while this repository is private. Each may
// appear in the docs only near an explanation that it does not work.
var brokenPaths = []struct {
	command    string
	disclaimer []string // any one of these nearby makes the mention honest
}{
	{
		command: "npm install -g @yatishgoel/cux",
		disclaimer: []string{
			"not published", "not a working install path", "does not exist on the npm",
			"does not work", "old npm install", "if it were", "would work",
		},
	},
	{
		command: "raw.githubusercontent.com/yatishgoel/cux/main/scripts/install.sh",
		disclaimer: []string{
			"ever made public", "if this repository is ever", "public repository",
			"stops requiring", "404",
		},
	},
}

func markdownFiles(t *testing.T) []string {
	t.Helper()
	root := repoRoot(t)
	var out []string
	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if fi.IsDir() {
			switch fi.Name() {
			case ".git", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".md") {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	d, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Every mention of a path that does not work must sit near an
// explanation that it does not work.
//
// The phase docs are exempt: docs/phase17-release-audit.md exists
// precisely to record which paths 404 and why, and requiring a
// disclaimer beside each would be requiring it to disclaim itself.
func TestNoDocAdvertisesAPathThatDoesNotWork(t *testing.T) {
	const window = 25 // lines either side

	for _, f := range markdownFiles(t) {
		base := filepath.Base(f)
		if strings.HasPrefix(base, "phase17-") || base == "cux-distribution.md" ||
			base == "backlog-reconciliation-2026-08.md" {
			continue // these describe the problem; they are not instructions
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(b), "\n")

		for _, bp := range brokenPaths {
			for i, l := range lines {
				if !strings.Contains(l, bp.command) {
					continue
				}
				lo, hi := max(0, i-window), min(len(lines), i+window)
				near := strings.ToLower(strings.Join(lines[lo:hi], "\n"))
				ok := false
				for _, d := range bp.disclaimer {
					if strings.Contains(near, strings.ToLower(d)) {
						ok = true
						break
					}
				}
				if !ok {
					rel, _ := filepath.Rel(repoRoot(t), f)
					t.Errorf("%s:%d advertises %q with nothing nearby saying it does "+
						"not work. Every install path in the docs must either work or "+
						"say why it does not.", rel, i+1, bp.command)
				}
			}
		}
	}
}

// The two documents a new user actually reads must lead with the path
// that works.
func TestTheEntryPointsDocumentTheWorkingPath(t *testing.T) {
	for _, f := range []string{"README.md", filepath.Join("docs", "installation.md")} {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), f))
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		s := string(b)
		if !strings.Contains(s, bootstrap) {
			t.Errorf("%s does not document the supported install path", f)
			continue
		}
		// It must come before any mention of a path that does not work,
		// so a reader following the page top-down reaches the right one.
		at := strings.Index(s, bootstrap)
		for _, bp := range brokenPaths {
			if j := strings.Index(s, bp.command); j >= 0 && j < at {
				t.Errorf("%s mentions %q before the supported path; a reader "+
					"following the page top-down reaches the broken one first",
					f, bp.command)
			}
		}
	}
}

// §39: nothing about installing may require credentials to be configured
// first, and the docs must not imply otherwise.
//
// §40: removing the binary must not be described as removing the user's
// data — cux holds the only copy of some account backups.
func TestInstallationDocumentsUninstallWithoutDeletingUserData(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "installation.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ToLower(string(b))
	for _, need := range []string{"uninstall", "is not deleted with the binary"} {
		if !strings.Contains(s, need) {
			t.Errorf("docs/installation.md does not cover %q (§40)", need)
		}
	}
	if !strings.Contains(s, "experimental") {
		t.Error("docs/installation.md does not label the unverified platform, " +
			"so a cross-build reads as a supported platform (§8)")
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
