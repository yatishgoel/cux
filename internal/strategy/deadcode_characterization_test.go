package strategy

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// REBAL-001: ShouldRebalance has NO runtime caller.
//
// strategy_test.go and modelwindows_test.go already characterize
// ShouldRebalance as a pure function, and those tests remain valid. What
// they cannot show — and what a reader of the package doc, the README, or
// docs/architecture.md would get wrong — is that nothing in production
// ever calls it. "Drain mode 5-hour recovery" is documented behavior that
// does not run.
//
// This test mechanically re-checks that claim by parsing every
// non-test .go file in the module. It exists so Phase 2 is told the
// moment the claim stops being true, whether because the feature was
// wired up or because the dead code was deleted.
//
// It deliberately asserts a fact about the CODEBASE, not about the
// function's behavior, so it cannot be mistaken for a test implying
// production invokes it.
func TestShouldRebalanceHasNoRuntimeCaller_DEADCODE(t *testing.T) {
	root := moduleRoot(t)

	callers := findCallers(t, root, "ShouldRebalance")

	if len(callers) != 0 {
		t.Fatalf("ShouldRebalance now has runtime caller(s): %v\n"+
			"If this was intentional (Phase 2 wired up 5-hour recovery), update "+
			"docs/behavior-inventory.md (REBAL-001) and delete this test. "+
			"If it was accidental, that is a behavior change Phase 1 forbids.",
			callers)
	}
}

// REBAL-002: history.TriggerRebalance is likewise never emitted. The
// trigger value is defined and appears in no Append call, so no swap in
// any user's history file can ever carry it.
func TestTriggerRebalanceIsNeverEmitted_DEADCODE(t *testing.T) {
	root := moduleRoot(t)

	var emitters []string
	walkGoFiles(t, root, func(path string, src string) {
		// The declaration itself lives in internal/history; skip it.
		if strings.HasSuffix(path, filepath.Join("internal", "history", "history.go")) {
			return
		}
		if strings.Contains(src, "TriggerRebalance") {
			emitters = append(emitters, rel(root, path))
		}
	})

	if len(emitters) != 0 {
		t.Fatalf("TriggerRebalance is now referenced outside its declaration: %v\n"+
			"Update docs/behavior-inventory.md (REBAL-002) if this was intentional.",
			emitters)
	}
}

// moduleRoot walks up from the test's working directory to the directory
// holding go.mod.
func moduleRoot(t *testing.T) string {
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
	t.Fatal("could not locate go.mod above the test working directory")
	return ""
}

// walkGoFiles visits every non-test .go file under root.
func walkGoFiles(t *testing.T, root string, fn func(path, src string)) {
	t.Helper()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if name := info.Name(); name == ".git" || name == "testdata" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		fn(path, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// findCallers returns the non-test files containing a call to name,
// parsed as Go rather than grepped, so a mention in a comment or string
// does not count.
func findCallers(t *testing.T, root, name string) []string {
	t.Helper()
	var out []string

	walkGoFiles(t, root, func(path, src string) {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0) // 0 = drop comments
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}

		// The declaration itself is not a call.
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident: // same-package call
				if fn.Name == name {
					out = append(out, rel(root, path))
				}
			case *ast.SelectorExpr: // pkg.Name(...)
				if fn.Sel != nil && fn.Sel.Name == name {
					out = append(out, rel(root, path))
				}
			}
			return true
		})
	})

	return out
}

func rel(root, path string) string {
	r, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return r
}
