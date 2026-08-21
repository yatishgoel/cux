package inventory

import (
	"strings"
	"testing"
)

// The resolver behind INV-004, tested against synthetic indexes.
//
// INV-004 itself can only ever say "the repo is currently consistent".
// It cannot say "and it would have caught the thing it exists to catch",
// because the repo does not contain the defect. These do: each case is
// the shape of a citation that used to be accepted, or that a future
// loosening would accept again.

func fakeIndex() testIndex {
	return testIndex{
		"internal/proc": {"TestReapStrays": true, "TestParsePSTable": true},
		// Two packages declaring the same test name. The repo has no
		// such pair today, which is exactly why it has to be tested
		// here — the first one to appear must not silently satisfy the
		// other package's rows.
		"internal/registry": {"TestProcessAlive": true, "TestShared": true},
		"internal/store":    {"TestShared": true},
		"cmd/cux":           {"TestSetupInstalled": true},
	}
}

func problemsFor(t *testing.T, cell string) []string {
	t.Helper()
	return resolveCitations(fakeIndex(), "ROW-001", cell)
}

func TestCitationResolvesWhenThePackageDeclaresIt(t *testing.T) {
	for _, cell := range []string{
		"internal/proc.TestReapStrays",
		"internal/proc.TestReapStrays, internal/proc.TestParsePSTable",
		"cmd/cux.TestSetupInstalled",
		"—",
		"",
	} {
		if p := problemsFor(t, cell); len(p) != 0 {
			t.Errorf("%q should resolve, got %v", cell, p)
		}
	}
}

// The #69 defect itself: the name is real, the package is not the one
// that could fail with the row.
func TestCitationIsNotSatisfiedByASameNamedTestInAnotherPackage(t *testing.T) {
	p := problemsFor(t, "internal/proc.TestProcessAlive")
	if len(p) != 1 {
		t.Fatalf("want 1 problem, got %v", p)
	}
	if !strings.Contains(p[0], "internal/proc declares no TestProcessAlive") {
		t.Errorf("problem should name the package that was checked: %q", p[0])
	}
	// And it must point at where the name really lives, or the failure
	// is a puzzle rather than a diagnosis.
	if !strings.Contains(p[0], "internal/registry") {
		t.Errorf("problem should say where the name is declared: %q", p[0])
	}
}

// Duplicate names across packages must both resolve, each only against
// its own package.
func TestDuplicateTestNamesAcrossPackagesAreSupported(t *testing.T) {
	for _, ok := range []string{"internal/registry.TestShared", "internal/store.TestShared"} {
		if p := problemsFor(t, ok); len(p) != 0 {
			t.Errorf("%q should resolve, got %v", ok, p)
		}
	}
	if p := problemsFor(t, "internal/proc.TestShared"); len(p) != 1 {
		t.Errorf("a third package must not inherit the name, got %v", p)
	}
}

// No silent fallback to bare-name lookup. An unqualified citation is the
// old format; accepting it "just this once" is how the defect returns.
func TestUnqualifiedCitationIsRejected(t *testing.T) {
	p := problemsFor(t, "TestReapStrays")
	if len(p) != 1 || !strings.Contains(p[0], "not package-qualified") {
		t.Fatalf("bare name must be rejected as unqualified, got %v", p)
	}
}

func TestMalformedCitationsFailLoudly(t *testing.T) {
	cases := map[string]string{
		"unknown package":     "internal/nope.TestReapStrays",
		"trailing dot":        "internal/proc.",
		"leading dot":         ".TestReapStrays",
		"not a test function": "internal/proc.ReapStrays",
		"benchmark, not test": "internal/proc.BenchmarkReapStrays",
	}
	for why, cell := range cases {
		if p := problemsFor(t, cell); len(p) != 1 {
			t.Errorf("%s: %q should produce exactly one problem, got %v", why, cell, p)
		}
	}
}

// Every citation in a multi-test cell is checked, not just the first.
func TestEveryCitationInACellIsChecked(t *testing.T) {
	p := problemsFor(t, "internal/proc.TestReapStrays, internal/proc.TestMissing, TestBare")
	if len(p) != 2 {
		t.Fatalf("want 2 problems from a 3-citation cell, got %v", p)
	}
}

func TestSplitCitationTakesTheLastDot(t *testing.T) {
	dir, name, ok := splitCitation("internal/proc.TestReapStrays")
	if !ok || dir != "internal/proc" || name != "TestReapStrays" {
		t.Errorf("split = %q, %q, %v", dir, name, ok)
	}
	// A dot in the directory is not ambiguous: a function name has
	// none, so the last dot is always the separator.
	dir, name, ok = splitCitation("internal/v1.2/pkg.TestFoo")
	if !ok || dir != "internal/v1.2/pkg" || name != "TestFoo" {
		t.Errorf("dotted directory split = %q, %q, %v", dir, name, ok)
	}
	// A dot-free citation has no split at all, and must not fall back to
	// treating the whole string as a name.
	if _, _, ok := splitCitation("TestReapStrays"); ok {
		t.Error("an unqualified citation must not split")
	}
}
