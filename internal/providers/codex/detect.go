package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// EnvBin overrides the executable cux probes, mirroring CUX_CLAUDE_BIN.
const EnvBin = "CUX_CODEX_BIN"

// probeTimeout bounds a version probe.
//
// Generous for `codex --version`, which returns in milliseconds, and
// short enough that a hung binary does not stall whatever asked. There
// is no shell wrapper doing this: macOS has no timeout(1), and bounding
// a subprocess belongs with the code that starts it rather than with the
// environment it happens to run in.
const probeTimeout = 5 * time.Second

// maxProbeOutput caps what a probe will read from a child.
//
// `codex --version` prints one line. Anything reading more than this is
// not answering the question, and an unbounded read on a path cux runs
// at startup is a way for a wedged binary to take memory with it.
const maxProbeOutput = 64 * 1024

// Installation is what cux could learn about the Codex on this machine.
//
// A zero value means "not found", which is a legitimate answer and not
// an error condition: most machines running cux have no Codex at all.
type Installation struct {
	// Found reports whether an executable was resolvable.
	Found bool

	// Path is what cux would execute.
	//
	// NOT necessarily the binary. On the common npm install, `codex` on
	// PATH is a ~7 KB JavaScript shim that selects a per-platform
	// package and re-executes the real 271 MB executable three
	// directories deeper. Reporting this as "the binary" would be wrong
	// on most installations, so it is named for what it is: the thing
	// cux would run. Anything that needs the real executable has to go
	// looking, and nothing in Phase 6 does.
	Path string

	// RawVersion is the first line the executable printed, trimmed.
	// Kept verbatim even when it does not parse, because an unexpected
	// string is evidence and discarding it leaves a bug report with
	// nothing in it.
	RawVersion string

	// Version is RawVersion parsed, when it parsed.
	Version Version

	// VersionParsed distinguishes "0.0.0 because the string was
	// unreadable" from a genuine 0.0.0.
	VersionParsed bool

	// Err is why detection failed, when it did. A binary that is simply
	// absent is not an error — Found is false and Err is nil.
	Err error
}

// Version is a comparable three-part version.
type Version struct{ Major, Minor, Patch int }

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }

// AtLeast reports whether v is no older than w.
func (v Version) AtLeast(w Version) bool {
	switch {
	case v.Major != w.Major:
		return v.Major > w.Major
	case v.Minor != w.Minor:
		return v.Minor > w.Minor
	default:
		return v.Patch >= w.Patch
	}
}

// versionRE finds a dotted version anywhere in the output.
//
// Anywhere, not anchored: 0.146.0 prints "codex-cli 0.146.0", and a
// future build could reasonably print a prefix, a suffix, or a build
// tag. Requiring the exact shape observed once is how a detector starts
// reporting "unknown version" after an upstream cosmetic change.
var versionRE = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// Detect probes for a Codex installation.
//
// Read-only by construction: the only thing it runs is `--version`,
// with no config override, no subcommand, and no argument that could
// reach a mutating path. Verified against 0.146.0 with auth.json and
// config.toml hashed either side — byte-identical.
func Detect(ctx context.Context) Installation {
	path, err := resolve()
	if err != nil {
		// Not found is an answer, not a failure.
		return Installation{}
	}

	out, err := run(ctx, path, "--version")
	if err != nil {
		return Installation{Found: true, Path: path, Err: err}
	}

	inst := Installation{Found: true, Path: path, RawVersion: firstLine(out)}
	if v, ok := parseVersion(inst.RawVersion); ok {
		inst.Version, inst.VersionParsed = v, true
	}
	return inst
}

// resolve finds what cux would execute.
func resolve() (string, error) {
	if override := os.Getenv(EnvBin); override != "" {
		// An override names a file directly; PATH lookup would ignore
		// an absolute path that is not executable and report "not
		// found", which hides the real problem.
		if fi, err := os.Stat(override); err != nil || fi.IsDir() {
			return "", fmt.Errorf("codex: %s names %s, which is not an executable file", EnvBin, override)
		}
		return override, nil
	}
	return exec.LookPath("codex")
}

// run executes one bounded probe and returns its stdout.
//
// No shell. The arguments are compile-time constants in this package and
// nothing a user supplies reaches them, but going through a shell would
// make that a property of the callers rather than of this function.
func run(ctx context.Context, path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...)
	// Explicitly no stdin: a probe that blocks waiting for input would
	// hold its slot until the timeout, and there is nothing to type at
	// `--version`.
	cmd.Stdin = nil
	// Cancelling the context kills the child cux started — and not the
	// grandchildren it started. `codex` on PATH is commonly a shell or
	// JavaScript shim that re-executes the real binary, so the process
	// that inherits these pipes is frequently not the one that gets the
	// signal. Without WaitDelay, Run blocks until every holder of the
	// write end exits, and the timeout bounds nothing: a hung probe was
	// observed taking the full sleep rather than the deadline.
	//
	// WaitDelay closes the pipes a moment after cancellation and lets
	// Wait return. cux does not reap the survivor here — this is a
	// probe, not a supervised launch, and proc's reaping is for a
	// runtime that owns the tree it started.
	cmd.WaitDelay = time.Second

	var stdout, stderr strings.Builder
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: maxProbeOutput}
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: maxProbeOutput}

	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("codex: %s did not answer within %s", path, probeTimeout)
	}
	if err != nil {
		// Some tools print their version to stderr. Report both, but
		// keep the message short — the first line of each is what
		// diagnoses this.
		return "", fmt.Errorf("codex: probing %s failed: %w%s", path, err, tail(firstLine(stderr.String())))
	}
	if s := stdout.String(); s != "" {
		return s, nil
	}
	// Fall back to stderr rather than reporting an empty version for a
	// binary that answered.
	return stderr.String(), nil
}

// limitedWriter keeps the first n bytes and discards the rest, without
// failing — a chatty binary is not an error, it is just not read past
// the point where it stopped answering the question.
//
// It must always report the FULL length it was handed. Returning the
// truncated length is a short write, io.Copy treats that as an error and
// stops, os/exec then closes the pipe, and the child dies of SIGPIPE —
// so a binary that printed a good version followed by too much output
// would be reported as a failed probe. That is exactly what happened
// before the bounded-output test was written.
type limitedWriter struct {
	w         io.Writer
	remaining int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.remaining <= 0 {
		return len(p), nil
	}
	keep := p
	if len(keep) > l.remaining {
		keep = keep[:l.remaining]
	}
	n, err := l.w.Write(keep)
	l.remaining -= n
	return len(p), err
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(strings.TrimSuffix(s, "\r"))
}

func tail(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func parseVersion(s string) (Version, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err := errors.Join(err1, err2, err3); err != nil {
		return Version{}, false
	}
	return Version{Major: major, Minor: minor, Patch: patch}, true
}
