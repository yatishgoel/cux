package claude

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/proc"
	"github.com/yatishgoel/cux/internal/ptyhost"
)

const (
	// EnvBin overrides the binary cux launches. Long-standing user-facing
	// surface; the name is a compatibility contract.
	EnvBin = "CUX_CLAUDE_BIN"

	// stopGrace is how long Claude gets to flush and exit after the
	// interrupt before it is terminated.
	stopGrace = 5 * time.Second
	stopPoll  = 100 * time.Millisecond
)

// Runtime launches Claude Code. It satisfies the supervisor's runtime
// seam without naming it: the interface lives at the consumer, and
// importing it from here would be the cycle the seam exists to avoid.
type Runtime struct {
	bin string
}

// NewRuntime resolves the Claude binary and returns a runtime that
// launches it.
//
// selfPath is how cux was invoked. It is passed in rather than read from
// os.Args here because the guard is about cux's identity, not Claude's,
// and a runtime that reached for global state would be untestable.
func NewRuntime(selfPath string) (*Runtime, error) {
	bin := os.Getenv(EnvBin)
	if bin == "" {
		resolved, err := exec.LookPath("claude")
		if err != nil {
			return nil, errors.New("`claude` not found on PATH — install Claude Code first, or set CUX_CLAUDE_BIN")
		}
		bin = resolved
	}
	// Launching cux as the claude binary forks a wrapper that wraps a
	// wrapper. The suffix check catches the common shape (a shim named
	// cux earlier on PATH); the argv[0] check catches the exact one.
	if bin == selfPath || strings.HasSuffix(bin, "/cux") {
		return nil, errors.New("refusing to launch cux as the claude binary (loop)")
	}
	return &Runtime{bin: bin}, nil
}

// Bin is the resolved binary. Exported for the supervisor's narration
// and for tests; nothing outside this package constructs a launch from
// it.
func (r *Runtime) Bin() string { return r.bin }

// Start begins one attempt.
//
// env is the environment the supervisor computed, including cux's own
// CUX_WRAPPED / CUX_WRAPPER_PID contract. Claude adds nothing to it
// today; the parameter is the supervisor's, not this package's, to fill.
func (r *Runtime) Start(argv, env []string, host *ptyhost.Host) (*Session, error) {
	ch, err := proc.Start(r.bin, argv, env, host)
	if err != nil {
		return nil, fmt.Errorf("start claude: %w", err)
	}
	// The child runs without a controlling terminal, so a PTY size change
	// does not raise SIGWINCH on its own — tell the host which process to
	// nudge. Cleared by Close.
	if host != nil {
		host.SetChildPID(ch.Pid())
	}
	return &Session{ch: ch, host: host}, nil
}

// Session is one running Claude attempt.
//
// It is a struct rather than a bare proc.Child because "the attempt has
// finished" and "one OS process exited" are the same thing for Claude
// and not for every provider. Nothing above this package may assume they
// are the same.
type Session struct {
	ch   proc.Child
	host *ptyhost.Host
}

// Wait blocks until the attempt has finished and returns the exit code
// the supervisor should propagate.
//
// A non-zero exit is not an error: claude exits non-zero for ordinary
// reasons the supervisor handles (a rate limit, a failed turn). Only a
// wait that failed for some other reason returns one.
func (s *Session) Wait() (int, error) {
	err := s.ch.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 1, err
}

// Stop asks the attempt to shut down: the OS-appropriate "interrupt"
// first (what Ctrl-C would do), a brief wait for claude to flush and
// exit on its own, then a hard terminate if it is still alive.
//
// Threshold swaps wait for a Stop signal before calling this, so the
// transcript is usually flushed. Rate-limit and manual /switch paths may
// interrupt mid-turn; the supervisor waits for the transcript file to
// settle before relaunching.
func (s *Session) Stop(w io.Writer) {
	pid := s.ch.Pid()
	if pid == 0 {
		return
	}
	// Snapshot the descendant tree before signalling: the binary may be
	// a wrapper script chaining other tools (cux → headroom → claude,
	// issue #3). The interrupt below reaches only the direct child, and
	// a dying shell does not forward it — grandchildren would survive,
	// stay attached to the terminal, and fight the relaunched claude for
	// stdin.
	strays := proc.Descendants(pid)
	_ = s.ch.Signal(os.Interrupt)

	deadline := time.NewTimer(stopGrace)
	defer deadline.Stop()
	tick := time.NewTicker(stopPoll)
	defer tick.Stop()

	for {
		select {
		case <-deadline.C:
			fmt.Fprintln(w, "cux: claude did not exit cleanly, terminating…")
			_ = s.ch.Kill()
			proc.ReapStrays(strays, w)
			return
		case <-tick.C:
			if s.ch.Exited() {
				proc.ReapStrays(strays, w)
				return
			}
		}
	}
}

// Close releases what the attempt bound outside itself. It does not stop
// anything: by the time the supervisor calls it the attempt has already
// finished, and the only binding left is the host's resize target.
func (s *Session) Close() {
	if s.host != nil {
		s.host.SetChildPID(0)
	}
}
