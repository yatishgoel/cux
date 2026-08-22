package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeCodex writes an executable that behaves as the script says.
//
// Every test here runs against one of these. CI has no Codex, no
// ~/.codex, no credentials and no network, and that is the point: a
// detector whose tests need the real thing installed is a detector
// nobody can change safely.
func fakeCodex(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("sh-based fixture")
	}
	p := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func detectWith(t *testing.T, path string) Installation {
	t.Helper()
	t.Setenv(EnvBin, path)
	return Detect(context.Background())
}

// CODEXDETECT-001: absent is an answer, not an error.
//
// Most machines running cux have no Codex at all, and a detector that
// reported that as a failure would make every status surface show an
// error for a perfectly ordinary setup.
func TestNotInstalledIsNotAnError(t *testing.T) {
	t.Setenv(EnvBin, "")
	t.Setenv("PATH", t.TempDir())

	got := Detect(context.Background())
	if got.Found {
		t.Error("found a codex that is not there")
	}
	if got.Err != nil {
		t.Errorf("absence reported as an error: %v", got.Err)
	}
	if got.Path != "" || got.RawVersion != "" {
		t.Errorf("absence carried detail: %+v", got)
	}
}

// CODEXDETECT-002: the version the installed binary actually prints.
func TestParsesTheVersionCodexPrints(t *testing.T) {
	got := detectWith(t, fakeCodex(t, `echo "codex-cli 0.146.0"`))
	if !got.Found || got.Err != nil {
		t.Fatalf("%+v", got)
	}
	if got.RawVersion != "codex-cli 0.146.0" {
		t.Errorf("raw = %q", got.RawVersion)
	}
	if !got.VersionParsed || got.Version != (Version{0, 146, 0}) {
		t.Errorf("version = %v parsed=%v", got.Version, got.VersionParsed)
	}
}

// A version is found anywhere in the line, not only in the exact shape
// observed once. Requiring the observed shape is how a detector starts
// reporting "unknown" after a cosmetic change upstream.
func TestFindsAVersionInAnySurroundingText(t *testing.T) {
	for _, out := range []string{
		"codex-cli 0.146.0",
		"0.146.0",
		"codex 0.146.0 (build abc123)",
		"  codex-cli   0.146.0  ",
	} {
		got := detectWith(t, fakeCodex(t, "echo '"+out+"'"))
		if !got.VersionParsed || got.Version != (Version{0, 146, 0}) {
			t.Errorf("%q -> %v parsed=%v", out, got.Version, got.VersionParsed)
		}
	}
}

// CODEXDETECT-003: unparseable output keeps the raw string.
//
// The binary answered; cux just does not understand it. Discarding the
// string would leave a bug report with nothing in it.
func TestMalformedVersionKeepsTheRawString(t *testing.T) {
	got := detectWith(t, fakeCodex(t, `echo "not a version at all"`))
	if !got.Found {
		t.Fatal("not found")
	}
	if got.Err != nil {
		t.Errorf("unparseable output reported as an error: %v", got.Err)
	}
	if got.VersionParsed {
		t.Error("claimed to parse a version that is not there")
	}
	if got.RawVersion != "not a version at all" {
		t.Errorf("raw = %q, want it kept verbatim", got.RawVersion)
	}
}

// A binary that fails is found-but-broken, which is different from
// absent and different from working.
func TestNonZeroExitIsReportedAsAProbeError(t *testing.T) {
	got := detectWith(t, fakeCodex(t, `echo "boom" >&2; exit 3`))
	if !got.Found {
		t.Fatal("a failing binary is still installed")
	}
	if got.Err == nil {
		t.Fatal("a non-zero exit was reported as success")
	}
	if !strings.Contains(got.Err.Error(), "boom") {
		t.Errorf("err = %q, want it to carry what the binary said", got.Err)
	}
}

// Some tools print their version to stderr. That is not a failure.
func TestAVersionOnStderrIsStillAVersion(t *testing.T) {
	got := detectWith(t, fakeCodex(t, `echo "codex-cli 0.146.0" >&2`))
	if got.Err != nil {
		t.Fatalf("err = %v", got.Err)
	}
	if !got.VersionParsed || got.Version != (Version{0, 146, 0}) {
		t.Errorf("version = %v parsed=%v", got.Version, got.VersionParsed)
	}
}

// CODEXDETECT-004: a hung binary does not hang cux.
//
// macOS has no timeout(1), which is a small reminder that bounding a
// subprocess belongs with the code that starts it.
func TestAHungBinaryTimesOutRatherThanBlocking(t *testing.T) {
	// `sleep` in a shell script is the shape that matters: the shell is
	// what cux starts and signals, and the sleep is a grandchild that
	// inherits the pipes. Whether the shell execs it or forks it varies,
	// which is why an earlier version of this test passed and failed on
	// alternate runs against the same code.
	bin := fakeCodex(t, "sleep 30")
	t.Setenv(EnvBin, bin)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	done := make(chan Installation, 1)
	go func() { done <- Detect(ctx) }()

	select {
	case got := <-done:
		if got.Err == nil {
			t.Fatal("a hung binary reported success")
		}
		// Well inside the sleep: the deadline is what ended this, not
		// the child finishing.
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("returned after %s; the timeout is not bounding the probe", elapsed)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Detect did not return; the probe is unbounded")
	}
}

// A chatty binary is read up to the cap and no further.
func TestOutputIsBounded(t *testing.T) {
	// A version first, then far more than the cap.
	got := detectWith(t, fakeCodex(t,
		`echo "codex-cli 0.146.0"; head -c 5000000 /dev/zero | tr '\0' 'x'`))
	if got.Err != nil {
		t.Fatalf("err = %v", got.Err)
	}
	if !got.VersionParsed {
		t.Error("the version on the first line was lost")
	}
	if len(got.RawVersion) > 4096 {
		t.Errorf("kept %d bytes of a single line", len(got.RawVersion))
	}
}

// An override that names something unusable says so, rather than
// falling back to PATH and reporting a different binary than the user
// asked for.
func TestAnUnusableOverrideIsReportedNotIgnored(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvBin, filepath.Join(dir, "does-not-exist"))
	if got := Detect(context.Background()); got.Found {
		t.Errorf("a missing override resolved to %q", got.Path)
	}

	// A directory is not an executable.
	t.Setenv(EnvBin, dir)
	if got := Detect(context.Background()); got.Found {
		t.Errorf("a directory resolved as an executable: %q", got.Path)
	}
}

// Path is what cux would EXECUTE, and is not claimed to be the binary.
//
// On the common npm install, `codex` on PATH is a ~7 KB JavaScript shim
// that selects a per-platform package and re-executes the real 271 MB
// executable three directories deeper. A field named for the binary
// would be wrong on most installations.
func TestPathIsWhatWouldBeExecuted(t *testing.T) {
	bin := fakeCodex(t, `echo "codex-cli 0.146.0"`)
	got := detectWith(t, bin)
	if got.Path != bin {
		t.Errorf("path = %q, want the resolved executable %q", got.Path, bin)
	}
}

func TestVersionOrdering(t *testing.T) {
	v := func(a, b, c int) Version { return Version{a, b, c} }
	cases := []struct {
		have, want Version
		atLeast    bool
	}{
		{v(0, 146, 0), v(0, 146, 0), true},
		{v(0, 146, 1), v(0, 146, 0), true},
		{v(0, 147, 0), v(0, 146, 9), true},
		{v(1, 0, 0), v(0, 999, 999), true},
		{v(0, 145, 9), v(0, 146, 0), false},
		{v(0, 146, 0), v(0, 146, 1), false},
	}
	for _, c := range cases {
		if got := c.have.AtLeast(c.want); got != c.atLeast {
			t.Errorf("%v.AtLeast(%v) = %v", c.have, c.want, got)
		}
	}
}
