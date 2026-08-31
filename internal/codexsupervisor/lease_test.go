package codexsupervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One authenticated runtime per slot home.
func TestASecondLeaseOnOneHomeIsRefused(t *testing.T) {
	isolate(t)
	home := t.TempDir()

	first, err := AcquireLease(1, home)
	if err != nil {
		t.Fatalf("first lease: %v", err)
	}
	defer first.Release()

	if _, err := AcquireLease(1, home); !errors.Is(err, ErrSlotBusy) {
		t.Fatalf("second lease = %v, want ErrSlotBusy", err)
	}

	// And it is available again once released.
	first.Release()
	second, err := AcquireLease(1, home)
	if err != nil {
		t.Fatalf("lease after release: %v", err)
	}
	second.Release()
}

// The lease is keyed on the HOME, not the slot number.
//
// Two slot records pointing at one directory -- which the store forbids
// and a hand-edited accounts.json produces -- must not yield two
// leases. The thing being protected is the directory.
func TestTheLeaseIsKeyedOnTheHomeNotTheSlot(t *testing.T) {
	isolate(t)
	home := t.TempDir()

	a, err := AcquireLease(1, home)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()

	// A different slot number, the same directory.
	if _, err := AcquireLease(2, home); !errors.Is(err, ErrSlotBusy) {
		t.Errorf("two slot numbers leased one home: %v", err)
	}
	// And the same directory reached by a different path.
	viaDot := filepath.Join(home, ".")
	if _, err := AcquireLease(3, viaDot); !errors.Is(err, ErrSlotBusy) {
		t.Errorf("one home under two spellings yielded two leases: %v", err)
	}
	// A genuinely different home is fine.
	other, err := AcquireLease(4, t.TempDir())
	if err != nil {
		t.Errorf("a different home was refused: %v", err)
	} else {
		other.Release()
	}
}

// The lease holds ACROSS PROCESSES, which is the only kind that
// matters: two goroutines are one process's problem, two cux
// invocations are the user's.
//
// The child is this test binary re-executed. An external program
// cannot import an internal package, and building one inside the
// module for a test is more machinery than the question deserves.
func TestTheLeaseHoldsAcrossProcesses(t *testing.T) {
	root := isolate(t)
	home := t.TempDir()

	held, err := AcquireLease(1, home)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	out, err := runLeaseChild(t, root, home, "try")
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "BUSY") {
		t.Fatalf("a second PROCESS took the lease: %q", out)
	}
}

// A crashed holder does not lock a slot out for ever.
//
// The lock is an OS advisory file lock, released by the kernel when the
// process dies however it dies. Asserted because the alternative -- a
// lease file with a timestamp somebody has to reap -- is how a slot
// becomes permanently unusable after one crash.
func TestACrashedHolderDoesNotLockTheSlotOut(t *testing.T) {
	root := isolate(t)
	home := t.TempDir()

	out, err := runLeaseChild(t, root, home, "hold-and-die")
	if err != nil {
		t.Fatalf("child failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "HELD") {
		t.Fatalf("the child never took the lease: %q", out)
	}

	// The holder is gone without releasing. The slot must be usable.
	after, err := AcquireLease(1, home)
	if err != nil {
		t.Fatalf("a crashed holder left the slot locked out: %v", err)
	}
	after.Release()
}

// runLeaseChild re-executes this test binary as a lease client.
func runLeaseChild(t *testing.T, root, home, mode string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=TestLeaseChildProcess", "-test.v=false")
	cmd.Env = append(os.Environ(),
		"CUX_LEASE_CHILD="+mode,
		"CUX_LEASE_HOME="+home,
		"HOME="+root, "USERPROFILE="+root,
		"XDG_DATA_HOME="+filepath.Join(root, ".local", "share"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestLeaseChildProcess is not a test. It is the child the two tests
// above re-execute, and it does nothing unless asked.
func TestLeaseChildProcess(t *testing.T) {
	mode := os.Getenv("CUX_LEASE_CHILD")
	if mode == "" {
		t.Skip("not the child")
	}
	home := os.Getenv("CUX_LEASE_HOME")
	l, err := AcquireLease(1, home)
	switch {
	case errors.Is(err, ErrSlotBusy):
		fmt.Println("BUSY")
		return
	case err != nil:
		fmt.Println("ERR:", err)
		return
	}
	fmt.Println("HELD")
	if mode == "hold-and-die" {
		// Exits WITHOUT releasing, which is the point.
		os.Exit(0)
	}
	l.Release()
}

// Start takes the lease, and refuses when it cannot.
//
// Tested without a Codex binary because the lease is acquired BEFORE
// the binary is resolved -- a busy slot must be reported as busy, not
// as a missing executable. Sabotage found nothing covering this: the
// lease existed, was tested on its own, and the supervisor could have
// stopped using it without any test noticing.
func TestStartRefusesWhenTheSlotIsAlreadyLeased(t *testing.T) {
	isolate(t)
	sl := addSlot(t, 1, activeCustody())
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}

	held, err := AcquireLease(1, home)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = Start(ctx, Options{Slot: 1, Exe: "/nonexistent-binary"})
	if !errors.Is(err, ErrSlotBusy) {
		t.Fatalf("Start on a leased slot = %v, want ErrSlotBusy", err)
	}

	// And once the lease is free, Start gets past it -- reaching the
	// binary, which is the next thing. The paired half: "it refuses"
	// alone would be true of a Start that never takes a lease at all
	// and always fails.
	held.Release()
	_, err = Start(ctx, Options{Slot: 1, Exe: "/nonexistent-binary"})
	if errors.Is(err, ErrSlotBusy) {
		t.Fatalf("Start still reported the slot busy after the lease was released: %v", err)
	}
	if err == nil {
		t.Fatal("Start succeeded with a nonexistent binary")
	}
}
