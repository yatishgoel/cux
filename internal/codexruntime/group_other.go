//go:build !darwin && !linux

package codexruntime

import (
	"errors"
	"os/exec"
	"syscall"
)

// Process groups are a POSIX concept. On other platforms cux cannot show
// that a peer belongs to the process it started, so it does not claim to:
// processGroupOf fails, and the caller falls back to requiring the peer to
// be exactly the spawned process. That is the pre-V1 behaviour, which is
// strict rather than permissive — the safe direction to be wrong in.
func setProcessGroup(cmd *exec.Cmd) {}

func processGroupOf(pid int) (int, error) {
	return 0, errors.New("process groups are not available on this platform")
}

func killProcessGroup(pid int, sig syscall.Signal) error {
	return errors.New("process groups are not available on this platform")
}
