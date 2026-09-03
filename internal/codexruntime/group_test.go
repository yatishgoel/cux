//go:build darwin || linux

package codexruntime

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// startInOwnGroup starts a long-lived process that leads its own group,
// the way StartRuntime does, and returns its pid.
func startInOwnGroup(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = killProcessGroup(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	// Wait for the group to actually be set.
	for i := 0; i < 40; i++ {
		if g, err := processGroupOf(pid); err == nil && g == pid {
			return pid
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("pid %d never became its own group leader", pid)
	return 0
}

// The rule cux relies on: a process started with setProcessGroup leads
// its own group, so its pid IS the group id and a descendant inherits it.
func TestTheSpawnedProcessLeadsItsOwnGroup(t *testing.T) {
	pid := startInOwnGroup(t)
	g, err := processGroupOf(pid)
	if err != nil {
		t.Fatalf("processGroupOf: %v", err)
	}
	if g != pid {
		t.Fatalf("group is %d, want %d — the spawned process does not lead its group, "+
			"so the group id proves nothing about who started what", g, pid)
	}
}

// A forked descendant is ours. This is the case that made `cux codex
// watch` fail on every slot: `codex` on PATH is a shim that forks the
// real server, so the socket peer is a child of the process cux started.
func TestADescendantOfTheSpawnedProcessIsOurs(t *testing.T) {
	// A shell that forks a child and keeps both alive, mirroring the
	// shim/server shape exactly.
	cmd := exec.Command("sh", "-c", "sleep 60 & echo $!; wait")
	setProcessGroup(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	spawned := cmd.Process.Pid
	t.Cleanup(func() {
		_ = killProcessGroup(spawned, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	var child int
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	for _, c := range buf[:n] {
		if c >= '0' && c <= '9' {
			child = child*10 + int(c-'0')
		}
	}
	if child == 0 {
		t.Fatal("could not read the forked child's pid")
	}
	if child == spawned {
		t.Fatal("the child is the spawned process; this test proves nothing")
	}
	if !peerBelongsTo(child, spawned) {
		g, _ := processGroupOf(child)
		t.Fatalf("a forked child (pid %d, group %d) of the process cux started (%d) "+
			"was refused. This is exactly the topology `cux codex watch` hits.",
			child, g, spawned)
	}
}

// An unrelated process is refused. Dropping this is the difference
// between a broken feature and an unsafe one: attaching to an
// app-server cux did not start means driving somebody else's
// authenticated Codex.
func TestAnUnrelatedProcessIsRefused(t *testing.T) {
	ours := startInOwnGroup(t)
	theirs := startInOwnGroup(t) // its own leader, a different group

	if peerBelongsTo(theirs, ours) {
		gt, _ := processGroupOf(theirs)
		go_, _ := processGroupOf(ours)
		t.Fatalf("an unrelated process (pid %d, group %d) was accepted as belonging to "+
			"%d (group %d)", theirs, gt, ours, go_)
	}
}

// A server left behind by an earlier cux run is refused: its group is led
// by that run's pid, not this one's.
func TestAServerFromAnEarlierRunIsRefused(t *testing.T) {
	earlier := startInOwnGroup(t)
	now := startInOwnGroup(t)
	if peerBelongsTo(earlier, now) {
		t.Fatal("a process from an earlier run was accepted by a later one")
	}
	// And symmetrically, so this is not an ordering accident.
	if peerBelongsTo(now, earlier) {
		t.Fatal("a later run's process was accepted by an earlier one")
	}
}

// cux's own pid is not a runtime it started.
func TestTheCallerIsNotItsOwnRuntime(t *testing.T) {
	self := os.Getpid()
	other := startInOwnGroup(t)
	if peerBelongsTo(self, other) {
		t.Fatal("the calling process was accepted as a descendant of an unrelated pid")
	}
}

// Fail closed on nonsense rather than guessing.
func TestPeerOwnershipFailsClosedOnUnusableInput(t *testing.T) {
	live := startInOwnGroup(t)
	for _, tc := range []struct{ peer, spawned int }{
		{0, live}, {-1, live}, {live, 0}, {live, -1}, {0, 0},
		// A pid that does not exist cannot be shown to be ours.
		{99999999, live},
		// A spawned pid that does not exist cannot lead a group.
		{live, 99999999},
	} {
		if peerBelongsTo(tc.peer, tc.spawned) {
			t.Errorf("peerBelongsTo(%d, %d) accepted", tc.peer, tc.spawned)
		}
	}
}

// The exact-pid path must keep working even where process groups are
// unavailable, because that is the fallback the non-POSIX build uses.
func TestTheSpawnedProcessItselfIsAlwaysAccepted(t *testing.T) {
	pid := startInOwnGroup(t)
	if !peerBelongsTo(pid, pid) {
		t.Fatal("the spawned process was not recognised as itself")
	}
}
