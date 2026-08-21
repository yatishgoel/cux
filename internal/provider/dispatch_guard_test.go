package provider

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// DISPATCH-004: no provider dispatch in the tree falls back to Claude.
//
// The negative architecture test. Every guard cux has against a future
// provider silently executing Claude behavior is a switch that errors on
// its default arm, and the failure mode is a one-line edit by someone
// who wants the build to work: `default: return claude…`.
//
// That edit is invisible to every other test, because Claude is the only
// provider — the fallback and the correct answer are the same value
// today, and only stop agreeing on the day a second provider exists,
// which is exactly the day nobody is looking at this code.
//
// So this scans the source. It is a blunt instrument and deliberately
// so: a precise one would have to understand control flow, and a test
// that can be defeated by moving a line is not a guard.
func TestNoProviderDispatchFallsBackToClaude(t *testing.T) {
	root := moduleRoot(t)

	// A default arm followed, within a few lines, by something naming
	// claude. Case-INSENSITIVE, and that is the whole point: the first
	// version of this test matched only capital `Claude`, so a fallback
	// returning `claudeVerifierFor()` — the actual Claude verifier, the
	// exact edit this guards against — passed it. A guard that misses
	// the real thing while catching a hypothetical is worse than none.
	defaultArm := regexp.MustCompile(`(?is)\bdefault:\s*\n[^}]{0,200}?\bclaude`)

	var offenders []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case ".git", "node_modules", "testdata", "docs":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		for _, m := range defaultArm.FindAllString(src, -1) {
			// The distinguishing property, and it is a real one rather
			// than a list of exemptions: a fallback DISPATCH yields
			// Claude as a value, while safe code that mentions claude in
			// a default arm is returning an ERROR or rendering a string.
			//
			// So a default arm that errors is fine however it words the
			// message — `config.Set` rejects a bad theme with
			// "must be default|claude", which is not a dispatch.
			if strings.Contains(m, "Errorf(") || strings.Contains(m, "errors.New(") {
				continue
			}
			// A String() method rendering a literal is likewise not a
			// dispatch.
			if strings.Contains(m, `return "`) {
				continue
			}
			rel, _ := filepath.Rel(root, path)
			offenders = append(offenders, rel+": "+strings.Join(strings.Fields(m), " "))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("a provider dispatch appears to default to Claude — an unregistered provider must be an error, never a fallback:\n  %s",
			strings.Join(offenders, "\n  "))
	}
}

// DISPATCH-005: the neutral vocabulary package imports nothing internal.
//
// `provider` is a leaf with several dependents below the orchestrators,
// so a single import out of it is an instant cycle — and the cycles are
// each one line away: a runtime seam reaching for the supervisor, a
// verifier table reaching for its adapter, a registry reaching for
// everything.
//
// `go build` would catch a true cycle. This catches the step before it:
// an import that is legal today and makes the next one fatal.
func TestProviderPackageImportsNothingInternal(t *testing.T) {
	root := moduleRoot(t)
	dir := filepath.Join(root, "internal", "provider")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if i := strings.Index(string(b), "inulute/cux/internal/"); i >= 0 {
			line := string(b)[i:]
			if nl := strings.IndexByte(line, '\n'); nl > 0 {
				line = line[:nl]
			}
			t.Errorf("%s imports an internal package (%s); provider must stay a leaf", e.Name(), strings.TrimSpace(line))
		}
	}
}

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
