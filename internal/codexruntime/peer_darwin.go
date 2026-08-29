//go:build darwin

package codexruntime

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// peerPID asks the kernel which process is on the other end.
//
// LOCAL_PEERPID on darwin. This is the only answer that cannot be
// spoofed by whoever won a race to bind the socket, which is why the
// check exists at all.
func peerPID(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var serr error
	if err := raw.Control(func(fd uintptr) {
		pid, serr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, err
	}
	return pid, serr
}
