package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/yatishgoel/cux/internal/paths"
)

// Tests for the locked read-modify-write seam.
//
// Phase 1 recorded the unlocked mutation in wrapper.setManualSwitchState
// as DOCUMENTED_ONLY: reproducing a lost update needed two writers racing
// between Load and Save, with no injection point and no way to test it
// without a sleep. store.Mutate is that injection point.

func isolateStore(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(paths.StateFile()), 0o700); err != nil {
		t.Fatal(err)
	}
}

func seedState(t *testing.T, slots ...int) {
	t.Helper()
	st := &State{Version: stateVersion, Accounts: map[int]Account{}}
	for _, n := range slots {
		st.Accounts[n] = Account{Slot: n, Email: emailFor(n)}
		st.Sequence = append(st.Sequence, n)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
}

func emailFor(n int) string {
	return string(rune('a'+n-1)) + "@example.com"
}

// STATE-001: Mutate performs a load-modify-save and persists the result.
func TestMutatePersistsTheChange(t *testing.T) {
	isolateStore(t)
	seedState(t, 1, 2)

	if err := Mutate(func(st *State) error {
		st.ManualSwitchEmail = "a@example.com"
		st.ActiveSlot = 2
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ManualSwitchEmail != "a@example.com" {
		t.Errorf("ManualSwitchEmail = %q, want a@example.com", got.ManualSwitchEmail)
	}
	if got.ActiveSlot != 2 {
		t.Errorf("ActiveSlot = %d, want 2", got.ActiveSlot)
	}
}

// STATE-002: an error from fn aborts the write. State on disk is
// untouched, so a mutation that decides against itself cannot corrupt.
func TestMutateDoesNotSaveWhenFnFails(t *testing.T) {
	isolateStore(t)
	seedState(t, 1)

	sentinel := os.ErrInvalid
	if err := Mutate(func(st *State) error {
		st.ManualSwitchEmail = "should-not-persist@example.com"
		return sentinel
	}); err != sentinel {
		t.Fatalf("Mutate returned %v, want the sentinel", err)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ManualSwitchEmail != "" {
		t.Errorf("a failed mutation persisted %q", got.ManualSwitchEmail)
	}
}

// STATE-003: concurrent mutations do not lose updates.
//
// This is the defect itself, made deterministic. Each goroutine adds a
// distinct account. With an unlocked load-modify-save, writers that
// interleave between Load and Save overwrite each other and accounts go
// missing. Under Mutate every write must survive.
//
// No sleeps: the assertion is on the final state, and the race is created
// by starting all writers from one barrier.
func TestConcurrentMutationsDoNotLoseUpdates(t *testing.T) {
	isolateStore(t)
	seedState(t)

	const writers = 12

	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	done.Add(writers)

	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		go func(n int) {
			defer done.Done()
			start.Wait() // release everyone at once
			errs[n] = Mutate(func(st *State) error {
				slot := n + 1
				st.Accounts[slot] = Account{Slot: slot, Email: emailFor(slot)}
				st.Sequence = append(st.Sequence, slot)
				return nil
			})
		}(i)
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Accounts) != writers {
		t.Fatalf("state has %d accounts after %d concurrent mutations, want %d — updates were lost",
			len(got.Accounts), writers, writers)
	}
	for i := 1; i <= writers; i++ {
		if _, ok := got.Accounts[i]; !ok {
			t.Errorf("slot %d is missing; its write was lost", i)
		}
	}
	if len(got.Sequence) != writers {
		t.Errorf("Sequence has %d entries, want %d", len(got.Sequence), writers)
	}
}

// STATE-004: a mutation racing a full read-modify-write cycle that also
// holds the lock — the concrete shape of the original defect, where
// setManualSwitchState raced switcher.SwitchTo.
//
// One set of writers changes ManualSwitchEmail; the other changes
// ActiveSlot and adds an account. Neither may clobber the other.
func TestMutateSerializesAgainstOtherMutators(t *testing.T) {
	isolateStore(t)
	seedState(t, 1)

	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	done.Add(2)

	go func() {
		defer done.Done()
		start.Wait()
		for i := 0; i < 25; i++ {
			_ = Mutate(func(st *State) error {
				st.ManualSwitchEmail = "guard@example.com"
				return nil
			})
		}
	}()
	go func() {
		defer done.Done()
		start.Wait()
		for i := 0; i < 25; i++ {
			_ = Mutate(func(st *State) error {
				st.ActiveSlot = 2
				st.Accounts[2] = Account{Slot: 2, Email: "b@example.com"}
				return nil
			})
		}
	}()
	start.Done()
	done.Wait()

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ManualSwitchEmail != "guard@example.com" {
		t.Errorf("ManualSwitchEmail = %q; the guard write was lost", got.ManualSwitchEmail)
	}
	if got.ActiveSlot != 2 {
		t.Errorf("ActiveSlot = %d; the switch write was lost", got.ActiveSlot)
	}
	if _, ok := got.Accounts[2]; !ok {
		t.Error("slot 2 is missing; the account write was lost")
	}
}
