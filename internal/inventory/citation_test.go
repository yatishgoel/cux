package inventory

import (
	"go/ast"
	"go/parser"
	"go/token"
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
//
// The fake index deliberately contains names the real index never
// would — `ReapStrays`, `BenchmarkReapStrays`, `Testfoo`. If the only
// thing rejecting those is a lookup miss, then the rule that rejects
// them is untested and can be deleted with everything still green.
// Present in the index, they can only be rejected by the rule itself.
func fakeIndex() testIndex {
	return testIndex{
		"internal/proc": {
			"TestReapStrays":       true,
			"TestParsePSTable":     true,
			"FuzzParsePSTable":     true,
			"ReapStrays":           true,
			"BenchmarkReapStrays":  true,
			"ExampleReapStrays":    true,
			"Testfoo":              true,
			"TestDeclaredHereOnly": true,
		},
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

// only returns the single problem a cell must produce, failing if there
// is not exactly one. Asserting on the message and not merely the count
// is the point: two different defects both produce "one problem", and a
// test that cannot tell them apart passes for the wrong reason.
func only(t *testing.T, cell string) string {
	t.Helper()
	p := problemsFor(t, cell)
	if len(p) != 1 {
		t.Fatalf("%q: want exactly 1 problem, got %d: %v", cell, len(p), p)
	}
	return p[0]
}

func TestCitationResolvesWhenThePackageDeclaresIt(t *testing.T) {
	for _, cell := range []string{
		"internal/proc.TestReapStrays",
		"internal/proc.FuzzParsePSTable",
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
	msg := only(t, "internal/proc.TestProcessAlive")
	if !strings.Contains(msg, "internal/proc declares no TestProcessAlive") {
		t.Errorf("problem should name the package that was checked: %q", msg)
	}
	// And it must point at where the name really lives, or the failure
	// is a puzzle rather than a diagnosis.
	if !strings.Contains(msg, "internal/registry") {
		t.Errorf("problem should say where the name is declared: %q", msg)
	}
}

// The likelier typo is a wrong directory, not a wrong name. That lands
// on a different branch, and it needs the same hint.
func TestAWrongDirectoryAlsoSaysWhereTheNameLives(t *testing.T) {
	msg := only(t, "internal/procs.TestReapStrays")
	if !strings.Contains(msg, "no package directory internal/procs") {
		t.Errorf("problem should name the missing directory: %q", msg)
	}
	if !strings.Contains(msg, "internal/proc;") && !strings.Contains(msg, "internal/proc,") {
		t.Errorf("problem should point at internal/proc: %q", msg)
	}
}

// A name that exists nowhere must not acquire a misleading "it is
// declared in" suffix.
func TestAGenuinelyUnknownNameGetsNoLocationHint(t *testing.T) {
	msg := only(t, "internal/proc.TestNoSuchThingAnywhere")
	if strings.Contains(msg, "declared in") {
		t.Errorf("nothing declares it; the hint should be absent: %q", msg)
	}
}

func TestTheLocationHintListsEveryPackageThatDeclaresTheName(t *testing.T) {
	msg := only(t, "internal/proc.TestShared")
	for _, want := range []string{"internal/registry", "internal/store"} {
		if !strings.Contains(msg, want) {
			t.Errorf("hint should list %s: %q", want, msg)
		}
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
	msg := only(t, "TestReapStrays")
	if !strings.Contains(msg, "not package-qualified") {
		t.Fatalf("bare name must be rejected as unqualified: %q", msg)
	}
}

// A citation that IS qualified but does not name a runnable test must
// not be told to add the qualifier it already wrote. Each of these is
// present in the fake index, so a lookup miss cannot be what rejects
// them — only the runnable-name rule can.
func TestAQualifiedNonTestIsRejectedAsSuchAndNotAsUnqualified(t *testing.T) {
	for _, cell := range []string{
		"internal/proc.ReapStrays",
		"internal/proc.BenchmarkReapStrays",
		"internal/proc.ExampleReapStrays",
		"internal/proc.Testfoo", // compiles, looks like a test, go test never runs it
	} {
		msg := only(t, cell)
		if strings.Contains(msg, "not package-qualified") {
			t.Errorf("%q is qualified; the message sends the author to the wrong place: %q", cell, msg)
		}
		if !strings.Contains(msg, "not a name the go tool would run as a test") {
			t.Errorf("%q should be rejected as un-runnable: %q", cell, msg)
		}
	}
}

func TestMalformedCitationsAreRejectedAsUnqualified(t *testing.T) {
	for _, cell := range []string{"internal/proc.", ".TestReapStrays", "TestReapStrays"} {
		msg := only(t, cell)
		if !strings.Contains(msg, "not package-qualified") {
			t.Errorf("%q: %q", cell, msg)
		}
	}
}

func TestAnUnknownDirectoryIsRejected(t *testing.T) {
	msg := only(t, "internal/nope.TestReapStrays")
	if !strings.Contains(msg, "no package directory internal/nope") {
		t.Errorf("%q", msg)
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

// isTestName is the go tool's rule, and both the index and the citation
// parser go through it — so a name one accepts and the other does not is
// not expressible. These pin the rule itself.
func TestIsTestNameMatchesTheGoToolsRule(t *testing.T) {
	runs := []string{"Test", "TestFoo", "Test_foo", "Test1", "TestÜber"}
	skips := []string{"Testfoo", "Testify", "Tes", "testFoo", "XTestFoo"}
	for _, n := range runs {
		if !isTestName(n, "Test") {
			t.Errorf("%q: go test runs this", n)
		}
	}
	for _, n := range skips {
		if isTestName(n, "Test") {
			t.Errorf("%q: go test does not run this", n)
		}
	}
	if !isTestName("FuzzFoo", "Fuzz") || isTestName("FuzzFoo", "Test") {
		t.Error("Fuzz prefix")
	}
}

func parseFunc(t *testing.T, src string) *ast.FuncDecl {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "x_test.go", "package p\nimport \"testing\"\n"+src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			return fn
		}
	}
	t.Fatal("no func")
	return nil
}

// Indexing is by parse, not by regex, so the signature is checkable.
// Without that, a function the go tool would silently never run could
// back a behavior row.
func TestRunnableTestFuncChecksTheSignature(t *testing.T) {
	yes := []string{
		"func TestFoo(t *testing.T) {}",
		"func FuzzFoo(f *testing.F) {}",
		"func Test(t *testing.T) {}",
	}
	no := []string{
		"func TestFoo(t *testing.F) {}", // Test wants T
		"func FuzzFoo(f *testing.T) {}", // Fuzz wants F
		"func TestFoo() {}",
		"func TestFoo(t *testing.T, extra int) {}",
		"func TestFoo(t testing.T) {}",
		"func TestFoo(x int) {}",
		"func Testfoo(t *testing.T) {}",
		"func BenchmarkFoo(b *testing.B) {}",
		"func ExampleFoo() {}",
		"func helper(t *testing.T) {}",
	}
	for _, src := range yes {
		if !runnableTestFunc(parseFunc(t, src)) {
			t.Errorf("should be indexed: %s", src)
		}
	}
	for _, src := range no {
		if runnableTestFunc(parseFunc(t, src)) {
			t.Errorf("should NOT be indexed: %s", src)
		}
	}
}
