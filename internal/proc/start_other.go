//go:build !windows

package proc

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/yatishgoel/cux/internal/ptyhost"
)

// Start launches bin. With an attach host it runs on a fresh PTY slave
// (dup per launch — see ptyhost.TTYDup); otherwise it inherits the
// supervisor's stdio.
//
// The slave is the child's stdio, not its controlling terminal:
// ptyhost.SysProcAttr sets Setsid and deliberately not Setctty, because
// a session leader revokes its controlling terminal on exit and that
// EOF would kill the shared master the next relaunch needs.
func Start(bin string, argv, env []string, host *ptyhost.Host) (Child, error) {
	cmd := exec.Command(bin, argv...)
	if host != nil {
		tty, err := host.TTYDup()
		if err != nil {
			return nil, fmt.Errorf("dup pty slave: %w", err)
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr = ptyhost.SysProcAttr()
	} else {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	}
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execChild{cmd: cmd}, nil
}
