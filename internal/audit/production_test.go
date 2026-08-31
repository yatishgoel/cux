package audit_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Packages that exist for production, not only for their own tests.
//
// # Why this is an audit and not a style rule
//
// Phase 10 ended NOT READY for exactly this: codexlive and codexevents
// were complete, tested and consumed by nothing. A library whose only
// callers are its own tests is a library that has never been wrong in
// the way that matters, because nothing depends on it being right.
//
// The check is deliberately crude -- it asks whether any NON-test file
// outside the package imports it -- because the sophisticated version
// would be a dependency graph nobody maintains.
func TestTheCodexRuntimeStackHasProductionCallers(t *testing.T) {
	root := repoRootFor(t)
	for _, pkg := range []string{
		"internal/codexevents",
		"internal/codexlive",
		"internal/codexsupervisor",
		"internal/codexruntime",
		"internal/codexthreads",
		"internal/codexactivate",
	} {
		importPath := "github.com/yatishgoel/cux/" + pkg
		importers := productionImporters(t, root, importPath, pkg)
		if len(importers) == 0 {
			t.Errorf("%s has no production importer: its only callers are tests, so nothing depends on it being right", pkg)
			continue
		}
		t.Logf("%s ← %s", pkg, strings.Join(importers, ", "))
	}
}

// And the chain reaches a user-visible command.
//
// A supervisor imported only by another library is the same problem one
// layer down.
func TestTheSupervisorIsReachableFromACommand(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/codexsupervisor", "internal/codexsupervisor")
	var fromCmd bool
	for _, p := range importers {
		if strings.HasPrefix(p, "cmd/") {
			fromCmd = true
		}
	}
	if !fromCmd {
		t.Errorf("no command imports codexsupervisor; it is reachable from %v and from no user operation", importers)
	}
}

// productionImporters lists non-test files outside pkg that import it.
func productionImporters(t *testing.T, root, importPath, pkg string) []string {
	t.Helper()
	out, err := exec.Command("grep", "-rl", "--include=*.go", importPath, root).Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		rel, err := filepath.Rel(root, line)
		if err != nil {
			continue
		}
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		dir := filepath.Dir(rel)
		if dir == pkg || seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}

func repoRootFor(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("no repo root")
	return ""
}

// Reading status never starts a runtime, authenticates, or spends
// quota.
//
// Asserted by SOURCE INSPECTION of the read paths, because the
// behavioural version -- run status and see whether a process appeared
// -- passes on a machine where the thing it would start is missing.
// The point is that the code has no route to it at all.
func TestStatusStartsNothing(t *testing.T) {
	root := repoRootFor(t)
	// The read-only surfaces: the status reporter, the session list and
	// the slot list.
	for _, file := range []string{
		"internal/status/codex.go",
		"internal/status/status.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, forbidden := range []string{
			"codexruntime.Start",
			"codexsupervisor.Start",
			"CallRuntime",
			"OpTurnStart",
			"turn/start",
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s references %s; reading status must not start a runtime, authenticate or spend quota",
					file, forbidden)
			}
		}
	}
}
