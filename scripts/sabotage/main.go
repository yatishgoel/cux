// Command sabotage runs the Phase 7G safety audit (#117).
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
// Every edit is reverted before the next one runs, and the working tree
// is restored on any exit path including a signal.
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
	root, err := repoRoot()
	if err != nil {
		fail(err)
	}
	var m manifest
	b, err := os.ReadFile(filepath.Join(root, "scripts", "sabotage.json"))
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

	// The tree must be clean, or a restore cannot be trusted to have
	// put back what was there.
	if out, err := run(root, "git", "status", "--porcelain"); err != nil {
		fail(err)
	} else if strings.TrimSpace(out) != "" {
		fail(fmt.Errorf("working tree is dirty; refusing to edit files it would then restore:\n%s", out))
	}

	// A marker, for the whole length of the run.
	//
	// The tree is deliberately mutated between the apply and the
	// restore, and anything that reads the tree in that window sees a
	// sabotage as though it were the code. That is not hypothetical: a
	// commit made while this was running in the background swept
	// `_ = sess.Reserve` into the repository, disabling the ownership
	// reservation that stops two cux roots capturing one credential.
	// The suite caught it, but only because CI ran later.
	//
	// TestNoSabotageIsInTheTreeRightNow fails while this file exists,
	// so any test run -- and so any commit whose suite is run -- in that
	// window fails loudly instead of passing on sabotaged code.
	markerText := "A sabotage run is in progress. The working tree is not the code.\n" +
		"Delete this file only if no sabotage run is going.\n"
	if err := os.WriteFile(filepath.Join(root, markerFile), []byte(markerText), 0o600); err != nil {
		fail(err)
	}

	// Restore on any exit path, including Ctrl-C. A sabotage left in
	// the tree is a booby trap for whoever runs the next command.
	restore := func() { _, _ = run(root, "git", "checkout", "--", ".") }
	clearMarker := func() { _ = os.Remove(filepath.Join(root, markerFile)) }
	cleanup = func() { restore(); clearMarker() }
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; cleanup(); os.Exit(130) }()
	defer cleanup()

	var results []string
	counts := map[outcome]int{}
	for _, s := range m.Sabotages {
		if len(only) > 0 && !only[s.ID] {
			continue
		}
		o, detail := apply(root, s)
		restore()
		counts[o]++
		line := fmt.Sprintf("%-4s %-12s %s", s.ID, o, s.Property)
		if detail != "" {
			line += "\n         " + detail
		}
		results = append(results, line)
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
