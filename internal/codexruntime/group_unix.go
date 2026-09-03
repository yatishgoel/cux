//go:build darwin || linux

package codexruntime

import (
	"os/exec"
	"syscall"
)

// Process-group ownership: how cux knows an app-server is its own.
//
// # Why the PID alone was wrong
//
// cux starts `codex app-server --listen unix://...` and then asks the
// socket who is on the other end. Until V1 closure it required that peer
// to BE the process it started. On this machine that is never true:
//
//	34305  cux
//	 └ 34309  node .../bin/codex        <- the process cux started
//	    └ 34316  .../node-versions/...  <- the process holding the socket
//
// The `codex` on PATH is a Node shim, and it forks the real server. Both
// processes are alive at once, so this is a fork rather than an exec, and
// the peer PID is a child's. `cux codex watch` therefore failed every
// time, on every slot, with "it belongs to pid 34316, not 34309".
//
// # Why not simply drop the check
//
// The check exists because attaching to an app-server cux did not start
// means driving somebody else's authenticated Codex. That is the whole
// point of per-slot custody. Removing it to make watch work would trade a
// broken feature for an unsafe one.
//
// # The rule
//
// cux makes the process it starts a process-group LEADER, so the group id
// equals that process's pid. A forked descendant inherits the group and
// keeps it across exec. So:
//
//	peer is ours  <=>  peer == spawned  OR  getpgid(peer) == spawned
//
// This is OS evidence, not timing. An unrelated app-server is in whatever
// group its own starter made; a server left by a previous cux run is in a
// group led by a pid that is not this spawned pid. Both are refused.
//
// A descendant that calls setsid or setpgid for itself leaves the group
// and is refused — correctly, since cux can no longer show it is ours.

// setProcessGroup makes the spawned process a group leader.
func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// processGroupOf returns the process group id of pid.
func processGroupOf(pid int) (int, error) { return syscall.Getpgid(pid) }

// killProcessGroup signals the whole group led by pid.
//
// Without this a forked app-server outlives the shim cux was waiting on,
// and the next run finds an occupied socket path it must refuse.
func killProcessGroup(pid int, sig syscall.Signal) error {
	return syscall.Kill(-pid, sig)
}
