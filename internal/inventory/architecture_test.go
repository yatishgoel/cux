package inventory

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Architecture guards.
//
// These live here rather than in the package they describe: they scan
// the whole tree, and a repo-wide test in a leaf package is an accident
// of where its author happened to be working. This package already
// exists to enforce cross-cutting agreements and already has the
// walk-up-to-go.mod helper, so the previous copy of it is gone.

// claudeish reports whether an identifier names Claude.
//
// Identifiers only — never string contents. That distinction is what
// makes the check below a property rather than a list of exemptions:
// returning a value produced by something called claude-anything is a
// dispatch, while mentioning claude inside an error message is prose.
func claudeish(name string) bool {
	return strings.Contains(strings.ToLower(name), "claude")
}

// yieldsClaude reports whether an expression evaluates to something
// Claude-specific.
func yieldsClaude(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident:
		return claudeish(v.Name)
	case *ast.SelectorExpr:
		// provider.Claude, switcher.ClaudeVerifier, x.claudeThing —
		// and claude.NewSessions, where the Claude-ness is in the
		// package qualifier and the selector says nothing. That second
		// shape is the one an adapter dispatch actually produces, and
		// checking only the selector missed it: found by sabotage on
		// #62's sessionsFor, where the default-arm version returned
		// claude.NewSessions() and this guard reported nothing.
		if id, ok := v.X.(*ast.Ident); ok && claudeish(id.Name) {
			return true
		}
		return claudeish(v.Sel.Name)
	case *ast.CallExpr:
		// claudeVerifierFor(), newClaudeRuntime(cfg) — the callee only.
		// Arguments are deliberately NOT inspected: fmt.Errorf with a
		// message mentioning claude is not a dispatch, and the previous
		// version of this guard had to special-case exactly that.
		return yieldsClaude(v.Fun)
	case *ast.BasicLit:
		// A bare string literal returned as a value. `return "claude"`
		// IS a provider fallback — it is the natural way to interpret an
		// empty stored provider — even though the same characters inside
		// fmt.Errorf are not. Only a literal in RESULT position reaches
		// here; one passed to a call is an argument and is skipped above.
		return v.Kind == token.STRING && claudeish(v.Value)
	case *ast.UnaryExpr:
		return yieldsClaude(v.X)
	case *ast.CompositeLit:
		return yieldsClaude(v.Type)
	}
	return false
}

// ARCH-001: no provider dispatch falls back to Claude.
//
// The negative architecture test. Every guard cux has against a future
// provider silently executing Claude behavior is a switch that errors on
// its default arm, and the failure mode is a one-line edit by someone
// who wants the build to work. It is invisible to every other test,
// because Claude is the only provider — the fallback and the correct
// answer are the same value today, and stop agreeing only on the day
// nobody is looking at this code.
//
// # What this does and does not catch
//
// It parses each file and inspects the default clause of every switch,
// so brace nesting, formatting, and comments cannot defeat it, and an
// error message that merely mentions claude is not a false positive.
// Both were real defects in the first version of this guard: it was a
// text scan that matched only capital "Claude" — missing
// claudeVerifierFor, the actual edit it guards against — and once
// broadened it needed three substring exemptions, two of which admitted
// genuine fallbacks (`return "claude"`, and log-an-error-then-fall-back).
//
// A switch with no default has the same fallback in a different place:
// control simply continues past it, and whatever the function returns
// next is the fallback. Both shapes are checked. That gap was found by
// sabotage, not by reading — deleting the error return after
// runtimeFor's switch and constructing Claude instead compiles, is
// caught by the behavioral tests, and the default-arm-only version of
// this guard reported nothing.
//
// It does NOT catch a fallback behind an indirection: `default: return
// defaultVerifier()` where defaultVerifier happens to be Claude's names
// nothing claude-ish. No source-level check can, and pretending
// otherwise is worse than saying so — that shape is a review
// responsibility, and it is why VerifierFor's own doc spends thirty
// lines on why a default is catastrophic rather than relying on a test.
func TestNoProviderDispatchFallsBackToClaude(t *testing.T) {
	var offenders []string

	forEachGoFile(t, func(rel string, file *ast.File, fset *token.FileSet) {
		report := func(where string, stmts []ast.Stmt) {
			for _, stmt := range stmts {
				ret, ok := stmt.(*ast.ReturnStmt)
				if !ok {
					continue
				}
				for _, r := range ret.Results {
					if yieldsClaude(r) {
						offenders = append(offenders, rel+":"+posLine(fset, r)+" "+where)
					}
				}
			}
		}

		ast.Inspect(file, func(n ast.Node) bool {
			switch sw := n.(type) {
			case *ast.SwitchStmt:
				report("default arm yields Claude", defaultClause(sw.Body))
			case *ast.TypeSwitchStmt:
				report("default arm yields Claude", defaultClause(sw.Body))
			case *ast.FuncDecl:
				report("dispatch falls through to Claude", fallthroughAfterProviderSwitch(sw))
			}
			return true
		})
	})

	if len(offenders) > 0 {
		t.Fatalf("a provider dispatch defaults to Claude — an unregistered provider must be an error, never a fallback:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}

// fallthroughAfterProviderSwitch returns the statements a provider
// switch falls through into.
//
// A switch on a provider that has no default arm does not stop dispatch
// happening — it moves it. Whatever the function does after the switch
// is what an unrecognised provider gets, and if that yields Claude then
// the dispatch fails open just as surely as a default arm would.
//
// Only switches with no default are considered: one that has a default
// never falls through, and its arm is already checked.
func fallthroughAfterProviderSwitch(fn *ast.FuncDecl) []ast.Stmt {
	if fn.Body == nil {
		return nil
	}
	for i, stmt := range fn.Body.List {
		sw, ok := stmt.(*ast.SwitchStmt)
		if !ok || !switchesOnProvider(sw) || defaultClause(sw.Body) != nil {
			continue
		}
		return fn.Body.List[i+1:]
	}
	return nil
}

// switchesOnProvider reports whether the switch tag looks like a
// provider being dispatched on — x.Provider, providerID, pctx.Provider.
// Narrow on purpose: this test's whole value is that it does not produce
// false positives, and a switch on something unrelated whose trailing
// return happens to name claude is not a dispatch.
func switchesOnProvider(sw *ast.SwitchStmt) bool {
	name := ""
	switch tag := sw.Tag.(type) {
	case *ast.Ident:
		name = tag.Name
	case *ast.SelectorExpr:
		name = tag.Sel.Name
	default:
		return false
	}
	return strings.Contains(strings.ToLower(name), "provider")
}

// ARCH-002: the neutral vocabulary package imports nothing internal.
//
// provider is a leaf with dependents below the orchestrators, so one
// import out of it is an instant cycle — and several are one line away:
// a runtime seam reaching for the supervisor, a verifier table reaching
// for its adapter, a registry reaching for everything.
//
// go build catches a true cycle. This catches the step before it: an
// import that is legal today and makes the next one fatal. Test files
// are included, because an external test package can import upward
// without the compiler objecting.
func TestProviderPackageImportsNothingInternal(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "internal", "provider")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(path, "yatishgoel/cux/internal/") {
				t.Errorf("%s imports %s; provider must stay a leaf", e.Name(), path)
			}
		}
	}
}

// ARCH-004: the launch primitives stay below the supervisor.
//
// proc holds the only code that starts an agent process and reaps what
// it leaves behind, so the adapter that owns the launch semantics has to
// import it. wrapper imports proc. So the day proc imports wrapper —
// most plausibly for a constant or a helper that "obviously belongs
// together" — that is a compile error, and the fix under pressure is
// either duplicating the reaping logic or hoisting the supervisor.
//
// The rule is deliberately stricter than "no cycle". An import of, say,
// config would compile today and cycle only once config grows a
// dependency nobody was thinking about proc when they added. Keeping the
// permitted set to exactly ptyhost — Start needs a slave to hand the
// child — means proc's position cannot drift by accident.
//
// Checked transitively, because a direct-imports-only test would stay
// green if ptyhost picked up the upward import instead, and the cycle
// through proc would be identical. Checked as an import property rather
// than by the functional tests in proc, which keep passing either way.
func TestProcPackageImportsOnlyPTYHost(t *testing.T) {
	root := repoRoot(t)
	allowed := "internal/ptyhost"

	// Walk the transitive internal closure of proc, breadth-first.
	closure := map[string]bool{"internal/proc": true}
	queue := []string{"internal/proc"}
	files := 0
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]

		found := 0
		fset := token.NewFileSet()
		// filepath.Walk, not os.ReadDir: a subpackage under proc is part
		// of proc's layer, and a version of this test that skipped
		// directories would pass vacuously the day the code moved into
		// one.
		err := filepath.Walk(filepath.Join(root, filepath.FromSlash(pkg)),
			func(path string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") {
					return err
				}
				found++
				f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
				if perr != nil {
					return perr
				}
				rel, _ := filepath.Rel(root, path)
				for _, imp := range f.Imports {
					p := strings.Trim(imp.Path.Value, `"`)
					short := strings.TrimPrefix(p, "github.com/yatishgoel/cux/")
					if short == p { // stdlib or third party
						continue
					}
					if short != allowed && !strings.HasPrefix(short, "internal/proc") {
						t.Errorf("%s imports %s; proc's layer may reach only %s", rel, short, allowed)
						continue
					}
					if !closure[short] {
						closure[short] = true
						queue = append(queue, short)
					}
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
		files += found
	}

	// Without this the whole test passes on an empty or renamed
	// directory, which is the failure mode it exists to prevent.
	if files < 5 {
		t.Fatalf("walked only %d .go files across %v; the guard has lost its subject", files, closure)
	}
	if !closure[allowed] {
		t.Errorf("proc no longer reaches %s; if Start stopped needing a PTY slave this test needs rewriting, not deleting", allowed)
	}
}

// ARCH-003: the layering rule holds.
//
//	provider          imports nothing internal
//	providers/<id>    may import anything below the orchestrators,
//	                  but never an orchestrator
//	cmd/cux           the only package that may import both an adapter
//	                  and an orchestrator
//
// Written now, while the adapter directory does not exist and the test
// is vacuously true, because the three cycles it guards are each one
// line away and every one of them looks reasonable at the moment
// somebody writes it: a supervisor constructing its own runtime, a
// verifier table returning its adapter's verifier, a store resolving a
// provider by asking one.
func TestAdapterPackagesNeverImportOrchestrators(t *testing.T) {
	root := repoRoot(t)
	orchestrators := map[string]bool{
		"internal/wrapper":  true,
		"internal/hooks":    true,
		"internal/monitor":  true,
		"internal/switcher": true,
	}

	adaptersDir := filepath.Join(root, "internal", "providers")
	if _, err := os.Stat(adaptersDir); os.IsNotExist(err) {
		t.Log("no internal/providers yet; the rule is vacuously true and this test is here to stay that way")
		return
	}

	fset := token.NewFileSet()
	err := filepath.Walk(adaptersDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return perr
		}
		rel, _ := filepath.Rel(root, path)
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			short := strings.TrimPrefix(p, "github.com/yatishgoel/cux/")
			if orchestrators[short] {
				t.Errorf("%s imports the orchestrator %s; an adapter may not depend on its consumer", rel, short)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func defaultClause(body *ast.BlockStmt) []ast.Stmt {
	if body == nil {
		return nil
	}
	for _, s := range body.List {
		if cc, ok := s.(*ast.CaseClause); ok && cc.List == nil {
			return cc.Body
		}
	}
	return nil
}

func posLine(fset *token.FileSet, n ast.Node) string {
	p := fset.Position(n.Pos())
	return itoa(p.Line)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func forEachGoFile(t *testing.T, fn func(rel string, f *ast.File, fset *token.FileSet)) {
	t.Helper()
	root := repoRoot(t)
	fset := token.NewFileSet()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case ".git", "node_modules", "testdata", "docs", "dist", "assets":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		rel, _ := filepath.Rel(root, path)
		fn(rel, f, fset)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ARCH-005: assembling a status snapshot cannot reach Claude.
//
//	internal/status    may reach provider and the adapters, transitively
//	                   may reach nothing else internal
//
// A provider-neutral status report is exactly the kind of thing that
// acquires a Claude assumption one convenient import at a time — the PID
// file to see whether a session is live, the transcript layout to count
// turns, the swapper to say whether a swap is possible. Each is
// reasonable in isolation and each makes the report Claude-shaped.
//
// # An allowlist, and transitive
//
// The first version was neither, and review demonstrated both holes.
//
// A denylist over a growing package set names what somebody thought of.
// It listed paths, store, creds and the orchestrators — and not
// transcripts, which is literally "the Claude transcript layout" the
// issue names in its must-not-reach list, nor claudecfg, nor usage,
// registry, strategy or history. Importing all six passed.
//
// And a direct-imports check is defeated one hop away: adding an import
// of store to internal/providers/codex — which ARCH-003 permits, since
// store is not an orchestrator — puts store in status's closure with
// every architecture test still green. ARCH-004 makes exactly this
// argument two hundred lines above and this rule did not follow it.
//
// So: an allowlist, walked transitively. What Claude contributes reaches
// the snapshot as DATA, assembled by cmd/cux, which is the one package
// allowed to know both.
func TestStatusNeverReachesClaudeSpecificPackages(t *testing.T) {
	root := repoRoot(t)
	statusDir := filepath.Join(root, "internal", "status")
	if _, err := os.Stat(statusDir); os.IsNotExist(err) {
		t.Log("no internal/status yet; the rule is vacuously true and this test is here to stay that way")
		return
	}

	// Everything status's closure may contain. Adding an entry is a
	// deliberate act and this is where it is noticed.
	allowed := func(pkg string) bool {
		switch {
		case pkg == "internal/provider":
			return true // the neutral vocabulary, which is a leaf
		case pkg == "internal/status" || strings.HasPrefix(pkg, "internal/status/"):
			return true
		case strings.HasPrefix(pkg, "internal/providers/"):
			return true // adapters describe themselves
		default:
			return false
		}
	}

	closure := map[string]bool{"internal/status": true}
	queue := []string{"internal/status"}
	files := 0
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]

		err := filepath.Walk(filepath.Join(root, filepath.FromSlash(pkg)),
			func(path string, info os.FileInfo, err error) error {
				if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") {
					return err
				}
				files++
				f, perr := parser.ParseFile(fset(), path, nil, parser.ImportsOnly)
				if perr != nil {
					return perr
				}
				rel, _ := filepath.Rel(root, path)
				for _, imp := range f.Imports {
					p := strings.Trim(imp.Path.Value, `"`)
					short := strings.TrimPrefix(p, "github.com/yatishgoel/cux/")
					if short == p { // stdlib or third party
						continue
					}
					if !allowed(short) {
						t.Errorf("%s reaches %s; a status snapshot that can reach Claude will end up shaped like Claude"+
							" (reached from %s)", rel, short, pkg)
						continue
					}
					if !closure[short] {
						closure[short] = true
						queue = append(queue, short)
					}
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Without this the whole rule passes on an empty or renamed
	// directory, which is the failure mode it exists to prevent.
	if files < 4 {
		t.Fatalf("walked only %d .go files across %v; the guard has lost its subject", files, closure)
	}
	if !closure["internal/provider"] {
		t.Error("status no longer reaches internal/provider; a status package that speaks no neutral vocabulary needs rewriting, not a green test")
	}
}

// fset returns a fresh file set. Parsing is per-file here and nothing
// resolves positions across files.
func fset() *token.FileSet { return token.NewFileSet() }
