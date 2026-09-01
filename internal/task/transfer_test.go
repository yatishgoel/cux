package task

import (
	"errors"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// §54: inject failure at every step, and check the two invariants.
//
//	never ZERO authoritative owners during a committed transfer
//	never TWO authoritative owners after one
func TestATransferNeverLeavesZeroOrTwoOwners(t *testing.T) {
	isolate(t)
	claude := sess(provider.Claude, "c1")
	codex := Owner{Session: sess(provider.Codex, "x1")}

	// Every way the transfer can be refused. After each, exactly one
	// session must own the task, and it must be the source.
	for _, tc := range []struct {
		name string
		call func(s *Store, id string, version int) error
	}{
		{"the destination has no session", func(s *Store, id string, v int) error {
			return second(s.Transfer(id, v, claude, Owner{}, work.Handoff, ""))
		}},
		{"the source does not own it", func(s *Store, id string, v int) error {
			return second(s.Transfer(id, v, sess(provider.Claude, "somebody-else"), codex, work.Handoff, ""))
		}},
		{"the version is stale", func(s *Store, id string, v int) error {
			return second(s.Transfer(id, v-1, claude, codex, work.Handoff, ""))
		}},
		{"the transition kind is unstated", func(s *Store, id string, v int) error {
			return second(s.Transfer(id, v, claude, codex, work.KindUnknown, ""))
		}},
		{"the destination is the source", func(s *Store, id string, v int) error {
			return second(s.Transfer(id, v, claude, Owner{Session: claude}, work.Handoff, ""))
		}},
		{"the task is already finished", func(s *Store, id string, v int) error {
			if _, err := s.Finish(id, v, claude, true, Result{}); err != nil {
				return err
			}
			cur, _ := s.Get(id)
			return second(s.Transfer(id, cur.Version, claude, codex, work.Handoff, ""))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t, projA)
			created := mustCreate(t, s, "task")
			held, err := s.Claim(created.ID, created.Version, Owner{Session: claude})
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.call(s, created.ID, held.Version); err == nil {
				t.Fatal("the transfer was accepted when it should have been refused")
			}
			after, err := s.Get(created.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !after.Owner.Held() {
				t.Fatal("ZERO owners after a refused transfer: the task is now free " +
					"and a session is still working on it")
			}
			if after.Owner.Session != claude {
				t.Fatalf("the task moved to %v despite the transfer failing", after.Owner.Session)
			}
		})
	}
}

func TestACommittedTransferHasExactlyOneOwner(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	claude := sess(provider.Claude, "c1")
	codex := Owner{Session: sess(provider.Codex, "x1"),
		Account: provider.AccountRef{Provider: provider.Codex, AccountID: "acct-2"}}

	held, _ := s.Claim(created.ID, created.Version, Owner{Session: claude})
	if _, err := s.PrepareHandoff(created.ID, claude, "quota"); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.Get(created.ID)
	got, err := s.Transfer(created.ID, cur.Version, claude, codex, work.Handoff, "env-abc")
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	_ = held

	if got.Owner.Session != codex.Session {
		t.Errorf("owner = %v, want the destination", got.Owner.Session)
	}
	// The source cannot act any more. Two authoritative owners would
	// show up here as the old one still being able to finish the task.
	if _, err := s.Finish(created.ID, got.Version, claude, true, Result{}); !errors.Is(err, ErrOwned) {
		t.Errorf("the previous owner can still finish the task: %v", err)
	}

	// The lineage says handoff, and handoff is not continuity.
	if len(got.Lineage) != 1 {
		t.Fatalf("%d transitions recorded", len(got.Lineage))
	}
	tr := got.Lineage[0]
	if tr.Kind.ContinuesNativeSession() {
		t.Error("a cross-provider transfer was recorded as continuing the native session")
	}
	if tr.From != claude || tr.To != codex.Session || tr.EnvelopeID != "env-abc" {
		t.Errorf("transition = %+v", tr)
	}
	// And the attempt is in the audit trail even though it succeeded.
	var prepared, transferred bool
	for _, e := range got.Events {
		if e.Kind == EventHandoffPrepared {
			prepared = true
		}
		if e.Kind == EventTransferred {
			transferred = true
		}
	}
	if !prepared || !transferred {
		t.Errorf("audit trail is missing steps: %+v", got.Events)
	}
}

// §18: Codex across accounts is a handoff, because #19 is UNRUN.
func TestTransferKindNeverClaimsUnprovenContinuity(t *testing.T) {
	acctA := provider.AccountRef{Provider: provider.Codex, AccountID: "a"}
	acctB := provider.AccountRef{Provider: provider.Codex, AccountID: "b"}
	clA := provider.AccountRef{Provider: provider.Claude, AccountID: "a"}
	clB := provider.AccountRef{Provider: provider.Claude, AccountID: "b"}

	for _, tc := range []struct {
		name             string
		from, to         provider.SessionRef
		fromAcct, toAcct provider.AccountRef
		want             work.Kind
	}{
		{"codex to codex across accounts", sess(provider.Codex, "x1"), sess(provider.Codex, "x2"), acctA, acctB, work.Handoff},
		{"claude to codex", sess(provider.Claude, "c1"), sess(provider.Codex, "x1"), clA, acctA, work.Handoff},
		{"codex to claude", sess(provider.Codex, "x1"), sess(provider.Claude, "c1"), acctA, clA, work.Handoff},
		{"claude across accounts", sess(provider.Claude, "c1"), sess(provider.Claude, "c2"), clA, clB, work.SwitchAccount},
		{"same account, new session", sess(provider.Claude, "c1"), sess(provider.Claude, "c2"), clA, clA, work.Handoff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TransferKind(tc.from, tc.to, tc.fromAcct, tc.toAcct)
			if got != tc.want {
				t.Errorf("kind = %q, want %q", got, tc.want)
			}
			if tc.want == work.Handoff && got.ContinuesNativeSession() {
				t.Error("this move was recorded as continuing the conversation, " +
					"which is the claim #19 has not established")
			}
		})
	}
}

// A transfer into a busy checkout must fail BEFORE the swap.
func TestATransferIntoAHeldWorktreeIsRefusedAndChangesNothing(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	occupant := writeTask(t, s, "occupant", "/repo/main")
	// Unpinned, so the destination's declared workspace is what counts.
	moving, err := s.Create(Task{Title: "moving", Intent: IntentWrite})
	if err != nil {
		t.Fatal(err)
	}
	claude := sess(provider.Claude, "c1")

	if _, err := s.Claim(occupant.ID, occupant.Version, owner(provider.Codex, "x9")); err != nil {
		t.Fatal(err)
	}
	held, _ := s.Claim(moving.ID, moving.Version, Owner{Session: claude, Workspace: "/repo/elsewhere"})

	_, err = s.Transfer(moving.ID, held.Version, claude,
		Owner{Session: sess(provider.Codex, "x1"), Workspace: "/repo/main"}, work.Handoff, "")
	if !errors.Is(err, ErrOwned) {
		t.Fatalf("a transfer moved a task into a checkout another writer holds: %v", err)
	}
	after, _ := s.Get(moving.ID)
	if after.Owner.Session != claude {
		t.Error("the refused transfer moved ownership anyway")
	}
	// The source must not have lost its own workspace lease either.
	d, _ := s.Read()
	var stillHas bool
	for _, l := range d.Workspaces {
		if l.TaskID == moving.ID && l.Path == "/repo/elsewhere" {
			stillHas = true
		}
	}
	if !stillHas {
		t.Error("the refused transfer revoked the source's workspace lease")
	}
}

// A session that says it is running somewhere other than the task's pin
// is a contradiction, not a preference.
//
// The first version of executionWorkspace preferred the pin and ignored
// the session. That leases a directory nobody is working in and leaves
// the one being written to open to a second writer -- and the caller
// never learns its declaration was discarded.
func TestASessionRunningSomewhereElseThanThePinIsRefused(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	pinned := writeTask(t, s, "pinned", "/repo/elsewhere")

	_, err := s.Claim(pinned.ID, pinned.Version,
		Owner{Session: sess(provider.Claude, "c1"), Workspace: "/repo/main"})
	if err == nil {
		t.Fatal("a session claimed a task pinned to a different directory, and cux " +
			"would have leased the pin while the work happened elsewhere")
	}
	if !contains(err.Error(), "/repo/elsewhere") || !contains(err.Error(), "/repo/main") {
		t.Errorf("the refusal does not name both directories: %v", err)
	}
	after, _ := s.Get(pinned.ID)
	if after.Owner.Held() {
		t.Error("the refused claim took ownership")
	}
}

func TestAMatchingWorkspaceDeclarationIsFine(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	pinned := writeTask(t, s, "pinned", "/repo/main")
	if _, err := s.Claim(pinned.ID, pinned.Version,
		Owner{Session: sess(provider.Claude, "c1"), Workspace: "/repo/main"}); err != nil {
		t.Errorf("a session running in exactly the pinned directory was refused: %v", err)
	}
}

func TestATransferMovesTheWorktreeLease(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	tk := writeTask(t, s, "task", "/repo/main")
	claude := sess(provider.Claude, "c1")
	held, _ := s.Claim(tk.ID, tk.Version, Owner{Session: claude})

	got, err := s.Transfer(tk.ID, held.Version, claude,
		Owner{Session: sess(provider.Codex, "x1")}, work.Handoff, "")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := s.Read()
	var n int
	for _, l := range d.Workspaces {
		if l.Path == "/repo/main" {
			n++
			if l.Session != got.Owner.Session {
				t.Errorf("the lease still names %v", l.Session)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d leases on one workspace after a transfer", n)
	}
}
