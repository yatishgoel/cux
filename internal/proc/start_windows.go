//go:build windows

package proc

import (
	"os"
	"os/exec"

	"github.com/yatishgoel/cux/internal/ptyhost"
)

// Start launches bin on Windows. With an attach host it runs on the
// host's ConPTY (os/exec can't attach one, so the host owns the spawn);
// otherwise it inherits the supervisor's stdio.
func Start(bin string, argv, env []string, host *ptyhost.Host) (Child, error) {
	if host != nil {
		return host.StartAttached(bin, argv, env)
	}
	cmd := exec.Command(bin, argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execChild{cmd: cmd}, nil
}
