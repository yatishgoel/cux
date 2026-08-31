package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Sabotaging the sabotage harness.
//
// # Why this file exists
//
// Twice this harness has damaged development state -- once by having a
// commit sweep a sabotage into the repository, once by reverting three
// files that were being written while a sweep ran. See
// docs/sabotage-harness-incident.md.
//
// Neither was caught by a test, because the harness had none. A tool
// whose entire job is to mutate a repository and put it back was the
// one piece of this project with no assertion that it puts it back.
//
// The property every test here defends is one sentence: USER WORK IS
// NEVER ALTERED. Not "is restored afterwards" -- never altered, because
// a restore is a promise about a file the runner already overwrote.

// binary builds the runner once for the whole file.
//
// A real binary invoked as a subprocess, not the functions called
// in-process: the failure being regressed against was about ORDER --
// what runs before the first write -- and calling the pieces directly
// would be asserting the order the test itself chose.
func binary(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the harness shells out to git and go with POSIX assumptions")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "sabotage")
	cmd := exec.Command("go", "build", "-o", out, ".")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the runner: %v\n%s", err, b)
	}
	return out
}

// fixture is a disposable repository shaped enough like cux for the
// runner to accept it: a module, a manifest, a package, and a test.
type fixture struct {
	dir string
	t   *testing.T
}

func newFixture(t *testing.T, sabotages []sabotage) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{dir: dir, t: t}

	f.write("go.mod", "module example.test/fixture\n\ngo 1.21\n")
	f.write("guard/guard.go", `package guard

// Allowed reports whether n is within the limit.
func Allowed(n int) bool {
	if n > 10 {
		return false
	}
	return true
}
`)
	f.write("guard/guard_test.go", `package guard

import (
	"os"
	"testing"
	"time"
)

func TestTheLimitIsEnforced(t *testing.T) {
	if Allowed(11) {
		t.Error("the limit was not enforced")
	}
}

// TestObserveTheDeveloperTree runs INSIDE a sabotage, at the moment the
// mutation exists, and reports what the developer's repository looks
// like from there.
//
// This is the only way to test isolation honestly. Checking the tree
// after the run passes even when the runner mutated it, because the
// restore puts it back -- which is precisely the confusion that let the
// first version of these tests miss a broken guard.
func TestObserveTheDeveloperTree(t *testing.T) {
	report, dev := os.Getenv("HARNESS_REPORT"), os.Getenv("HARNESS_DEVFILE")
	if report == "" || dev == "" {
		t.Skip("not running under the harness test")
	}
	b, err := os.ReadFile(dev)
	if err != nil {
		b = []byte("UNREADABLE: " + err.Error())
	}
	if err := os.WriteFile(report, b, 0o644); err != nil {
		t.Fatal(err)
	}

	// A handshake, when the outer test asked for one: announce that a
	// sabotage is applied RIGHT NOW, then wait to be released. Without
	// it, testing what happens to work created mid-run is a race the
	// test usually loses.
	if flag := os.Getenv("HARNESS_INFLIGHT"); flag != "" {
		if err := os.WriteFile(flag, []byte("now"), 0o644); err != nil {
			t.Fatal(err)
		}
		proceed := os.Getenv("HARNESS_PROCEED")
		for i := 0; i < 600; i++ {
			if _, err := os.Stat(proceed); err == nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the outer test never released this one")
	}
}
`)
	b, err := json.MarshalIndent(manifest{Sabotages: sabotages}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	f.write("scripts/sabotage.json", string(b))

	f.git("init", "-q", "-b", "main")
	f.git("config", "user.email", "harness@example.test")
	f.git("config", "user.name", "harness")
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "baseline")
	return f
}

// theWorkingSabotage breaks the fixture's guard in a way its test catches.
func theWorkingSabotage() sabotage {
	return sabotage{
		ID: "F01", Property: "the limit is enforced",
		File:     "guard/guard.go",
		Old:      "\tif n > 10 {\n\t\treturn false\n\t}\n",
		New:      "",
		Packages: []string{"./guard/"},
	}
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=harness", "GIT_AUTHOR_EMAIL=harness@example.test",
		"GIT_COMMITTER_NAME=harness", "GIT_COMMITTER_EMAIL=harness@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (f *fixture) status() string { return f.git("status", "--porcelain=v1", "-uall") }

// snapshot hashes every file in the repository except .git.
//
// Bytes, not mtimes: the claim is that content is untouched, and a
// runner that rewrote a file with identical content would still have
// written where it must not.
func (f *fixture) snapshot() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	err := filepath.Walk(f.dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(f.dir, p)
		if rerr != nil {
			return rerr
		}
		if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// run invokes the built runner against the fixture.
func (f *fixture) run(t *testing.T, bin string, args ...string) (string, error) {
	t.Helper()
	return f.runEnv(t, bin, nil, args...)
}

func (f *fixture) runEnv(t *testing.T, bin string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = f.dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// assertUnchanged is the property, in one place.
func assertUnchanged(t *testing.T, before, after map[string]string, status, statusAfter string) {
	t.Helper()
	for path, sum := range before {
		got, ok := after[path]
		if !ok {
			t.Errorf("the runner DELETED %s", path)
			continue
		}
		if got != sum {
			t.Errorf("the runner MODIFIED %s", path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			t.Errorf("the runner left %s behind", path)
		}
	}
	if status != statusAfter {
		t.Errorf("git status changed:\n  before: %q\n  after:  %q", status, statusAfter)
	}
}

// --- The four shapes of a dirty tree ---------------------------------

func TestARunAgainstADirtyTreeRefusesAndChangesNothing(t *testing.T) {
	bin := binary(t)

	for _, tc := range []struct {
		name  string
		dirty func(f *fixture)
	}{
		{"unstaged", func(f *fixture) {
			f.write("guard/guard.go", "package guard\n\n// edited, not committed\nfunc Allowed(int) bool { return true }\n")
		}},
		{"staged", func(f *fixture) {
			f.write("guard/extra.go", "package guard\n\nconst Extra = 1\n")
			f.git("add", "guard/extra.go")
		}},
		{"untracked", func(f *fixture) {
			f.write("notes.md", "half-written thoughts\n")
		}},
		{"untracked in a new directory", func(f *fixture) {
			// --porcelain alone collapses this to "newpkg/" and names no
			// file; -uall is what makes it visible.
			f.write("newpkg/thing.go", "package newpkg\n")
		}},
		{"mixed", func(f *fixture) {
			f.write("guard/guard.go", "package guard\n\nfunc Allowed(int) bool { return true }\n")
			f.write("guard/extra.go", "package guard\n\nconst Extra = 1\n")
			f.git("add", "guard/extra.go")
			f.write("notes.md", "half-written thoughts\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, []sabotage{theWorkingSabotage()})
			tc.dirty(f)

			before, statusBefore := f.snapshot(), f.status()
			if strings.TrimSpace(statusBefore) == "" {
				t.Fatal("the fixture is not actually dirty; this test would pass vacuously")
			}

			out, err := f.run(t, bin)
			if err == nil {
				t.Fatalf("the runner accepted a dirty tree:\n%s", out)
			}
			if !strings.Contains(out, "uncommitted work") {
				t.Errorf("the refusal does not say why:\n%s", out)
			}

			assertUnchanged(t, before, f.snapshot(), statusBefore, f.status())

			if _, err := os.Stat(filepath.Join(f.dir, markerFile)); err == nil {
				t.Error("a run that refused still left a marker behind")
			}
		})
	}
}

// Isolation, observed from INSIDE a running sabotage.
//
// # Why this cannot be checked afterwards
//
// The first version snapshotted the repository before and after the run
// and compared. It passed even with isolation removed, because the
// runner restores what it mutates -- so the two snapshots matched and
// the guard looked covered when it was not. Sabotaging the isolation
// (S205) SURVIVED, which is how the hole was found, and it is the same
// confusion that made the original harness look safe.
//
// The property is not "the tree is put back". It is "the tree is never
// written to", and only something watching while the mutation exists
// can tell those apart. So the fixture's own test reads the DEVELOPER's
// copy of the file being sabotaged and reports what it sees.
func TestTheDevelopersTreeIsPristineWhileASabotageIsApplied(t *testing.T) {
	bin := binary(t)
	f := newFixture(t, []sabotage{theWorkingSabotage()})

	devFile := filepath.Join(f.dir, "guard", "guard.go")
	pristine, err := os.ReadFile(devFile)
	if err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(t.TempDir(), "seen")

	out, err := f.runEnv(t, bin, []string{
		"HARNESS_REPORT=" + report,
		"HARNESS_DEVFILE=" + devFile,
	})
	if err != nil {
		t.Fatalf("a clean run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "CAUGHT") {
		t.Fatalf("the fixture sabotage was not applied, so nothing was observed:\n%s", out)
	}

	seen, err := os.ReadFile(report)
	if err != nil {
		t.Fatalf("the in-flight observer never ran, so this test proves nothing: %v", err)
	}
	if string(seen) != string(pristine) {
		t.Errorf("while a sabotage was applied, the DEVELOPER's file read as:\n%s\n"+
			"It should have been untouched:\n%s\n"+
			"The runner is mutating the working tree instead of an isolated worktree.",
			seen, pristine)
	}
}

// The exact Phase 13 failure: work created WHILE a sweep runs.
//
// Not the dirty-tree case above -- that one the old preflight already
// handled. This is the one it could not: the tree was clean when the
// run started and the edits came later.
//
// Deterministic by handshake rather than by racing. The fixture's test
// announces that a sabotage is applied and blocks; this test makes its
// edits and releases it. A busy loop hoping to land inside the window
// is a test that passes for the wrong reason on a fast machine.
func TestWorkCreatedDuringARunSurvivesIt(t *testing.T) {
	bin := binary(t)
	f := newFixture(t, []sabotage{theWorkingSabotage()})

	if strings.TrimSpace(f.status()) != "" {
		t.Fatal("the fixture did not start clean; this is the mid-run case, not the dirty case")
	}

	sync := t.TempDir()
	inflight := filepath.Join(sync, "inflight")
	proceed := filepath.Join(sync, "proceed")

	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := f.runEnv(t, bin, []string{
			"HARNESS_REPORT=" + filepath.Join(sync, "seen"),
			"HARNESS_DEVFILE=" + filepath.Join(f.dir, "guard", "guard.go"),
			"HARNESS_INFLIGHT=" + inflight,
			"HARNESS_PROCEED=" + proceed,
		})
		done <- result{out, err}
	}()

	var reached bool
	for i := 0; i < 600; i++ {
		if _, err := os.Stat(inflight); err == nil {
			reached = true
			break
		}
		select {
		case r := <-done:
			t.Fatalf("the run finished before any sabotage was applied:\n%s\n%v", r.out, r.err)
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !reached {
		t.Fatal("the fixture never signalled that a sabotage was applied")
	}

	// The edits that were lost in Phase 13: one new file, one tracked
	// file changed. The tracked one is what actually happened; an
	// untracked file survived `git checkout -- .` by luck.
	const newFile = "package guard\n\n// written while the sweep was running\nconst InFlight = true\n"
	const editedTracked = "package guard\n\n// edited mid-sweep\nfunc Allowed(n int) bool { return n <= 10 }\n"
	f.write("guard/inflight.go", newFile)
	f.write("guard/guard.go", editedTracked)

	if err := os.WriteFile(proceed, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	<-done

	got, err := os.ReadFile(filepath.Join(f.dir, "guard/inflight.go"))
	if err != nil {
		t.Fatalf("the file created during the run is GONE: %v", err)
	}
	if string(got) != newFile {
		t.Errorf("the file created during the run was rewritten:\n%s", got)
	}
	tracked, err := os.ReadFile(filepath.Join(f.dir, "guard/guard.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(tracked) != editedTracked {
		t.Errorf("a TRACKED file edited during the run was reverted.\n"+
			"This is the Phase 13 incident, reproduced:\n%s", tracked)
	}
}

func TestTheTemporaryWorktreeIsGoneAfterwards(t *testing.T) {
	bin := binary(t)
	f := newFixture(t, []sabotage{theWorkingSabotage()})
	if out, err := f.run(t, bin); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	list := f.git("worktree", "list")
	if strings.Count(strings.TrimSpace(list), "\n") != 0 {
		t.Errorf("a worktree was left registered:\n%s", list)
	}
	if strings.Contains(list, "cux-sabotage-") {
		t.Errorf("the sabotage worktree survived:\n%s", list)
	}
}

// The marker names the run that owns it.
//
// Read while a sabotage is applied, via the same handshake the
// isolation test uses -- afterwards the marker is gone, which is the
// point of it.
//
// Without the pid, a marker left by a dead run is indistinguishable
// from one belonging to a live sweep, and the inventory guard has to
// treat every marker as an emergency. That is the cry-wolf shape this
// project deletes checks for, so the pid is what lets the guard stay
// quiet during a normal run and speak up for a corpse.
func TestTheMarkerNamesTheRunThatOwnsIt(t *testing.T) {
	bin := binary(t)
	f := newFixture(t, []sabotage{theWorkingSabotage()})

	sync := t.TempDir()
	inflight := filepath.Join(sync, "inflight")
	proceed := filepath.Join(sync, "proceed")

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.runEnv(t, bin, []string{
			"HARNESS_REPORT=" + filepath.Join(sync, "seen"),
			"HARNESS_DEVFILE=" + filepath.Join(f.dir, "guard", "guard.go"),
			"HARNESS_INFLIGHT=" + inflight,
			"HARNESS_PROCEED=" + proceed,
		})
	}()

	var reached bool
	for i := 0; i < 600; i++ {
		if _, err := os.Stat(inflight); err == nil {
			reached = true
			break
		}
		select {
		case <-done:
			t.Fatal("the run finished before a sabotage was applied")
		default:
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !reached {
		t.Fatal("the fixture never signalled")
	}

	b, err := os.ReadFile(filepath.Join(f.dir, markerFile))
	if err != nil {
		_ = os.WriteFile(proceed, []byte("go"), 0o644)
		<-done
		t.Fatalf("no marker while a sabotage was applied: %v", err)
	}
	_ = os.WriteFile(proceed, []byte("go"), 0o644)
	<-done

	var pid int
	if _, err := fmt.Sscanf(strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)[0], "pid %d", &pid); err != nil || pid <= 0 {
		t.Fatalf("the marker does not name the run that owns it, so a stale one "+
			"cannot be told from a live one:\n%s", b)
	}
}

// --- Marker lifecycle --------------------------------------------------

func TestTheMarkerIsGoneOnEveryOutcome(t *testing.T) {
	bin := binary(t)

	survivor := sabotage{
		ID: "F03", Property: "a property nothing tests",
		File: "guard/guard.go",
		// Changes a comment: compiles, and no test notices.
		Old:      "// Allowed reports whether n is within the limit.",
		New:      "// Allowed does something.",
		Packages: []string{"./guard/"},
	}
	inconclusive := sabotage{
		ID: "F04", Property: "a sabotage that cannot compile",
		File:     "guard/guard.go",
		Old:      "func Allowed(n int) bool {",
		New:      "func Allowed(n int) bool { this is not go",
		Packages: []string{"./guard/"},
	}
	stale := sabotage{
		ID: "F05", Property: "an anchor that is not there",
		File:     "guard/guard.go",
		Old:      "a string that does not appear in the file",
		New:      "x",
		Packages: []string{"./guard/"},
	}

	for _, tc := range []struct {
		name string
		s    sabotage
		want string
	}{
		{"caught", theWorkingSabotage(), "CAUGHT"},
		{"survivor", survivor, "SURVIVED"},
		{"inconclusive", inconclusive, "INCONCLUSIVE"},
		{"stale anchor", stale, "INCONCLUSIVE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, []sabotage{tc.s})
			before, statusBefore := f.snapshot(), f.status()

			out, _ := f.run(t, bin)
			if !strings.Contains(out, tc.want) {
				t.Fatalf("expected %s, got:\n%s", tc.want, out)
			}
			if _, err := os.Stat(filepath.Join(f.dir, markerFile)); err == nil {
				t.Errorf("the marker survived a %s outcome; every later test run in "+
					"this tree would now fail", tc.name)
			}
			assertUnchanged(t, before, f.snapshot(), statusBefore, f.status())
		})
	}
}

func TestAnExistingMarkerStopsASecondRun(t *testing.T) {
	bin := binary(t)
	f := newFixture(t, []sabotage{theWorkingSabotage()})
	f.write(markerFile, "a run is already going\n")
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "marker")

	before, statusBefore := f.snapshot(), f.status()
	out, err := f.run(t, bin)
	if err == nil {
		t.Fatalf("a second run started on top of the first:\n%s", out)
	}
	if !strings.Contains(out, "another sweep") {
		t.Errorf("the refusal does not explain itself:\n%s", out)
	}
	// And it did not delete the other run's marker on the way out.
	if _, err := os.Stat(filepath.Join(f.dir, markerFile)); err != nil {
		t.Error("the refused run removed the marker belonging to the run already going")
	}
	assertUnchanged(t, before, f.snapshot(), statusBefore, f.status())
}

// --- Identity ----------------------------------------------------------

func TestARepositoryThatIsNotThisOneIsRefused(t *testing.T) {
	bin := binary(t)
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"},
		{"config", "user.email", "x@example.test"}, {"config", "user.name", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("not cux\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "x"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@example.test",
			"GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@example.test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	cmd := exec.Command(bin)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the runner accepted an unrelated repository:\n%s", out)
	}
	if !strings.Contains(string(out), "does not look like the cux repository") {
		t.Errorf("the refusal does not say what is wrong:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, markerFile)); err == nil {
		t.Error("it wrote a marker into an unrelated repository")
	}
}

// --- Arithmetic --------------------------------------------------------

func TestTheOutcomesAccountForEverySabotage(t *testing.T) {
	bin := binary(t)
	a, b := theWorkingSabotage(), theWorkingSabotage()
	b.ID = "F06"
	f := newFixture(t, []sabotage{a, b})

	out, err := f.run(t, bin)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := fmt.Sprintf("%d sabotages ran: %d caught + 0 survived + 0 inconclusive", 2, 2)
	if !strings.Contains(out, want) {
		t.Errorf("expected %q in:\n%s", want, out)
	}
	if !strings.Contains(out, "manifest holds 2 sabotages") {
		t.Errorf("the manifest size is not reported:\n%s", out)
	}
}

func TestSelectingASubsetDoesNotClaimTheManifestRan(t *testing.T) {
	bin := binary(t)
	a, b := theWorkingSabotage(), theWorkingSabotage()
	b.ID = "F07"
	f := newFixture(t, []sabotage{a, b})

	out, err := f.run(t, bin, "F01")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "1 sabotages ran") {
		t.Errorf("a subset run did not report one:\n%s", out)
	}
	if strings.Contains(out, "manifest holds") {
		t.Errorf("a subset run claimed manifest completeness:\n%s", out)
	}
}
