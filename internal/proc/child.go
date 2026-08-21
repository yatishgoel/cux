package proc

import (
	"os"
	"os/exec"
	"sync/atomic"
)

// Child is the running agent process as the supervisor needs to drive
// it. It exists so the Windows ConPTY path — which can't go through
// os/exec — can plug in beside the Unix os/exec path without the
// swap/poll/wait logic knowing which one it's talking to.
type Child interface {
	// Pid is the OS process id (0 before start / after reap).
	Pid() int
	// Signal asks the process to exit (os.Interrupt for a graceful stop).
	Signal(os.Signal) error
	// Kill force-terminates the process.
	Kill() error
	// Exited reports whether the process has been reaped (Wait returned).
	Exited() bool
	// Wait blocks until the process exits and returns its wait error
	// (an *exec.ExitError for a non-zero exit).
	Wait() error
}

// execChild is the Unix (and non-attach) child: a plain os/exec process.
//
// exited is recorded separately rather than read off cmd.ProcessState.
// Exited and Wait are called from different goroutines by design — the
// supervisor waits while the stop ladder polls — and ProcessState is
// written by Wait, so reading it from the poller is a data race. The
// ConPTY child has always kept its own flag for this; this one had not.
type execChild struct {
	cmd    *exec.Cmd
	exited atomic.Bool
}

func (c *execChild) Pid() int {
	if c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

func (c *execChild) Signal(s os.Signal) error {
	if c.cmd.Process == nil {
		return nil
	}
	return c.cmd.Process.Signal(s)
}

func (c *execChild) Kill() error {
	if c.cmd.Process == nil {
		return nil
	}
	return c.cmd.Process.Kill()
}

func (c *execChild) Exited() bool { return c.exited.Load() }

func (c *execChild) Wait() error {
	err := c.cmd.Wait()
	c.exited.Store(true)
	return err
}
