// Command sabotage runs the safety audit (#117).
//
// Each entry in scripts/sabotage.json breaks one safety property on
// purpose and then runs the tests that are supposed to notice. The
// audit's claim is not "these tests pass" — passing tests prove nothing
// about a property nobody asserted. The claim is that removing each
// guard MAKES A TEST FAIL, which is the only evidence that the guard is
// covered rather than merely present.
//
// Two rules make the result mean something:
//
//   - A sabotage that does not COMPILE is reported as inconclusive, not
//     as caught. A broken edit tells you nothing about the tests.
//   - A sabotage that SURVIVES is a finding. The honest response is to
//     record the gap, not to weaken the claim it was meant to support.
//
// # The developer's working tree is never modified
//
// Every sabotage is applied inside a DISPOSABLE GIT WORKTREE created
// from HEAD, and destroyed when the run ends. Nothing here writes to
// the tree you are working in except the marker file.
//
// That is the second design. The first mutated the working tree
// directly and restored it with `git checkout -- .` after every
// sabotage, and it twice damaged development state: once by having a
// commit sweep a sabotage into the repository, and once by reverting
// three files that were being written while a sweep ran in the
// background. docs/sabotage-harness-incident.md is the post-mortem.
//
// The lesson there is worth keeping next to the code. A preflight
// cleanliness check answers a question about ONE MOMENT; a forty-minute
// run then treats that answer as a guarantee for its whole length. No
// amount of re-checking fixes that, because the repository-wide restore
// destroys the evidence before the next check can see it. The only fix
// that removes the class rather than the instance is to not write there
// at all.
//
// Usage:
//
//	go run ./scripts/sabotage           # all of them
//	go run ./scripts/sabotage S04 S05   # only these
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

type sabotage struct {
	ID       string   `json:"id"`
	Property string   `json:"property"`
	File     string   `json:"file"`
	Old      string   `json:"old"`
	New      string   `json:"new"`
	Packages []string `json:"packages"`
	// Also is a second edit applied with the first. Some properties can
	// only be broken by changing two places at once — sabotaging one
	// half alone leaves code that does not compile, which proves
	// nothing about the tests.
	Also *edit `json:"also,omitempty"`
}

type edit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type manifest struct {
	Sabotages []sabotage `json:"sabotages"`
}

type outcome int

const (
	caught outcome = iota
	survived
	inconclusive
)

func (o outcome) String() string {
	switch o {
	case caught:
		return "CAUGHT"
	case survived:
		return "SURVIVED"
	}
	return "INCONCLUSIVE"
}

// markerFile says a sabotage run is in progress.
//
// Not under .git and not a dotfile the tooling ignores: it must be
// visible to `git status` too, so a human who commits mid-run sees it
// in the staged list.
const markerFile = "SABOTAGE-IN-PROGRESS"

func main() {
	dev, err := repoRoot()
	if err != nil {
		fail(err)
	}
	if err := validateRepository(dev); err != nil {
		fail(err)
	}
	var m manifest
	b, err := os.ReadFile(filepath.Join(dev, "scripts", "sabotage.json"))
	if err != nil {
		fail(err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		fail(err)
	}

	only := map[string]bool{}
	for _, a := range os.Args[1:] {
		only[strings.ToUpper(a)] = true
	}

	// ORDER MATTERS, and this is the order:
	//
	//	resolve  ->  validate  ->  assert clean  ->  marker  ->  isolate  ->  mutate
	//
	// Every check that can refuse runs before anything is created or
	// written. The previous design created the marker and began
	// mutating, and discovered problems afterwards -- at which point
	// its only recourse was a repository-wide restore, which is what
	// destroyed uncommitted work.
	if err := assertClean(dev); err != nil {
		fail(err)
	}
	if err := assertNoMarker(dev); err != nil {
		fail(err)
	}

	// The marker goes in the DEVELOPER's tree, not the worktree.
	//
	// Its job is to tell a human that a sweep is running, and the human
	// is here. It no longer means "this tree is sabotaged" -- with
	// isolation that is never true -- so its meaning has narrowed to
	// "a sweep is in flight; results you see may be confusing and the
	// machine is busy". TestNoSabotageIsInTheTreeRightNow still fails
	// while it exists, which is the behaviour the inventory audit
	// depends on and which stopped a mid-sweep commit once already.
	//
	// It is deliberately NOT copied into the worktree: every sabotage
	// runs `go test` in there, and a marker in the tree under test
	// would fail the inventory package for every single one.
	if err := os.WriteFile(filepath.Join(dev, markerFile), []byte(markerContent(os.Getpid())), 0o600); err != nil {
		fail(err)
	}
	clearMarker := func() { _ = os.Remove(filepath.Join(dev, markerFile)) }
	cleanup = clearMarker

	// Now, and only now, somewhere disposable.
	work, removeWork, err := isolate(dev)
	if err != nil {
		clearMarker()
		fail(err)
	}
	cleanup = func() { removeWork(); clearMarker() }

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; cleanup(); os.Exit(130) }()
	defer cleanup()

	// restore undoes one sabotage before the next is applied.
	//
	// Still repository-wide, and now harmless: it runs inside a
	// worktree this process created from HEAD and will delete, where
	// there is nothing to lose. The error is checked rather than
	// discarded -- a restore that silently failed would leave the next
	// sabotage stacked on this one, and every result after it would be
	// about a tree nobody described.
	restore := func() {
		if out, err := run(work, "git", "checkout", "--", "."); err != nil {
			cleanup()
			fail(fmt.Errorf("could not undo a sabotage in the worktree: %v\n%s", err, out))
		}
	}

	var counts = map[outcome]int{}
	for _, s := range m.Sabotages {
		if len(only) > 0 && !only[s.ID] {
			continue
		}
		o, detail := apply(work, s)
		restore()
		counts[o]++
		line := fmt.Sprintf("%-4s %-12s %s", s.ID, o, s.Property)
		if detail != "" {
			line += "\n         " + detail
		}
		fmt.Println(line)
	}

	// The three outcomes must account for every sabotage that ran.
	//
	// Printed as an equation rather than three numbers a reader adds up
	// themselves, because that addition went wrong once: a Phase 10
	// report said "130 total, 127 caught, 2 survived, 0 inconclusive"
	// -- numbers that do not sum, from a manifest of 129, because the
	// total was written from memory instead of counted. An audit whose
	// headline figure is hand-arithmetic is an audit that can be wrong
	// about the only thing it reports.
	ran := counts[caught] + counts[survived] + counts[inconclusive]
	fmt.Printf("\n%d sabotages ran: %d caught + %d survived + %d inconclusive\n",
		ran, counts[caught], counts[survived], counts[inconclusive])
	if len(only) == 0 {
		fmt.Printf("manifest holds %d sabotages\n", len(m.Sabotages))
		if ran != len(m.Sabotages) {
			// Not a warning. A sweep that skipped a sabotage silently
			// is a sweep whose green result means less than it says.
			fmt.Fprintf(os.Stderr,
				"sabotage: %d of %d manifest entries produced no outcome; the sweep is incomplete\n",
				len(m.Sabotages)-ran, len(m.Sabotages))
			exit(1)
		}
	}
	if counts[survived] > 0 || counts[inconclusive] > 0 {
		fmt.Println("\nA survivor means the property is not covered by a test.")
		fmt.Println("An inconclusive means the sabotage did not compile and proved nothing.")
		exit(1)
	}
}

// markerContent is what a human finds if they look, and what a tool
// needs to tell a live run from a corpse.
//
// The PID is the point. Before isolation the marker meant "this tree is
// sabotaged", and failing every test run while it existed was right.
// Now the tree is never sabotaged, so failing on a LIVE run would be
// crying wolf -- and a check that cries wolf gets ignored on the day it
// is right.
//
// What still needs a human is a STALE marker: a run that died leaves
// one behind, and the next sweep then refuses to start. Recording the
// pid lets the inventory guard fail for exactly that and stay quiet
// otherwise.
func markerContent(pid int) string {
	return fmt.Sprintf("pid %d\n"+
		"A sabotage run is in progress, in a temporary worktree.\n"+
		"Your working tree is NOT being modified.\n"+
		"If that process is gone, this file is stale and can be deleted.\n", pid)
}

// validateRepository refuses anything that is not this repository.
//
// The runner deletes a worktree and runs `git checkout` inside it. Both
// are safe only if it has correctly identified where it is, so being
// wrong about that is the one mistake with no recovery.
func validateRepository(root string) error {
	for _, want := range []string{"go.mod", filepath.Join("scripts", "sabotage.json")} {
		if _, err := os.Stat(filepath.Join(root, want)); err != nil {
			return fmt.Errorf("%s does not look like the cux repository: no %s", root, want)
		}
	}
	return nil
}

// assertClean refuses to run against a repository with work in it.
//
// # What this does and does not promise, now
//
// It no longer promises that your files will survive -- the worktree
// does that, structurally, and does it for edits made DURING the run
// which no check could cover. What it promises is that the sweep tested
// the commit you think it did: the worktree is built from HEAD, so
// uncommitted work is not in it, and a green result on a dirty tree
// would describe code you are not looking at.
//
// -uall rather than the default, and the reason is not hypothetical:
// an untracked file can be a new package a sabotage's anchor lives in,
// and `--porcelain` alone collapses an untracked DIRECTORY to one entry
// while `-uall` names the files. Unmerged paths appear in the same
// output and are refused with everything else -- a sweep during a
// conflicted merge would be reporting on a tree that does not build.
func assertClean(root string) error {
	out, err := run(root, "git", "status", "--porcelain=v1", "-uall")
	if err != nil {
		return fmt.Errorf("cannot read the repository status: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return fmt.Errorf("the repository has uncommitted work, so a sweep would report on "+
		"a commit you are not looking at. Commit or stash first:\n%s", out)
}

// assertNoMarker refuses to start on top of another run.
//
// Two concurrent sweeps would each create a worktree and each remove
// one on the way out, and the loser's `git worktree remove` would run
// while the winner was still using it.
func assertNoMarker(root string) error {
	p := filepath.Join(root, markerFile)
	if _, err := os.Stat(p); err == nil {
		return fmt.Errorf("%s exists: another sweep is running, or one died. "+
			"Delete it if nothing is going", p)
	}
	return nil
}

// isolate creates the disposable worktree every sabotage is applied in.
//
// Detached at HEAD, so it holds exactly the committed state assertClean
// just vouched for and no branch can be moved by anything that happens
// inside it.
//
// Under the OS temp directory rather than beside the repository: a
// worktree inside the repository would appear in `git status -uall`,
// which would make the very check that guards this refuse the next run.
func isolate(dev string) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "cux-sabotage-")
	if err != nil {
		return "", nil, fmt.Errorf("cannot create a temporary directory: %w", err)
	}
	work := filepath.Join(tmp, "tree")
	if out, err := run(dev, "git", "worktree", "add", "--detach", "--quiet", work, "HEAD"); err != nil {
		_ = os.RemoveAll(tmp)
		return "", nil, fmt.Errorf("cannot create the sabotage worktree: %v\n%s", err, out)
	}
	remove := func() {
		// --force because the worktree is deliberately dirty when a run
		// is interrupted, and prune afterwards so an administrative
		// record is not left behind pointing at a deleted directory.
		_, _ = run(dev, "git", "worktree", "remove", "--force", work)
		_ = os.RemoveAll(tmp)
		_, _ = run(dev, "git", "worktree", "prune")
	}
	return work, remove, nil
}

func apply(root string, s sabotage) (outcome, string) {
	path := filepath.Join(root, s.File)
	src, err := os.ReadFile(path)
	if err != nil {
		return inconclusive, "cannot read " + s.File + ": " + err.Error()
	}
	if !strings.Contains(string(src), s.Old) {
		// The code moved. That is not a pass — the manifest is stale and
		// the property is no longer being checked at all.
		return inconclusive, "the manifest's anchor is no longer in " + s.File + "; this sabotage checked nothing"
	}
	edited := strings.Replace(string(src), s.Old, s.New, 1)
	if s.Also != nil {
		if !strings.Contains(edited, s.Also.Old) {
			return inconclusive, "the manifest's second anchor is no longer in " + s.File
		}
		edited = strings.Replace(edited, s.Also.Old, s.Also.New, 1)
	}
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		return inconclusive, err.Error()
	}
	if out, err := run(root, "go", "build", "./..."); err != nil {
		return inconclusive, "did not compile: " + lastLine(out)
	}
	// A bounded timeout, because a sabotage can deadlock rather than
	// fail: without one, a single hung test spends the whole run's
	// budget waiting for go test's ten-minute default.
	args := append([]string{"test", "-count=1", "-timeout", "120s"}, s.Packages...)
	out, err := run(root, "go", args...)
	if err != nil {
		return caught, firstFailure(out)
	}
	return survived, "the suite stayed green with this guard removed"
}

func run(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func repoRoot() (string, error) {
	out, err := run(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not in a git repository: %s", out)
	}
	return strings.TrimSpace(out), nil
}

func firstFailure(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "--- FAIL") {
			return strings.TrimSpace(l)
		}
	}
	return "tests failed"
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// cleanup undoes what a run leaves behind.
//
// A package-level hook rather than a defer, because every exit here is
// os.Exit, which does not run defers -- and the first version proved
// that the hard way: the survivors path exited straight past the
// deferred clearMarker and left SABOTAGE-IN-PROGRESS in the tree, so
// the very guard added to catch a mid-run commit then failed every
// later test run. A cleanup that only runs on the happy path is not a
// cleanup.
var cleanup = func() {}

func exit(code int) {
	cleanup()
	os.Exit(code)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "sabotage:", err)
	exit(1)
}
