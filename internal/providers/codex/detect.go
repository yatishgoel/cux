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
	"unicode"
	"unicode/utf8"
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
//
// A var, not a const, so a test measuring something OTHER than time can
// take this out of its way. TestOutputIsBounded is about whether a
// chatty child's output is capped, and against a 5s deadline it was also
// measuring whether the machine was busy: it failed on main at 6.22s
// during a full parallel suite run while passing in 1.09s isolated.
//
// #99 reduced that fixture from 5MB to 512KB and made the failure rarer
// rather than impossible — the flood is 0.07s of work, so the delay was
// never the data, it was scheduling. Shrinking the input could not fix a
// test whose bound is wall-clock.
//
// Two other timing values in this package became vars for the same
// reason under review, tornReadBackoff and usageTimeout. Nothing outside
// this package's own tests writes it.
var probeTimeout = 5 * time.Second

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

// codexRE finds the product name, so a line carrying two versions can be
// disambiguated by which one follows it.
var codexRE = regexp.MustCompile(`(?i)codex`)

// Detect probes for a Codex installation.
//
// Read-only by construction: the only thing it runs is `--version`,
// with no config override, no subcommand, and no argument that could
// reach a mutating path. Verified against 0.146.0 with auth.json and
// config.toml hashed either side — byte-identical.
func Detect(ctx context.Context) Installation {
	path, err := resolve()
	switch {
	case errors.Is(err, errNotInstalled):
		// Not found is an answer, not a failure.
		return Installation{}
	case err != nil:
		// A misconfigured override is NOT absence. Reporting it as
		// "no Codex installed" tells a user who typo'd CUX_CODEX_BIN
		// that they have no Codex, which sends them at the wrong
		// problem — and it contradicts the reason resolve refuses to
		// fall back to PATH in the first place.
		return Installation{Err: err}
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
// errNotInstalled distinguishes "there is no Codex here" from "the
// Codex you pointed me at is unusable". Both stop the probe; only one is
// something the user can fix, and only one should be reported.
var errNotInstalled = errors.New("codex: not installed")

func resolve() (string, error) {
	override := os.Getenv(EnvBin)
	if override == "" {
		path, err := exec.LookPath("codex")
		if err != nil {
			return "", errNotInstalled
		}
		return path, nil
	}

	// An override names a file directly; PATH lookup would ignore an
	// absolute path that is not executable and report "not found",
	// which hides the real problem.
	fi, err := os.Stat(override)
	switch {
	case err != nil:
		return "", fmt.Errorf("codex: %s names %s, which cannot be read", EnvBin, override)
	case fi.IsDir():
		return "", fmt.Errorf("codex: %s names %s, which is a directory", EnvBin, override)
	case fi.Mode()&0o111 == 0:
		// The message used to say "is not an executable file" while
		// never checking. cux would then report Found with a Path
		// naming, say, a password file, and the failure surfaced as a
		// permission error from exec.
		return "", fmt.Errorf("codex: %s names %s, which is not executable", EnvBin, override)
	}

	// The same loop guard Claude's runtime has. Launching cux as the
	// agent forks a wrapper that wraps a wrapper; there is no caller
	// today that could reach it, and the asymmetry with CUX_CLAUDE_BIN
	// would read as an oversight rather than a decision.
	self, _ := os.Executable()
	if (self != "" && override == self) || strings.HasSuffix(override, "/cux") {
		return "", fmt.Errorf("codex: refusing to probe cux as the codex binary (loop)")
	}
	return override, nil
}

// run executes one bounded probe and returns its stdout.
//
// No shell. The arguments are compile-time constants in this package and
// nothing a user supplies reaches them, but going through a shell would
// make that a property of the callers rather than of this function.
// allowedProbes is every argv this package may hand to a Codex binary.
//
// A whitelist, because the alternative was shown not to work. The rule
// "only read-only subcommands" lived in a comment and in a test that
// inspected the argv CONSTANT — and review demonstrated that inserting
// one line calling run(ctx, path, "features", "enable", ...) left the
// entire suite green while every capability probe wrote the user's
// config.toml. A rule enforced only where somebody remembers to look is
// not enforced.
//
// The neighbourhood is genuinely hostile: `codex features enable` and
// `codex features disable` write config.toml, `--config`/-c overrides
// any setting, and `--enable`/`--disable` exist as options on `list`
// itself. Every one of them is one token away from an argv that is
// already correct.
//
// Adding an entry is deliberate and reviewable, which is the point.
var allowedProbes = map[string]bool{
	"--version":     true,
	"features list": true,
}

// run executes one whitelisted probe and returns its stdout.
func run(parent context.Context, path string, args ...string) (string, error) {
	// Before the timeout, before the pipes, before anything: an argv
	// nobody has vouched for does not reach exec.
	if !allowedProbes[strings.Join(args, " ")] {
		return "", fmt.Errorf("codex: refusing to run %q — not a probe cux has established is read-only",
			firstLine(strings.Join(args, " ")))
	}

	ctx, cancel := context.WithTimeout(parent, probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...)
	// Explicitly no stdin: a probe that blocks waiting for input would
	// hold its slot until the timeout, and there is nothing to type at
	// `--version`.
	cmd.Stdin = nil
	// A probe asks what the binary IS, never what it can do on the
	// user's behalf, so it has no business holding credentials. Review
	// found the test that claimed this asserting a property nothing
	// implemented — it passed only because the developer's shell did not
	// export the variable, and failed the moment it did.
	cmd.Env = withoutCredentials(os.Environ())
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
	if err != nil && ctx.Err() != nil {
		// Only when the run actually failed. Checked unconditionally,
		// this reported a probe that succeeded microseconds before the
		// deadline as a timeout.
		//
		// And it names which deadline: the caller's cancellation is not
		// this package's timeout, and saying "did not answer within 5s"
		// when the caller allowed 200ms is a lie about what happened.
		if errors.Is(parent.Err(), context.Canceled) || errors.Is(parent.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("codex: probing %s was cancelled by the caller", path)
		}
		return "", fmt.Errorf("codex: %s did not answer within %s", path, probeTimeout)
	}
	if err != nil {
		// Some tools print their version to stderr. Report both, but
		// keep the message short — the first line of each is what
		// diagnoses this.
		return "", fmt.Errorf("codex: probing %s failed: %w%s", path, err, tail(firstLine(stderr.String())))
	}
	// Trimmed before the test: a lone newline on stdout is not an
	// answer, and treating it as one swallowed the version a binary had
	// printed to stderr.
	if s := stdout.String(); strings.TrimSpace(s) != "" {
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

// maxReportedLine is how much of a child's output may reach a struct
// field or an error message.
//
// A version is a dozen characters. Everything past this is a binary
// answering a question nobody asked, and it ends up in `cux status`
// output and in error text — so it is cut here rather than at the 64 KB
// read cap.
const maxReportedLine = 256

// firstLine is the first line of a child's output, capped and stripped
// of anything that could rearrange a terminal.
//
// Sanitising is not fastidiousness. This string reaches user-facing
// error text and any status surface that prints an Installation, and it
// comes from a binary cux did not write. ANSI escapes, carriage
// returns and control bytes in that position are terminal injection —
// a hostile or merely broken `codex` could repaint the caller's screen.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) > maxReportedLine {
		s = s[:maxReportedLine]
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == utf8.RuneError:
			return -1 // invalid UTF-8, dropped rather than rendered
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

func tail(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func parseVersion(s string) (Version, bool) {
	locs := versionRE.FindAllStringSubmatchIndex(s, -1)
	switch {
	case len(locs) == 0:
		return Version{}, false
	case len(locs) > 1:
		// Two versions on one line — a wrapper printing its own runtime
		// alongside Codex's, say. Taking the first is how cux would
		// report node's version as Codex's, indistinguishably from a
		// correct answer. Prefer the one that follows the product name;
		// if nothing does, the line is ambiguous and cux says it could
		// not parse rather than guessing.
		if i := codexRE.FindStringIndex(s); i != nil {
			for _, loc := range locs {
				if loc[0] > i[1] {
					return version(s, loc)
				}
			}
		}
		return Version{}, false
	}
	return version(s, locs[0])
}

// version builds a Version from one regex match, refusing a prerelease.
func version(s string, loc []int) (Version, bool) {
	// A prerelease is not the release. 0.147.0-alpha.1 parsed as
	// {0,147,0} satisfies AtLeast(0.147.0), so a future gate would
	// accept an alpha that lacks the very feature it is gating on.
	if end := loc[1]; end < len(s) && (s[end] == '-' || s[end] == '+') {
		return Version{}, false
	}
	m := []string{"", s[loc[2]:loc[3]], s[loc[4]:loc[5]], s[loc[6]:loc[7]]}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err := errors.Join(err1, err2, err3); err != nil {
		return Version{}, false
	}
	return Version{Major: major, Minor: minor, Patch: patch}, true
}

// credentialEnv names the variables a Codex probe must not inherit.
//
// Not a security boundary — anything the child can read, it can read
// from disk. It is about intent: a probe that authenticates is a probe
// that can be billed, rate-limited, or logged as the user, and none of
// those belong in "which version is this".
var credentialEnv = []string{
	"CODEX_API_KEY",
	"OPENAI_API_KEY",
	"OPENAI_API_BASE",
	"AZURE_OPENAI_API_KEY",
}

func withoutCredentials(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, banned := range credentialEnv {
			if name == banned {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

// ResolveBinary is what cux would execute, for callers outside this
// package.
//
// Exported for Phase 9's activation, which runs the official `codex
// login` rather than implementing OAuth. It is deliberately the SAME
// resolution the read-only probes use: a login that ran a different
// binary from the one cux reports on would be activating a slot with
// somebody else's Codex.
func ResolveBinary() (string, error) { return resolve() }
