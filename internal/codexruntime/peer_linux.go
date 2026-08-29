//go:build linux

package codexruntime

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// peerPID asks the kernel which process is on the other end.
//
// SO_PEERCRED on Linux, the counterpart of darwin's LOCAL_PEERPID.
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
		var cred *unix.Ucred
		cred, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if serr == nil {
			pid = int(cred.Pid)
		}
	}); err != nil {
		return 0, err
	}
	return pid, serr
}
