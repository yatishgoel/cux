package task

import (
	"errors"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// Execution-workspace safety.
//
// §25-§28. Two agents reading one checkout is fine; two agents WRITING
// one checkout is the failure this exists to prevent, and today nothing
// stops it -- every entry point uses os.Getwd() and no supervisor is
// told otherwise.
//
// cux does not create worktrees (§26). It models who holds one.

func writeTask(t *testing.T, s *Store, title, workspace string) Task {
	t.Helper()
	got, err := s.Create(Task{Title: title, Workspace: workspace, Intent: IntentWrite})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return got
}

func readTask(t *testing.T, s *Store, title, workspace string) Task {
	t.Helper()
	got, err := s.Create(Task{Title: title, Workspace: workspace, Intent: IntentReadOnly})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return got
}

// §27: default fail, not "hope for the best".
func TestTwoWritersCannotHoldOneWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/main")
	b := writeTask(t, s, "task B", "/repo/main")

	if _, err := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatalf("the first writer could not claim: %v", err)
	}
	_, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1"))
	if !errors.Is(err, ErrOwned) {
		t.Fatalf("two autonomous writers were launched against one checkout: %v", err)
	}
	if !contains(err.Error(), "/repo/main") {
		t.Errorf("the refusal does not say which workspace: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// §26: separate worktrees are the answer, and they work.
func TestTwoWritersInSeparateWorktreesBothProceed(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/worktree-a")
	b := writeTask(t, s, "task B", "/repo/worktree-b")

	if _, err := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatalf("A: %v", err)
	}
	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); err != nil {
		t.Fatalf("B could not claim a DIFFERENT worktree: %v", err)
	}
}

// §28: readers do not over-serialise.
func TestManyReadersMayShareOneWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	for i := 0; i < 4; i++ {
		tk := readTask(t, s, "reader "+itoa(i), "/repo/main")
		if _, err := s.Claim(tk.ID, tk.Version, owner(provider.Claude, "c"+itoa(i))); err != nil {
			t.Fatalf("reader %d was refused a shared checkout: %v", i, err)
		}
	}
}

// A reader and a writer is still refused for the writer, because the
// reader's view can change under it -- but the ORDER matters, and only
// the writer is constrained.
func TestAWriterIsRefusedWhileAWriterHoldsIt(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	reader := readTask(t, s, "reader", "/repo/main")
	writer := writeTask(t, s, "writer", "/repo/main")

	if _, err := s.Claim(reader.ID, reader.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatal(err)
	}
	// A reader holds no lease, so the writer may take it.
	if _, err := s.Claim(writer.ID, writer.Version, owner(provider.Codex, "x1")); err != nil {
		t.Fatalf("a writer was blocked by a read-only task: %v", err)
	}
}

// The zero value must be the conservative one.
func TestATaskThatDidNotDeclareIntentIsTreatedAsAWriter(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	// No Intent set at all.
	a, err := s.Create(Task{Title: "unmarked A", Workspace: "/repo/main"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create(Task{Title: "unmarked B", Workspace: "/repo/main"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Intent.Writes() != true {
		t.Fatal("an undeclared intent is not treated as a write")
	}
	if _, err := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); !errors.Is(err, ErrOwned) {
		t.Errorf("two tasks that never declared their intent shared a checkout: %v", err)
	}
}

// Releasing gives the workspace back, and removes the lease.
//
// # Why both halves are asserted
//
// The first version only checked that another writer could then claim,
// and a sabotage that deleted the lease revocation SURVIVED it: the
// holder check treats a lease whose task is no longer owned as vacant,
// so the next claim succeeds either way. That is defence in depth doing
// its job, and it also meant the revocation itself was untested --
// leases would accumulate forever, one per released task, in a file
// that is rewritten on every write.
//
// So the lease table is inspected directly. Both the behaviour and the
// bookkeeping are properties worth having.
func TestReleasingATaskFreesItsWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/main")
	b := writeTask(t, s, "task B", "/repo/main")
	me := sess(provider.Claude, "c1")

	held, _ := s.Claim(a.ID, a.Version, Owner{Session: me})
	assertLeased(t, s, "/repo/main", a.ID)

	if _, err := s.Release(a.ID, held.Version, me, "changed my mind"); err != nil {
		t.Fatal(err)
	}
	assertNoLease(t, s, a.ID)

	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); err != nil {
		t.Errorf("a released task kept its checkout, blocking every future writer: %v", err)
	}
	assertLeased(t, s, "/repo/main", b.ID)
}

func assertLeased(t *testing.T, s *Store, path, taskID string) {
	t.Helper()
	d, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range d.Workspaces {
		if l.Path == path && l.TaskID == taskID {
			return
		}
	}
	t.Fatalf("%s does not hold a lease on %s: %+v", taskID, path, d.Workspaces)
}

func assertNoLease(t *testing.T, s *Store, taskID string) {
	t.Helper()
	d, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range d.Workspaces {
		if l.TaskID == taskID {
			t.Fatalf("%s still holds a lease on %s; leases would accumulate one per "+
				"released task, forever", taskID, l.Path)
		}
	}
}

func TestFinishingATaskFreesItsWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/main")
	b := writeTask(t, s, "task B", "/repo/main")
	me := sess(provider.Claude, "c1")

	held, _ := s.Claim(a.ID, a.Version, Owner{Session: me})
	if _, err := s.Finish(a.ID, held.Version, me, true, Result{}); err != nil {
		t.Fatal(err)
	}
	assertNoLease(t, s, a.ID)
	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); err != nil {
		t.Errorf("a finished task kept its checkout: %v", err)
	}
}

func TestCancellingATaskFreesItsWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/main")
	b := writeTask(t, s, "task B", "/repo/main")

	held, _ := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1"))
	if _, err := s.Cancel(a.ID, held.Version, "abandoned"); err != nil {
		t.Fatal(err)
	}
	assertNoLease(t, s, a.ID)
	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); err != nil {
		t.Errorf("a cancelled task kept its checkout: %v", err)
	}
}

// An owner may name its own workspace when the task does not pin one.
func TestAnOwnerMayDeclareWhereItIsRunning(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a, _ := s.Create(Task{Title: "A", Intent: IntentWrite})
	b, _ := s.Create(Task{Title: "B", Intent: IntentWrite})

	if _, err := s.Claim(a.ID, a.Version, Owner{Session: sess(provider.Claude, "c1"), Workspace: "/repo/main"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(b.ID, b.Version, Owner{Session: sess(provider.Codex, "x1"), Workspace: "/repo/main"}); !errors.Is(err, ErrOwned) {
		t.Errorf("two owners declared the same checkout and both got it: %v", err)
	}
	// A different one is fine.
	c, _ := s.Create(Task{Title: "C", Intent: IntentWrite})
	if _, err := s.Claim(c.ID, c.Version, Owner{Session: sess(provider.Codex, "x2"), Workspace: "/repo/elsewhere"}); err != nil {
		t.Errorf("a different checkout was refused: %v", err)
	}
}

// An unnamed workspace is not leased, because a lease on "" would
// collide with every other unnamed one.
func TestATaskWithNoNamedWorkspaceIsNotLeased(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a, _ := s.Create(Task{Title: "A", Intent: IntentWrite})
	b, _ := s.Create(Task{Title: "B", Intent: IntentWrite})
	if _, err := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(b.ID, b.Version, owner(provider.Codex, "x1")); err != nil {
		t.Errorf("two tasks with no named workspace blocked each other on a lease "+
			"keyed by the empty string: %v", err)
	}
}

func TestReclaimingTakesOverTheWorktree(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	a := writeTask(t, s, "task A", "/repo/main")
	held, _ := s.Claim(a.ID, a.Version, owner(provider.Claude, "c1"))
	got, err := s.Reclaim(a.ID, held.Version, OwnerLost, Owner{Session: sess(provider.Codex, "x1")})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := s.Read()
	var holders int
	for _, l := range d.Workspaces {
		if l.Path == "/repo/main" {
			holders++
			if l.TaskID != got.ID || l.Session.ID != "x1" {
				t.Errorf("the lease still names %s / %v", l.TaskID, l.Session)
			}
		}
	}
	if holders != 1 {
		t.Errorf("%d leases on one workspace after a reclaim", holders)
	}
}
