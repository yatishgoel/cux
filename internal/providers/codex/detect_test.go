package codex

import (
	"context"
	"fmt"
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
	// Every caller spawns a fake binary, so every caller needs the
	// stretch. Applied HERE rather than at each call site, because the
	// comment on stretchProbeTimeout says "every test that spawns one
	// uses this, so the next one added does too" -- and then
	// TestTwoVersionsOnOneLine was added without it and failed under a
	// full parallel run while passing alone.
	//
	// A convention that depends on the next author remembering is not a
	// convention; putting it in the shared helper makes it structural.
	stretchProbeTimeout(t)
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
// stretchProbeTimeout removes the machine's load from the assertion.
//
// The probe's 5s deadline is a production value and a terrible test
// input: a test that spawns a fake binary and waits for it is also
// measuring how busy the machine is, and fails under a full parallel
// run while passing in isolation. Every test that spawns one uses this,
// so the next one added does too.
func stretchProbeTimeout(t *testing.T) {
	t.Helper()
	restore := probeTimeout
	probeTimeout = time.Minute
	t.Cleanup(func() { probeTimeout = restore })
}

func TestFindsAVersionInAnySurroundingText(t *testing.T) {
	stretchProbeTimeout(t)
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

// And the package's own deadline bounds a caller who set none.
//
// The test above supplies a 200ms parent, which wins over probeTimeout —
// so deleting probeTimeout entirely left it green. This is the property
// every caller that passes context.Background() depends on.
func TestTheProbeHasItsOwnDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out probeTimeout")
	}
	bin := fakeCodex(t, "sleep 60")
	t.Setenv(EnvBin, bin)

	start := time.Now()
	done := make(chan Installation, 1)
	go func() { done <- Detect(context.Background()) }()

	select {
	case got := <-done:
		if got.Err == nil {
			t.Fatal("a hung binary reported success")
		}
		// probeTimeout plus WaitDelay, with room to spare — and well
		// short of the sleep, which is what says the deadline ended it.
		if elapsed := time.Since(start); elapsed > 30*time.Second {
			t.Errorf("returned after %s; probeTimeout is not bounding anything", elapsed)
		}
	case <-time.After(50 * time.Second):
		t.Fatal("Detect never returned with a background context")
	}
}

// A chatty binary is read up to the cap and no further.
//
// Two separate properties, and the first version of this test pinned
// only one of them. With a newline before the flood, firstLine cuts at
// the newline whatever the cap is — so removing the limitedWriter
// entirely left this green while 5 MB was buffered in memory.
// floodBytes is how much a "chatty binary" fixture writes.
//
// Eight times maxProbeOutput, which is all the headroom the bound needs
// — and deliberately not the 5 MB this started with. Pushing 5 MB
// through a pipe took ~2.5s per probe against a 5s probeTimeout, so on a
// loaded machine the fixture itself tripped the deadline and the test
// reported a good version as a failed probe. A bounding test that fails
// when the machine is busy is a bounding test nobody trusts.
//
// Shrinking it was necessary and not sufficient: 512 KB is 0.07s of
// work, so the delay was never the data volume, it was scheduling under
// a parallel suite. The deadline itself had to leave the assertion, and
// does — see the top of TestOutputIsBounded.
const floodBytes = 8 * maxProbeOutput

func TestOutputIsBounded(t *testing.T) {
	// This test is about the CAP, not about the clock. Against the real
	// 5s deadline it also measured how busy the machine was, and failed
	// on main at 6.22s under a full parallel suite run while passing in
	// 1.09s isolated. Raising the deadline removes the variable that has
	// nothing to do with what is being asserted.
	stretchProbeTimeout(t)

	flood := fmt.Sprintf(`head -c %d /dev/zero | tr '\0' 'x'`, floodBytes)

	// 1. A version, then a flood behind a newline. This pins the
	//    short-write fix: return the truncated length and io.Copy
	//    reports ErrShortWrite, the pipe closes, and the child dies of
	//    SIGPIPE — a good version reported as a failed probe.
	got := detectWith(t, fakeCodex(t, `echo "codex-cli 0.146.0"; `+flood))
	if got.Err != nil {
		t.Fatalf("a chatty binary was reported as failing: %v", got.Err)
	}
	if !got.VersionParsed {
		t.Error("the version on the first line was lost")
	}

	// 2. A flood with NO newline at all. Only the read cap can bound
	//    this, so it is what fails if the limitedWriter goes away.
	got = detectWith(t, fakeCodex(t, flood))
	if len(got.RawVersion) > maxReportedLine {
		t.Errorf("RawVersion kept %d bytes of an unterminated line, want at most %d",
			len(got.RawVersion), maxReportedLine)
	}
}

// What a binary prints reaches error text and any status surface that
// renders an Installation. It comes from a program cux did not write, so
// escape sequences in that position are terminal injection.
func TestChildOutputCannotRepaintTheTerminal(t *testing.T) {
	got := detectWith(t, fakeCodex(t, `printf 'codex-cli 0.146.0\033[2J\033[H\r\n'`))
	if strings.ContainsRune(got.RawVersion, 0x1b) {
		t.Errorf("an escape sequence survived into RawVersion: %q", got.RawVersion)
	}
	for _, r := range got.RawVersion {
		if r < 0x20 || r == 0x7f {
			t.Errorf("a control byte survived into RawVersion: %q", got.RawVersion)
			break
		}
	}
	if !got.VersionParsed {
		t.Error("sanitising lost the version")
	}

	// And the same for an error message.
	got = detectWith(t, fakeCodex(t, `printf 'boom\033[2Jmore\n' >&2; exit 2`))
	if got.Err == nil {
		t.Fatal("expected a probe error")
	}
	if strings.ContainsRune(got.Err.Error(), 0x1b) {
		t.Errorf("an escape sequence survived into the error: %q", got.Err)
	}
}

// An override that names something unusable says so, rather than
// falling back to PATH and reporting a different binary than the user
// asked for.
// A misconfigured override is reported, not reported as absence.
//
// Telling a user who typo'd CUX_CODEX_BIN that they have no Codex sends
// them at the wrong problem — and contradicts the reason resolve refuses
// to fall back to PATH at all. The earlier version of this test asserted
// only that Found was false, which "no Codex installed" also satisfies.
func TestAnUnusableOverrideIsReportedNotIgnored(t *testing.T) {
	dir := t.TempDir()
	// PATH cleared, so a real codex on the machine cannot mask this.
	t.Setenv("PATH", t.TempDir())

	notAFile := filepath.Join(dir, "does-not-exist")
	notExecutable := filepath.Join(dir, "data")
	if err := os.WriteFile(notExecutable, []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, path := range map[string]string{
		"missing":        notAFile,
		"a directory":    dir,
		"not executable": notExecutable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvBin, path)
			got := Detect(context.Background())
			if got.Found {
				t.Errorf("resolved to %q", got.Path)
			}
			if got.Err == nil {
				t.Fatalf("%s was reported as plain absence", name)
			}
			if !strings.Contains(got.Err.Error(), EnvBin) {
				t.Errorf("err = %q, want it to name %s so the user knows what to fix", got.Err, EnvBin)
			}
		})
	}

	// And a genuinely absent Codex is still absence, with no error.
	t.Setenv(EnvBin, "")
	if got := Detect(context.Background()); got.Found || got.Err != nil {
		t.Errorf("absence became an error: %+v", got)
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

// A prerelease is not the release.
//
// 0.147.0-alpha.1 parsed as {0,147,0} satisfies AtLeast(0.147.0), so a
// future gate would accept an alpha that lacks the very feature it is
// gating on — silently, since nothing distinguishes it from a real
// 0.147.0.
func TestAPrereleaseIsNotTakenForTheRelease(t *testing.T) {
	for _, out := range []string{
		"codex-cli 0.147.0-alpha.1",
		"codex-cli 0.147.0-rc.2",
		"codex-cli 0.147.0+build.5",
	} {
		got := detectWith(t, fakeCodex(t, "echo '"+out+"'"))
		if got.VersionParsed {
			t.Errorf("%q parsed as %v; a prerelease must not pass for the release", out, got.Version)
		}
		if got.RawVersion != out {
			t.Errorf("%q lost its raw string: %q", out, got.RawVersion)
		}
	}
}

// Two versions on one line is ambiguous, and guessing is how cux would
// report a wrapper's runtime version as Codex's — indistinguishably from
// a correct answer.
func TestTwoVersionsOnOneLine(t *testing.T) {
	// The product name disambiguates.
	got := detectWith(t, fakeCodex(t, `echo "node v22.14.0 codex 0.146.0"`))
	if !got.VersionParsed || got.Version != (Version{0, 146, 0}) {
		t.Errorf("version = %v parsed=%v, want Codex's 0.146.0", got.Version, got.VersionParsed)
	}

	// With nothing to disambiguate, cux says it could not parse rather
	// than picking one.
	got = detectWith(t, fakeCodex(t, `echo "1.2.3 and 4.5.6"`))
	if got.VersionParsed {
		t.Errorf("an ambiguous line parsed as %v", got.Version)
	}
	if got.RawVersion == "" {
		t.Error("the raw string was discarded on an ambiguous line")
	}
}

// Numbers no int can hold, and a leading dash, do not panic or lie.
func TestPathologicalVersionStrings(t *testing.T) {
	cases := map[string]bool{
		"999999999999999999999.1.1": false, // overflows Atoi
		"-1.2.3":                    true,  // the sign is not part of \d+
		"0.0.0":                     true,  // a genuine zero version
	}
	for out, wantParsed := range cases {
		got := detectWith(t, fakeCodex(t, "echo '"+out+"'"))
		if got.VersionParsed != wantParsed {
			t.Errorf("%q parsed=%v want %v (version %v)", out, got.VersionParsed, wantParsed, got.Version)
		}
	}
}

// cux must not probe itself as the agent, the same guard Claude's
// runtime has. Absent, the asymmetry reads as an oversight.
func TestRefusesToProbeCuxAsCodex(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "cux")
	if err := os.WriteFile(self, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvBin, self)
	got := Detect(context.Background())
	if got.Found {
		t.Fatal("cux agreed to probe itself as codex")
	}
	if got.Err == nil || !strings.Contains(got.Err.Error(), "loop") {
		t.Errorf("err = %v, want it to name the loop", got.Err)
	}
}

// The read cap is a memory bound, and it is not observable end-to-end.
//
// firstLine truncates the REPORTED string to maxReportedLine whatever
// the reader does, so a test that only inspects RawVersion stays green
// with the cap removed and 5 MB buffered — which is exactly what an
// earlier version of TestOutputIsBounded did. The cap is what stops a
// wedged binary taking memory with it, so it is pinned here, directly.
func TestLimitedWriterCapsWhatItKeeps(t *testing.T) {
	cases := []struct {
		name      string
		cap       int
		writes    []int
		wantKept  int
		wantTotal int // what Write must report, or io.Copy calls it a short write
	}{
		{"under the cap", 100, []int{10, 20}, 30, 30},
		{"exactly the cap", 30, []int{10, 20}, 30, 30},
		{"over the cap", 25, []int{10, 20}, 25, 30},
		{"cap of zero", 0, []int{10}, 0, 10},
		{"empty write", 10, []int{0}, 0, 0},
		{"far over the cap", 8, []int{1000, 1000}, 8, 2000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var kept strings.Builder
			w := &limitedWriter{w: &kept, remaining: c.cap}
			reported := 0
			for _, n := range c.writes {
				got, err := w.Write(make([]byte, n))
				if err != nil {
					t.Fatalf("write errored: %v", err)
				}
				// Reporting fewer bytes than it was handed is a short
				// write. io.Copy stops, os/exec closes the pipe, and
				// the child dies of SIGPIPE — a good version reported
				// as a failed probe.
				if got != n {
					t.Fatalf("Write(%d) reported %d; a short write kills the child", n, got)
				}
				reported += got
			}
			if reported != c.wantTotal {
				t.Errorf("reported %d bytes total, want %d", reported, c.wantTotal)
			}
			if kept.Len() != c.wantKept {
				t.Errorf("kept %d bytes, want at most the cap (%d)", kept.Len(), c.wantKept)
			}
		})
	}
}

// And the cap the probe actually uses is the one wired in.
func TestTheProbeReaderIsCapped(t *testing.T) {
	var kept strings.Builder
	w := &limitedWriter{w: &kept, remaining: maxProbeOutput}
	// Five megabytes, in realistic 32 KB chunks.
	for i := 0; i < 160; i++ {
		if _, err := w.Write(make([]byte, 32*1024)); err != nil {
			t.Fatal(err)
		}
	}
	if kept.Len() > maxProbeOutput {
		t.Errorf("buffered %d bytes, want at most %d", kept.Len(), maxProbeOutput)
	}
}

// The read cap must be WIRED, not merely correct in isolation.
//
// TestLimitedWriterCapsWhatItKeeps unit-tests the writer; nothing pinned
// that it is actually attached to the child's pipes. Replacing
// `cmd.Stdout = &limitedWriter{...}` with a bare buffer left the suite
// green, because every other assertion looks at RawVersion, which
// firstLine caps at 256 whatever the reader did.
//
// run returns the captured stdout, so the wiring is directly
// observable — which is what makes this the right level to assert it.
func TestTheCapIsWiredToTheChildsPipes(t *testing.T) {
	// The clock is not what this measures. Under a full parallel suite
	// it raced the 5s probeTimeout and failed; in isolation it passes.
	restore := probeTimeout
	probeTimeout = time.Minute
	t.Cleanup(func() { probeTimeout = restore })

	path := fakeCodex(t, fmt.Sprintf(`head -c %d /dev/zero | tr '\0' 'x'`, floodBytes))

	out, err := run(context.Background(), path, "--version")
	if err != nil {
		t.Fatalf("probing a chatty binary: %v", err)
	}
	if len(out) > maxProbeOutput {
		t.Errorf("run captured %d bytes, want at most %d — the cap is not attached to stdout",
			len(out), maxProbeOutput)
	}
	if len(out) == 0 {
		t.Error("run captured nothing, so this asserts nothing about the cap")
	}
}

// The same for stderr, which is read into the error message.
func TestTheCapIsWiredToStderrToo(t *testing.T) {
	restore := probeTimeout
	probeTimeout = time.Minute
	t.Cleanup(func() { probeTimeout = restore })

	path := fakeCodex(t, fmt.Sprintf(`head -c %d /dev/zero | tr '\0' 'x' >&2; exit 1`, floodBytes))

	_, err := run(context.Background(), path, "--version")
	if err == nil {
		t.Fatal("a failing binary reported success")
	}
	if len(err.Error()) > maxProbeOutput {
		t.Errorf("the error carries %d bytes — the cap is not attached to stderr", len(err.Error()))
	}
}
