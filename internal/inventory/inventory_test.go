// Package inventory has no production code. It exists only to enforce
// that docs/behavior-inventory.md and testdata/behavior-inventory.json
// stay consistent with each other and with the test suite.
//
// The markdown table is the source of truth; the JSON is its
// machine-readable mirror. Before this test existed, "so the two cannot
// drift" was an aspiration in a doc rather than something anything
// checked.
package inventory

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unicode"
	"unicode/utf8"
)

type row struct {
	ID             string `json:"id"`
	Area           string `json:"area"`
	Classification string `json:"classification"`
	Test           string `json:"test"`
	Source         string `json:"source"`
	FuturePhase    *int   `json:"future_phase"`
	ResolvedIn     *int   `json:"resolved_in,omitempty"`
}

type inventoryFile struct {
	Comment   string         `json:"_comment"`
	Baseline  string         `json:"baseline_commit"`
	Phase     int            `json:"phase"`
	Counts    map[string]int `json:"counts"`
	Behaviors []row          `json:"behaviors"`
}

var (
	idRE    = regexp.MustCompile(`^[A-Z]+-\d+$`)
	allowed = map[string]bool{"INTENDED": true, "LEGACY-CONTRACT": true, "BUG": true, "DEAD-CODE": true, "UNRESOLVED": true}
	// Deliberately wider than idRE, so a row that LOOKS like a behavior
	// row fails loudly instead of vanishing.
	//
	// It was not wide enough. idRE requires an all-letter prefix, and
	// this required one too — so "P7AUDIT-001", with a digit in the
	// prefix, matched neither: fourteen rows were dropped in silence
	// during #117 and the only symptom was a count mismatch elsewhere,
	// which names no row. A digit in the prefix is now a near miss.
	nearMissRE = regexp.MustCompile(`^[A-Z][0-9A-Z]+-[0-9A-Za-z]+$`)
)

// looksLikeBehaviorID spots a near-miss ID: uppercase letters, a hyphen,
// then something that is not purely digits.
func looksLikeBehaviorID(s string) bool {
	return nearMissRE.MatchString(s)
}

func repoRoot(t *testing.T) string {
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

// clean strips markdown emphasis from a cell so it can be compared to the
// JSON mirror. It removes bold markers and code fences only — a lone "*"
// is content (e.g. "signals.Decode*") and must survive.
func clean(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

// parseMarkdown extracts every behavior row from the inventory table.
func parseMarkdown(t *testing.T, root string) []row {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "docs", "behavior-inventory.md"))
	if err != nil {
		t.Fatal(err)
	}

	var out []row
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 8 {
			continue
		}
		id := strings.TrimSpace(cells[0])
		if !idRE.MatchString(id) {
			// A row shaped like a behavior row but with an unparseable ID
			// is almost certainly a typo (e.g. "HOOK-006b"), and would be
			// silently dropped by every consumer. Fail loudly instead.
			if looksLikeBehaviorID(id) {
				t.Errorf("row ID %q does not match the required PREFIX-NNN form; it would be silently ignored", id)
			}
			continue
		}
		phase, err := strconv.Atoi(clean(cells[6]))
		if err != nil {
			t.Fatalf("row %s: unparseable phase %q", id, cells[6])
		}
		p := phase
		out = append(out, row{
			ID:             id,
			Area:           strings.TrimSpace(cells[1]),
			Classification: clean(cells[3]),
			Source:         clean(cells[4]),
			Test:           clean(cells[5]),
			FuturePhase:    &p,
		})
	}
	if len(out) == 0 {
		t.Fatal("parsed zero behavior rows from the markdown table")
	}
	return out
}

func loadJSON(t *testing.T, root string) inventoryFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "testdata", "behavior-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f inventoryFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// INV-001: every row has a well-formed, unique ID and an allowed
// classification.
func TestMarkdownRowsAreWellFormed(t *testing.T) {
	rows := parseMarkdown(t, repoRoot(t))

	seen := map[string]bool{}
	for _, r := range rows {
		if seen[r.ID] {
			t.Errorf("duplicate behavior ID %s", r.ID)
		}
		seen[r.ID] = true
		if !allowed[r.Classification] {
			t.Errorf("%s has classification %q, which is not one of INTENDED/LEGACY-CONTRACT/BUG/DEAD-CODE/UNRESOLVED",
				r.ID, r.Classification)
		}
		if r.Test == "" {
			t.Errorf("%s names no test", r.ID)
		}
		if r.Source == "" {
			t.Errorf("%s names no source symbol", r.ID)
		}
	}
}

// INV-002: the counts table in the markdown matches the rows above it.
func TestMarkdownCountsMatchRows(t *testing.T) {
	root := repoRoot(t)
	rows := parseMarkdown(t, root)

	actual := map[string]int{}
	for _, r := range rows {
		actual[r.Classification]++
	}

	b, err := os.ReadFile(filepath.Join(root, "docs", "behavior-inventory.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)

	for cls, n := range actual {
		want := "| " + cls + " | " + strconv.Itoa(n) + " |"
		if !strings.Contains(text, want) {
			t.Errorf("counts table is missing or wrong for %s: expected a row %q (actual count %d)", cls, want, n)
		}
	}
	total := "| **Total** | **" + strconv.Itoa(len(rows)) + "** |"
	if !strings.Contains(text, total) {
		t.Errorf("counts table total does not match the %d rows present (expected %q)", len(rows), total)
	}
}

// INV-003: the JSON mirror agrees with the markdown, row for row and
// field for field. This is what makes "the two cannot drift" true.
func TestJSONMirrorsMarkdown(t *testing.T) {
	root := repoRoot(t)
	md := parseMarkdown(t, root)
	js := loadJSON(t, root)

	if len(js.Behaviors) != len(md) {
		t.Fatalf("JSON has %d behaviors, markdown has %d", len(js.Behaviors), len(md))
	}

	byID := map[string]row{}
	for _, r := range js.Behaviors {
		byID[r.ID] = r
	}

	for _, want := range md {
		got, ok := byID[want.ID]
		if !ok {
			t.Errorf("%s is in the markdown but missing from the JSON", want.ID)
			continue
		}
		if got.Area != want.Area {
			t.Errorf("%s area: JSON %q, markdown %q", want.ID, got.Area, want.Area)
		}
		if got.Classification != want.Classification {
			t.Errorf("%s classification: JSON %q, markdown %q", want.ID, got.Classification, want.Classification)
		}
		if got.Source != want.Source {
			t.Errorf("%s source: JSON %q, markdown %q", want.ID, got.Source, want.Source)
		}
		if got.Test != want.Test {
			t.Errorf("%s test: JSON %q, markdown %q", want.ID, got.Test, want.Test)
		}
		delete(byID, want.ID)
	}
	for id := range byID {
		t.Errorf("%s is in the JSON but missing from the markdown", id)
	}

	// The JSON's own counts block must agree with its behaviors.
	actual := map[string]int{}
	for _, r := range js.Behaviors {
		actual[r.Classification]++
	}
	if len(actual) != len(js.Counts) {
		t.Errorf("JSON counts has %d classifications, behaviors have %d", len(js.Counts), len(actual))
	}
	for cls, n := range actual {
		if js.Counts[cls] != n {
			t.Errorf("JSON counts[%s] = %d, behaviors contain %d", cls, js.Counts[cls], n)
		}
	}
}

// INV-004: every test named by a behavior row actually exists, in the
// package the row names.
//
// This is the check that catches a fix which quietly deletes the
// characterization coverage instead of evolving it.
//
// Citations are package-qualified — `internal/proc.TestFoo`, not
// `TestFoo`. Before #69 this collected test names into one flat set with
// no package identity, so a row could cite any test anywhere in the tree
// and be considered satisfied. That is not hypothetical: #60 shipped a
// row whose source was `proc.Start` and whose test was a `registry` test
// of an unrelated unexported helper. Nothing objected, and reverting the
// behavior the row described would have left the suite green.
//
// The qualifier is the directory, not the Go package name, because a
// file in `internal/foo` declaring `package foo_test` is still testing
// `foo` and must be able to satisfy `foo`'s rows.
//
// There is deliberately no fallback to bare-name lookup: an unqualified
// citation is an error, not a slower path. A fallback would let the
// defect back in one row at a time.
func TestEveryNamedTestExists(t *testing.T) {
	root := repoRoot(t)
	rows := parseMarkdown(t, root)

	index, err := indexTestFuncs(root)
	if err != nil {
		t.Fatal(err)
	}
	// Guard the guard: if the walk ever finds nothing, every citation
	// below would fail rather than pass, but a future refactor that
	// narrows the walk should say so here first.
	if len(index) < 10 {
		t.Fatalf("indexed test functions in only %d packages; the walk has lost its subject", len(index))
	}
	// A test in the repo root indexes under "." and no citation can
	// name it — splitCitation needs a non-empty directory. Nothing sits
	// there today; if something ever does, this says so rather than
	// leaving a package quietly uncitable.
	if names, ok := index["."]; ok {
		t.Errorf("the repo root declares %d test(s) (%v); no citation can name them — "+
			"move them into a package, or teach splitCitation a root form", len(names), sortedNames(names))
	}

	var problems []string
	for _, r := range rows {
		problems = append(problems, resolveCitations(index, r.ID, r.Test)...)
	}
	sort.Strings(problems)
	if len(problems) != 0 {
		t.Fatalf("%d unresolvable behavior-row citation(s):\n  %s",
			len(problems), strings.Join(problems, "\n  "))
	}
}

// testIndex maps a package directory (slash-separated, relative to the
// repo root) to the set of test and fuzz functions declared in it.
//
// Only Test and Fuzz. An Example or a Benchmark cannot fail when a
// behavior changes, so it cannot pin one, so it is neither indexed nor
// citable.
//
// Files excluded on this platform by a build constraint ARE indexed,
// deliberately: the inventory describes cux on every platform it ships
// to, and a row about ConPTY behavior has to be citable from a Mac. The
// cost is that this check cannot tell "runs elsewhere" from "runs
// nowhere"; `go test ./...` in CI on each platform is what covers that,
// and this check is not a substitute for compiling the tree.
type testIndex map[string]map[string]bool

// indexTestFuncs walks the tree once and records where every test
// function is declared.
//
// Parsed, not grepped. A regex over the file text matches `^func TestX`
// inside a raw string literal or a block comment — gofmt puts embedded
// Go at column zero — and would mint an index entry for a test that does
// not exist, which is a way to satisfy a row with nothing. Parsing also
// makes the signature checkable, so a function that `go test` would
// silently never run cannot back a row.
func indexTestFuncs(root string) (testIndex, error) {
	index := testIndex{}
	fset := token.NewFileSet()
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			// testdata is invisible to the go tool, so a _test.go under
			// one is never compiled and never run — indexing it would
			// let a row be satisfied by a test that cannot exist.
			// vendor likewise, and it is not ours to describe.
			case ".git", "node_modules", "testdata", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return fmt.Errorf("%s: %w", path, perr)
		}
		dir, derr := filepath.Rel(root, filepath.Dir(path))
		if derr != nil {
			return derr
		}
		dir = filepath.ToSlash(dir)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			if !runnableTestFunc(fn) {
				continue
			}
			if index[dir] == nil {
				index[dir] = map[string]bool{}
			}
			index[dir][fn.Name.Name] = true
		}
		return nil
	})
	return index, err
}

// runnableTestFunc reports whether the go tool would actually run fn.
//
// Both halves matter. `func Testfoo(t *testing.T)` compiles, looks like
// a test, and is never run — a row citing it would be permanently and
// invisibly unbacked. `func TestFoo(x int)` does not even have the
// shape.
func runnableTestFunc(fn *ast.FuncDecl) bool {
	var param string
	switch {
	case isTestName(fn.Name.Name, "Test"):
		param = "T"
	case isTestName(fn.Name.Name, "Fuzz"):
		param = "F"
	default:
		return false
	}
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "testing" && sel.Sel.Name == param
}

// isTestName applies the go tool's own rule: the name starts with the
// prefix, and what follows is not a lowercase letter. Used for both
// indexing and citation parsing, so the two cannot drift apart — a name
// the index would accept but a citation could not write (or the
// reverse) is not expressible.
func isTestName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	rest := name[len(prefix):]
	if rest == "" {
		return true // `func Test(t *testing.T)` is a test
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(r)
}

// citableName reports whether a citation may name this function.
func citableName(name string) bool {
	return isTestName(name, "Test") || isTestName(name, "Fuzz")
}

// resolveCitations checks one row's Test cell against the index and
// returns a human-readable problem per citation that does not resolve.
// Pure, so the resolver itself can be tested against synthetic indexes
// rather than only against whatever the repo happens to contain.
func resolveCitations(index testIndex, id, cell string) []string {
	var problems []string
	for _, raw := range strings.Split(cell, ",") {
		c := strings.TrimSpace(raw)
		if c == "" || c == "—" {
			continue
		}
		dir, name, ok := splitCitation(c)
		switch {
		case !ok:
			problems = append(problems, id+" → "+c+
				": not package-qualified; write it as <package dir>.<TestName>, e.g. internal/proc.TestFoo")
			continue
		// Separated from the unqualified case on purpose: telling an
		// author to add a qualifier they already wrote sends them
		// looking in the wrong place.
		case !citableName(name):
			problems = append(problems, id+" → "+c+
				": "+name+" is not a name the go tool would run as a test; a row must cite a Test or Fuzz function")
			continue
		}
		pkg, known := index[dir]
		if !known {
			problems = append(problems, id+" → "+c+
				": no package directory "+dir+" declares any test"+elsewhere(index, dir, name))
			continue
		}
		if !pkg[name] {
			problems = append(problems, id+" → "+c+
				": "+dir+" declares no "+name+elsewhere(index, dir, name))
		}
	}
	return problems
}

// elsewhere makes the failure legible in the case the qualification
// exists to catch: the name is real, but it lives somewhere else.
//
// Consulted on both failing branches. The likelier typo is a wrong
// directory — a package renamed or moved — and that lands on the
// unknown-directory branch, where the hint is most useful.
func elsewhere(index testIndex, dir, name string) string {
	var found []string
	for d, names := range index {
		if d != dir && names[name] {
			found = append(found, d)
		}
	}
	if len(found) == 0 {
		return ""
	}
	sort.Strings(found)
	return " (it is declared in " + strings.Join(found, ", ") + "; a row is not satisfied by a same-named test in another package)"
}

// splitCitation splits `internal/proc.TestFoo` into its directory and
// its function name. The separator is the last dot, which is
// unambiguous however the directory is named: a Go function name
// contains no dot, so everything after the final one is the name and
// everything before it is the path — `internal/v1.2/pkg.TestFoo`
// included.
//
// It does not judge whether the name is a test; that is a separate
// failure with a separate message.
func splitCitation(c string) (dir, name string, ok bool) {
	i := strings.LastIndex(c, ".")
	if i <= 0 || i == len(c)-1 {
		return "", "", false
	}
	return c[:i], c[i+1:], true
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// No sabotage run is mutating the tree right now.
//
// scripts/sabotage deliberately edits source between its apply and its
// restore, and anything reading the tree in that window sees a sabotage
// as though it were the code. A commit made while a run was going in
// the background swept `_ = sess.Reserve` into the repository --
// disabling the ownership reservation that stops two cux roots
// capturing one rotating credential, which is the exact catastrophe
// Phase 7.5 exists to prevent. It was caught by CI, one commit late.
//
// This is in the inventory package because the inventory is what every
// suite run touches: while the marker exists, any test run fails, so a
// commit made in that window cannot pass.
func TestNoSabotageIsInTheTreeRightNow(t *testing.T) {
	marker := filepath.Join(repoRoot(t), "SABOTAGE-IN-PROGRESS")
	b, err := os.ReadFile(marker)
	if err != nil {
		return // no marker: nothing to say
	}

	// A LIVE run is not a problem any more, and saying it is would be
	// the wolf-crying this suite is careful about elsewhere.
	//
	// This check was written when the runner mutated the working tree,
	// where the marker meant "the tree is not the code" and failing was
	// exactly right -- it caught a commit that swept a sabotage into
	// the repository. Sabotage now runs in a disposable worktree, so a
	// live run leaves this tree untouched and failing the whole suite
	// for it would train people to skip the check.
	//
	// What still needs a person is a STALE marker: the run died, the
	// file remains, and the next sweep will refuse to start because it
	// cannot tell that from a concurrent run. So the check narrowed
	// rather than being deleted.
	if pid, ok := markerPID(b); ok && processAlive(pid) {
		t.Logf("a sabotage sweep is running (pid %d) in a temporary worktree; "+
			"this tree is not being modified", pid)
		return
	}
	t.Fatalf("%s is stale: no sabotage run owns it.\n"+
		"A sweep died and left it behind, and the next one will refuse to start.\n"+
		"Delete it if nothing is running.\n%s", marker, b)
}

// markerPID reads the pid the marker's first line records.
//
// Returns false for a marker with no pid, which is how one written by
// an older cux reads -- and an unreadable marker is treated as stale,
// because the alternative is staying quiet about a file that will block
// the next sweep.
func markerPID(b []byte) (int, bool) {
	line := strings.SplitN(strings.TrimSpace(string(b)), "\n", 2)[0]
	var pid int
	if _, err := fmt.Sscanf(line, "pid %d", &pid); err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// processAlive reports whether a pid is a live process.
//
// Signal 0 performs the permission and existence checks without
// delivering anything, which is the portable POSIX way to ask.
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// The narrowed marker check, exercised directly.
//
// TestNoSabotageIsInTheTreeRightNow can only ever observe whatever
// marker happens to exist while the suite runs, which is usually none.
// These cover the three cases it has to get right.
func TestAMarkerIsJudgedStaleOnlyWhenNothingOwnsIt(t *testing.T) {
	t.Run("a live run is not a problem", func(t *testing.T) {
		pid, ok := markerPID([]byte(fmt.Sprintf("pid %d\nsome explanation\n", os.Getpid())))
		if !ok {
			t.Fatal("the pid line was not read")
		}
		if pid != os.Getpid() {
			t.Errorf("pid = %d, want %d", pid, os.Getpid())
		}
		if !processAlive(pid) {
			t.Error("this process reports itself dead")
		}
	})

	t.Run("a dead owner is stale", func(t *testing.T) {
		// A pid that cannot be running: reap a real child so the number
		// is one the OS has genuinely finished with, rather than a
		// guess like 999999 that might belong to somebody.
		cmd := exec.Command("true")
		if err := cmd.Run(); err != nil {
			t.Skipf("cannot spawn a throwaway process: %v", err)
		}
		dead := cmd.Process.Pid
		if processAlive(dead) {
			t.Skip("the pid was reused between exit and check; not a failure of the guard")
		}
		pid, ok := markerPID([]byte(fmt.Sprintf("pid %d\n", dead)))
		if !ok || pid != dead {
			t.Fatalf("markerPID = %d, %v", pid, ok)
		}
	})

	t.Run("a marker with no pid is stale", func(t *testing.T) {
		// What an older cux wrote. Indistinguishable from a corpse, and
		// treated as one: staying quiet about a file that will block
		// the next sweep is the worse error.
		for _, b := range []string{
			"A sabotage run is in progress.\n",
			"",
			"pid nonsense\n",
			"pid 0\n",
			"pid -1\n",
		} {
			if _, ok := markerPID([]byte(b)); ok {
				t.Errorf("markerPID accepted %q", b)
			}
		}
	})
}

// The sabotage manifest is well-formed, and its size is a fact rather
// than a number somebody remembered.
//
// Added after a Phase 10 report said "130 total, 127 caught, 2
// survived, 0 inconclusive" -- figures that do not sum, from a
// manifest of 129. The runner's own numbers were right; the total was
// written from memory. An audit whose headline is hand-arithmetic can
// be wrong about the only thing it reports.
func TestTheSabotageManifestIsWellFormed(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "scripts", "sabotage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Sabotages []struct {
			ID       string   `json:"id"`
			Property string   `json:"property"`
			File     string   `json:"file"`
			Old      string   `json:"old"`
			New      string   `json:"new"`
			Packages []string `json:"packages"`
		} `json:"sabotages"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Sabotages) == 0 {
		t.Fatal("the manifest is empty")
	}

	seen := map[string]bool{}
	for i, s := range m.Sabotages {
		switch {
		case s.ID == "":
			t.Errorf("sabotage %d has no id", i)
		case seen[s.ID]:
			t.Errorf("%s appears twice; a duplicate id means one of them is never reported under its own name", s.ID)
		}
		seen[s.ID] = true

		if s.Property == "" {
			t.Errorf("%s states no property; a sabotage nobody can name is a sabotage nobody can judge", s.ID)
		}
		if s.File == "" || s.Old == "" || len(s.Packages) == 0 {
			t.Errorf("%s is incomplete: file=%q old=%d bytes packages=%d", s.ID, s.File, len(s.Old), len(s.Packages))
		}
		if s.Old == s.New {
			t.Errorf("%s changes nothing; a sabotage that edits no behaviour is decoration", s.ID)
		}
		// The file it edits must exist, or the sabotage is inconclusive
		// before it starts and proves nothing.
		if s.File != "" {
			if _, err := os.Stat(filepath.Join(root, s.File)); err != nil {
				t.Errorf("%s edits %s, which is not there: %v", s.ID, s.File, err)
			}
		}
	}
	t.Logf("manifest holds %d sabotages", len(m.Sabotages))
}
