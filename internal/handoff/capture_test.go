package handoff

import (
	"os"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

func fakeGit(t *testing.T, answers map[string]string) {
	t.Helper()
	orig := runGit
	origWs := work.RunGitForTest
	t.Cleanup(func() { runGit = orig; work.RunGitForTest = origWs })
	f := func(dir string, args ...string) (string, error) {
		if v, ok := answers[strings.Join(args, " ")]; ok {
			if v == "" {
				return "", os.ErrNotExist
			}
			return v, nil
		}
		return "", os.ErrNotExist
	}
	runGit = f
	work.RunGitForTest = f
}

func gitAnswers(dir, head, branch, status string) map[string]string {
	return map[string]string{
		"rev-parse --show-toplevel":    dir,
		"rev-parse --abbrev-ref HEAD":  branch,
		"rev-parse HEAD":               head,
		"status --porcelain=v1":        status,
		"remote get-url origin":        "https://github.com/example/repo.git",
		"rev-parse --git-common-dir":   dir + "/.git",
		"rev-parse --absolute-git-dir": dir + "/.git",
	}
}

// The spine is read from git, and it works with no model.
//
// §47: cux must be able to produce a valid minimal handoff when the
// source runtime is gone, and the factual spine is exactly what
// survives that.
func TestTheSpineIsCapturedFromGitWithoutAModel(t *testing.T) {
	dir := t.TempDir()
	fakeGit(t, gitAnswers(dir, "abc123", "feature/x", " M internal/a.go\n?? notes.txt"))

	v := Capture(dir, Source{Provider: provider.Claude, Session: provider.SessionRef{Provider: provider.Claude, ID: "c1"}})
	if v.Branch != "feature/x" || v.Head != "abc123" {
		t.Fatalf("git facts not captured: %+v", v)
	}
	if !v.Dirty || len(v.ChangedFiles) != 2 {
		t.Errorf("dirty state not captured: %+v", v.ChangedFiles)
	}
	if v.CapturedAt.IsZero() {
		t.Error("no capture time, so Build will refuse it")
	}
	// The entries are PATHS, exactly. Asserted by value rather than by
	// shape: sabotage kept the porcelain status prefix ("M a.go") and
	// a shape check passed it, because a wrong path is still short and
	// has no newline. A receiver given "M internal/a.go" cannot find
	// the file.
	want := map[string]bool{"internal/a.go": true, "notes.txt": true}
	for _, f := range v.ChangedFiles {
		if !want[f] {
			t.Errorf("changed-file entry %q is not a bare path", f)
		}
	}
}

// Capture never reads a file's contents.
//
// The property behind "paths only": §27 says shipping arbitrary
// uncommitted source across a vendor boundary is not something a user
// asked for. Asserted on the SOURCE, because the behavioural version
// only catches a leak somebody already wrote, and this catches the
// call that would enable one.
func TestCaptureNeverReadsFileContents(t *testing.T) {
	b, err := os.ReadFile("capture.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, forbidden := range []string{
		"os.ReadFile", "os.Open", "ioutil.ReadFile", "io.ReadAll",
		`"diff"`, "git diff",
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("capture.go references %s; the verified half carries paths, never contents", forbidden)
		}
	}
}

// A non-repository gets an envelope with empty facts, not invented
// ones.
func TestANonRepositoryCapturesNothingRatherThanInventingIt(t *testing.T) {
	fakeGit(t, map[string]string{})
	v := Capture(t.TempDir(), Source{Provider: provider.Codex})
	if v.Branch != "" || v.Head != "" {
		t.Errorf("invented git facts: %+v", v)
	}
	if v.Workspace.ID == "" {
		t.Error("no workspace identity at all")
	}
	// And it can still build an envelope: a handoff with no git facts
	// is weaker, not impossible.
	if _, err := Build("w1", v, Asserted{Objective: "something"}); err != nil {
		t.Errorf("a non-repository handoff was refused: %v", err)
	}
}

// The receiver verifies again, and divergence is reported not resolved.
func TestTheReceiverVerifiesAgain(t *testing.T) {
	dir := t.TempDir()
	fakeGit(t, gitAnswers(dir, "abc123", "main", ""))
	v := Capture(dir, Source{Provider: provider.Claude})
	e, err := Build("w1", v, Asserted{})
	if err != nil {
		t.Fatal(err)
	}

	// Same everything.
	if d := Compare(e, Capture(dir, Source{})); d != Exact {
		t.Errorf("identical state compared as %q", d)
	}

	// Somebody kept working: same commit, new uncommitted files.
	fakeGit(t, gitAnswers(dir, "abc123", "main", " M other.go"))
	if d := Compare(e, Capture(dir, Source{})); d != DirtyChanged {
		t.Errorf("new uncommitted work compared as %q", d)
	} else if d.Material() {
		t.Error("uncommitted work was reported as material divergence")
	}

	// The branch moved: the receiver is looking at different code from
	// the one the context describes.
	fakeGit(t, gitAnswers(dir, "def456", "main", ""))
	d := Compare(e, Capture(dir, Source{}))
	if d != Moved {
		t.Errorf("a moved HEAD compared as %q", d)
	}
	if !d.Material() {
		t.Error("a moved HEAD is not material; a receiver would not be told")
	}

	// A different workspace entirely.
	other := t.TempDir()
	fakeGit(t, map[string]string{})
	if got := Compare(e, Capture(other, Source{})); got != DifferentWorkspace {
		t.Errorf("a different workspace compared as %q", got)
	}
}
