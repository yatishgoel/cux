package switcher

import (
	"errors"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// refusingSwapper records that it was asked and writes nothing.
type refusingSwapper struct {
	called int
	id     provider.ID
}

func (s *refusingSwapper) Provider() provider.ID {
	if s.id == "" {
		return provider.Claude
	}
	return s.id
}

func (s *refusingSwapper) Attempt(*store.State, store.Account) (store.Account, string, bool, func() bool, error) {
	s.called++
	return store.Account{}, "", false, func() bool { return false }, errors.New("refusing swapper")
}

// SWAP-SEAM-001: a transaction with no swapper installed writes nothing.
//
// This is the omission the fail-closed dispatch cannot catch. A
// transaction that fell back to Claude's credential mechanics for
// another provider would overwrite a login that is not its own — and
// unlike a wrong verifier, which is caught by evidence, a wrong WRITE
// has already happened by the time anything looks.
func TestSwitchWithNoSwapperInstalledWritesNothing(t *testing.T) {
	prev, _ := installedSwapper()
	SetSwapper(nil)
	t.Cleanup(func() { SetSwapper(prev) })

	if _, err := installedSwapper(); !errors.Is(err, errNoSwapper) {
		t.Fatalf("err = %v, want errNoSwapper", err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}

	res, err := SwitchTo("b@x.test")
	if err == nil {
		t.Fatal("switched with no swapper installed")
	}
	if !strings.Contains(err.Error(), "no credential swapper") {
		t.Errorf("err = %q, want it to say there is no swapper", err)
	}
	if res.Outcome != SwapFailed {
		t.Errorf("outcome = %v, want SwapFailed", res.Outcome)
	}
	if res.LiveStateChanged() {
		t.Error("a refused switch reported that live state changed")
	}
	// ActiveSlot must not have moved.
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if after.ActiveSlot != 1 {
		t.Errorf("ActiveSlot = %d, want it unmoved at 1", after.ActiveSlot)
	}
}

// A swapper that fails before touching live state produces a result
// naming no accounts; one that fails mid-write names both. That
// distinction is how a caller tells "nothing was disturbed" from "we
// were mid-write", and it predates the seam.
func TestAFailureBeforeTheLiveWriteNamesNoAccounts(t *testing.T) {
	prev, _ := installedSwapper()
	sw := &refusingSwapper{}
	SetSwapper(sw)
	t.Cleanup(func() { SetSwapper(prev) })

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}

	res, err := SwitchTo("b@x.test")
	if err == nil {
		t.Fatal("a refusing swapper still switched")
	}
	if sw.called != 1 {
		t.Errorf("swapper called %d times, want 1", sw.called)
	}
	if res.From != (store.Account{}) || res.To != (store.Account{}) {
		t.Errorf("a failure that never touched live state named accounts: from=%+v to=%+v", res.From, res.To)
	}
}

// SWAP-SEAM-004: the swapper and the target must name the same provider.
//
// The swapper is process-global; the verifier is chosen per account from
// the target's own provider. Nothing else composes them, so nothing else
// would notice one provider's credential mechanics running against
// another's login — which is the applicability hole VerifierFor's doc
// says it does not cover. It is covered here, and the check happens
// before anything is written.
func TestASwapperForAnotherProviderIsRefusedBeforeAnyWrite(t *testing.T) {
	prev, _ := installedSwapper()
	sw := &refusingSwapper{id: provider.Codex}
	SetSwapper(sw)
	t.Cleanup(func() { SetSwapper(prev) })

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}

	res, err := SwitchTo("b@x.test")
	if err == nil {
		t.Fatal("a swapper for another provider was allowed to write")
	}
	if !strings.Contains(err.Error(), "codex") || !strings.Contains(err.Error(), "claude") {
		t.Errorf("err = %q, want it to name both providers", err)
	}
	if sw.called != 0 {
		t.Errorf("the mismatched swapper was asked to write %d times", sw.called)
	}
	if res.LiveStateChanged() {
		t.Error("a refused switch reported that live state changed")
	}
	after, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if after.ActiveSlot != 1 {
		t.Errorf("ActiveSlot = %d, want it unmoved", after.ActiveSlot)
	}
}
