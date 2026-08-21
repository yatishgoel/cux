//go:build !windows

package proc

import (
	"bytes"
	"io"
	"os/exec"
	"reflect"
	"runtime"
	"sort"
	"syscall"
	"testing"
	"time"
)

func TestParsePSTable(t *testing.T) {
	out := []byte("  1     0\n  10    1\n  11    1\n  20   10\ngarbage line\n  30\n")
	got := parsePSTable(out)
	want := map[int][]int{0: {1}, 1: {10, 11}, 10: {20}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsePSTable = %v, want %v", got, want)
	}
}

func TestCollectDescendants(t *testing.T) {
	children := map[int][]int{1: {10, 11}, 10: {20}, 20: {30}, 11: {}}
	got := collectDescendants(children, 1)
	sort.Ints(got)
	want := []int{10, 11, 20, 30}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("collectDescendants = %v, want %v", got, want)
	}
	if desc := collectDescendants(children, 99); desc != nil {
		t.Errorf("unknown root should have no descendants, got %v", desc)
	}
}

// TestReapStraysKillsOrphanedGrandchildren reproduces issue #3's shape:
// a wrapper script whose children outlive it. The direct child dies
// without forwarding anything; ReapStrays must clean up the orphans.
func TestReapStraysKillsOrphanedGrandchildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ps-based reaping is a no-op on windows")
	}

	// sh spawns two background sleeps (grandchildren) and waits.
	cmd := exec.Command("sh", "-c", "sleep 300 & sleep 300 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	// Let the shell fork its children, then snapshot the tree.
	var strays []int
	for i := 0; i < 50; i++ {
		strays = Descendants(cmd.Process.Pid)
		if len(strays) >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(strays) < 2 {
		t.Fatalf("expected at least 2 descendants, got %v", strays)
	}

	// Kill the direct child the hard way — nothing is forwarded, the
	// sleeps become orphans still holding their file descriptors.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = cmd.Process.Wait()

	ReapStrays(strays, io.Discard)

	for _, pid := range strays {
		if processAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL) // don't leak on failure
			t.Errorf("pid %d survived ReapStrays", pid)
		}
	}
}

// TestReapStraysAnnouncesWhatItReaped pins the notice ReapStrays prints,
// and the two silences around it.
//
// The notice is the only user-facing string this package has, it appears
// exactly once in the repo, and nothing else asserts on it — so a global
// rename or a well-meant reword lands in a user's terminal on the swap
// path with no test objecting. The literal is checked in full,
// deliberately.
func TestReapStraysAnnouncesWhatItReaped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no sleep(1) to make a stray out of")
	}

	// Nothing was snapshotted: ReapStrays does not even look.
	var quiet bytes.Buffer
	ReapStrays(nil, &quiet)
	if quiet.Len() != 0 {
		t.Errorf("ReapStrays(nil) wrote %q, want nothing", quiet.String())
	}

	// The common case — everything snapshotted has already exited, the
	// agent cleaned up after itself. Still silent: the user hears about
	// strays only when there were strays. Nothing else covers this
	// branch, and it is the one that runs on every ordinary swap.
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	var tidy bytes.Buffer
	ReapStrays([]int{dead.Process.Pid}, &tidy)
	if tidy.Len() != 0 {
		t.Errorf("ReapStrays over an exited pid wrote %q, want nothing", tidy.String())
	}

	// A real survivor. Wait concurrently so the SIGTERM is reaped as it
	// lands: left as a zombie, kill(pid, 0) keeps reporting it alive and
	// the ladder burns its full grace period before SIGKILLing a corpse
	// — which would make this string assertion quietly exercise the
	// timeout path and cost the package two and a half seconds.
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { defer close(reaped); _ = cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Kill()
		<-reaped
	}()

	var buf bytes.Buffer
	ReapStrays([]int{cmd.Process.Pid}, &buf)

	want := "cux: reaping 1 stray child process(es) left behind by the previous claude\n"
	if buf.String() != want {
		t.Errorf("notice = %q, want %q", buf.String(), want)
	}
}
