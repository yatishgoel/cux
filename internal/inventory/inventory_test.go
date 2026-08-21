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

// INV-004: every test named by a behavior row actually exists. A row may
// cite several comma-separated tests; all must resolve.
//
// This is the check that catches a fix which quietly deletes the
// characterization coverage instead of evolving it.
func TestEveryNamedTestExists(t *testing.T) {
	root := repoRoot(t)
	rows := parseMarkdown(t, root)

	have := map[string]bool{}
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
		for _, m := range testFnRE.FindAllStringSubmatch(string(b), -1) {
			have[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var missing []string
	for _, r := range rows {
		for _, name := range strings.Split(r.Test, ",") {
			name = strings.TrimSpace(name)
			if name == "" || name == "—" {
				continue
			}
			if !have[name] {
				missing = append(missing, r.ID+" → "+name)
			}
		}
	}
	sort.Strings(missing)
	if len(missing) != 0 {
		t.Fatalf("behavior rows name %d test(s) that do not exist:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
}
