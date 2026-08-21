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
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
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
	// Fuzz targets count: a fuzz target is a named guarantee like any
	// other, and ACCOUNTREF-023 is one. Without this the row would be
	// reported as naming a test that does not exist.
	testFnRE   = regexp.MustCompile(`(?m)^func ((?:Test|Fuzz)[A-Za-z0-9_]+)`)
	nearMissRE = regexp.MustCompile(`^[A-Z]{2,}-[0-9A-Za-z]+$`)
	// The function-name half of a package-qualified citation.
	testNameRE = regexp.MustCompile(`^(?:Test|Fuzz)[A-Za-z0-9_]+$`)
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
// repo root) to the set of test, fuzz, example and benchmark functions
// declared in it.
type testIndex map[string]map[string]bool

// indexTestFuncs walks the tree once and records where every test
// function is declared.
func indexTestFuncs(root string) (testIndex, error) {
	index := testIndex{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if n := info.Name(); n == ".git" || n == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		dir, derr := filepath.Rel(root, filepath.Dir(path))
		if derr != nil {
			return derr
		}
		dir = filepath.ToSlash(dir)
		for _, m := range testFnRE.FindAllStringSubmatch(string(b), -1) {
			if index[dir] == nil {
				index[dir] = map[string]bool{}
			}
			index[dir][m[1]] = true
		}
		return nil
	})
	return index, err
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
		if !ok {
			problems = append(problems, id+" → "+c+
				": not package-qualified; write it as <package dir>.<TestName>, e.g. internal/proc.TestFoo")
			continue
		}
		pkg, known := index[dir]
		if !known {
			problems = append(problems, id+" → "+c+
				": no package directory "+dir+" declares any test")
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
func splitCitation(c string) (dir, name string, ok bool) {
	i := strings.LastIndex(c, ".")
	if i <= 0 || i == len(c)-1 {
		return "", "", false
	}
	dir, name = c[:i], c[i+1:]
	if !testNameRE.MatchString(name) {
		return "", "", false
	}
	return dir, name, true
}
