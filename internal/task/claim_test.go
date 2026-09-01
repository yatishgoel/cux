package task

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

func isolate(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "share"))
}

func ws(id string) work.WorkspaceRef {
	return work.WorkspaceRef{ID: id, Root: "/repo/" + id, Remote: "github.com/acme/" + id, Git: true}
}

const projA = "r000000000000001"

func openStore(t *testing.T, id string) *Store {
	t.Helper()
	s, err := Open(ws(id))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func sess(p provider.ID, id string) provider.SessionRef {
	return provider.SessionRef{Provider: p, ID: id}
}

func owner(p provider.ID, id string) Owner { return Owner{Session: sess(p, id)} }

func mustCreate(t *testing.T, s *Store, title string) Task {
	t.Helper()
	// Read-only by default in tests that are not about workspaces, so
	// the workspace lease does not silently become the thing under test.
	got, err := s.Create(Task{Title: title, Intent: IntentReadOnly})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return got
}

// The property the whole package exists for.
func TestTwoSessionsRacingForOneTaskProduceExactlyOneOwner(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "the contested task")

	const racers = 12
	var wg sync.WaitGroup
	won := make(chan provider.SessionRef, racers)
	lost := make(chan error, racers)

	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mine := openStoreNoT(ws(projA))
			// Everybody reads the same version and goes for it.
			cur, err := mine.Get(created.ID)
			if err != nil {
				lost <- err
				return
			}
			who := owner(provider.Claude, "sess-"+itoa(i))
			got, err := mine.Claim(created.ID, cur.Version, who)
			if err != nil {
				lost <- err
				return
			}
			won <- got.Owner.Session
		}(i)
	}
	wg.Wait()
	close(won)
	close(lost)

	var winners []provider.SessionRef
	for w := range won {
		winners = append(winners, w)
	}
	if len(winners) != 1 {
		t.Fatalf("%d sessions believe they own one task: %v", len(winners), winners)
	}
	// Every loser must have been TOLD it lost, with a reason it can act
	// on. Silence is what makes an agent assume nobody else is working.
	nlost := 0
	for err := range lost {
		nlost++
		if !errors.Is(err, ErrOwned) && !errors.Is(err, ErrStale) {
			t.Errorf("a loser got an unexpected error: %v", err)
		}
	}
	if nlost != racers-1 {
		t.Errorf("%d losers, want %d", nlost, racers-1)
	}

	final, err := s.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Owner.Session != winners[0] {
		t.Errorf("the store holds %v, the winner was %v", final.Owner.Session, winners[0])
	}
	if final.State != StateClaimed {
		t.Errorf("state = %s", final.State)
	}
}

func openStoreNoT(w work.WorkspaceRef) *Store {
	s, err := Open(w)
	if err != nil {
		panic(err)
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// §56: a stale read must fail, not overwrite.
func TestAClaimOnAStaleVersionFails(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")

	stale := created.Version
	// Somebody else changes it in between.
	if _, err := s.Suggest(created.ID, Suggestion{Provider: provider.Codex, Reason: "quota"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Claim(created.ID, stale, owner(provider.Claude, "c1"))
	if !errors.Is(err, ErrStale) {
		t.Fatalf("a claim on a stale version succeeded or failed wrongly: %v", err)
	}
	got, _ := s.Get(created.ID)
	if got.Owner.Held() {
		t.Error("the stale claim took ownership anyway")
	}
}

func TestAClaimMustSayWhichVersionItRead(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	if _, err := s.Claim(created.ID, 0, owner(provider.Claude, "c1")); err == nil {
		t.Error("a claim with no version was accepted; that is last-write-wins with extra steps")
	}
}

// §3: a session is the identity, not a provider or an account.
func TestAClaimNeedsASessionNotAProviderOrAccount(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	for _, o := range []Owner{
		{},
		{Account: provider.AccountRef{Provider: provider.Claude, AccountID: "acct"}},
		{Session: provider.SessionRef{Provider: provider.Claude}}, // provider but no id
		{PID: 4242},
	} {
		if _, err := s.Claim(created.ID, created.Version, o); err == nil {
			t.Errorf("a claim was accepted with no session: %+v", o)
		}
	}
}

// Two sessions of ONE account are still two owners.
func TestTwoSessionsOfOneAccountStillConflict(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	acct := provider.AccountRef{Provider: provider.Claude, AccountID: "one-account"}

	first, err := s.Claim(created.ID, created.Version, Owner{Session: sess(provider.Claude, "c1"), Account: acct})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Claim(created.ID, first.Version, Owner{Session: sess(provider.Claude, "c2"), Account: acct})
	if !errors.Is(err, ErrOwned) {
		t.Errorf("a second session of the same account took the task: %v", err)
	}
}

func TestTheSameSessionReclaimingIsARefreshNotAConflict(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	me := owner(provider.Codex, "x1")
	first, err := s.Claim(created.ID, created.Version, me)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(created.ID, first.Version, me); err != nil {
		t.Errorf("a session could not re-claim its own task: %v", err)
	}
}

func TestOnlyTheOwnerMayActOnATask(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	mine, other := sess(provider.Claude, "c1"), sess(provider.Codex, "x1")
	held, err := s.Claim(created.ID, created.Version, Owner{Session: mine})
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Start":     second(s.Start(created.ID, held.Version, other)),
		"Block":     second(s.Block(created.ID, held.Version, other, BlockExternal, "x")),
		"Release":   second(s.Release(created.ID, held.Version, other, "")),
		"Finish":    second(s.Finish(created.ID, held.Version, other, true, Result{})),
		"Heartbeat": second(s.Heartbeat(created.ID, other, time.Minute)),
	} {
		if !errors.Is(err, ErrOwned) {
			t.Errorf("%s by a non-owner: %v", name, err)
		}
	}
}

func second(_ Task, err error) error { return err }

// §8: a task is not done because a process exited.
func TestNothingMarksATaskDoneExceptFinishing(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	me := sess(provider.Claude, "c1")
	held, _ := s.Claim(created.ID, created.Version, Owner{Session: me})
	running, _ := s.Start(created.ID, held.Version, me)

	// The owner vanishes entirely.
	reality := Reality{Complete: true, Now: time.Now().Add(time.Hour), Sessions: map[provider.SessionRef]LiveSession{}}
	if h := running.OwnerHealth(reality); h != OwnerLost {
		t.Fatalf("health = %s, want lost", h)
	}
	stale := Reconcile([]Task{running}, reality)
	if len(stale) != 1 {
		t.Fatalf("Reconcile found %d", len(stale))
	}
	// Reconcile changed nothing.
	after, _ := s.Get(created.ID)
	if after.State == StateDone || after.State == StateFailed {
		t.Errorf("a vanished owner marked the task %s", after.State)
	}
	if after.State != StateRunning {
		t.Errorf("state = %s, want it left alone at running", after.State)
	}
	if !after.Owner.Held() {
		t.Error("Reconcile released the owner; detecting is not deciding")
	}
}

func TestTheStoreIsPrivateToTheUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	isolate(t)
	s := openStore(t, projA)
	mustCreate(t, s, "task")
	fi, err := os.Stat(s.file)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("tasks.json is %o; project objectives must not be world-readable", perm)
	}
}

// §48: same fail-closed policy as memory.
func TestACredentialInATaskIsRefused(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	const token = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	_, err := s.Create(Task{Title: "fix the push using " + token})
	if !errors.Is(err, ErrCredential) {
		t.Fatalf("a credential in a title was accepted: %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("the refusal quoted the credential: %v", err)
	}
	created := mustCreate(t, s, "ok")
	me := sess(provider.Claude, "c1")
	held, _ := s.Claim(created.ID, created.Version, Owner{Session: me})
	_, err = s.Finish(created.ID, held.Version, me, true, Result{Summary: "used " + token})
	if !errors.Is(err, ErrCredential) {
		t.Errorf("a credential in a result summary was accepted: %v", err)
	}
}

func TestABlockedTaskMustSayWhy(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	me := sess(provider.Claude, "c1")
	held, _ := s.Claim(created.ID, created.Version, Owner{Session: me})
	if _, err := s.Block(created.ID, held.Version, me, BlockNone, "just because"); err == nil {
		t.Error("a task was blocked with no typed reason; nothing can act on that")
	}
	got, err := s.Block(created.ID, held.Version, me, BlockQuota, "5h window exhausted")
	if err != nil {
		t.Fatal(err)
	}
	if got.Blocker != BlockQuota || got.State != StateBlocked {
		t.Errorf("got %s/%s", got.State, got.Blocker)
	}
	// Still owned. A blocked task nobody owns is a task two agents pick up.
	if !got.Owner.Held() {
		t.Error("blocking released ownership")
	}
}

// §11: dependencies stop unsafe parallel execution, and nothing more.
func TestATaskWithAnUnmetDependencyCannotBeClaimed(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	first := mustCreate(t, s, "first")
	second, err := s.Create(Task{Title: "second", Intent: IntentReadOnly, DependsOn: []string{first.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(second.ID, second.Version, owner(provider.Claude, "c1")); err == nil {
		t.Fatal("a task with an unfinished dependency was claimed")
	}
	me := sess(provider.Claude, "c0")
	held, _ := s.Claim(first.ID, first.Version, Owner{Session: me})
	if _, err := s.Finish(first.ID, held.Version, me, true, Result{}); err != nil {
		t.Fatal(err)
	}
	cur, _ := s.Get(second.ID)
	if _, err := s.Claim(second.ID, cur.Version, owner(provider.Claude, "c1")); err != nil {
		t.Errorf("the dependency is done but the task is still unclaimable: %v", err)
	}
}

func TestATaskCannotDependOnItself(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")
	_, err := s.mutate(created.ID, created.Version, func(_ *Doc, tk *Task) error {
		tk.DependsOn = []string{tk.ID}
		return nil
	})
	if err == nil {
		t.Error("a task was allowed to depend on itself")
	}
}
