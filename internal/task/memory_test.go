package task

import (
	"errors"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
)

func stores(t *testing.T) (*Store, *memory.Store) {
	t.Helper()
	ts := openStore(t, projA)
	ms, err := memory.Open(ws(projA))
	if err != nil {
		t.Fatal(err)
	}
	return ts, ms
}

func nextAction(t *testing.T, ms *memory.Store, text string) memory.Entry {
	t.Helper()
	e, err := ms.Remember(memory.Entry{
		Kind: memory.KindNextAction, Text: text,
		Provenance: memory.Provenance{Source: memory.SourceHuman},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// §38: promotion is explicit and recorded by id.
func TestPromotingANextActionLinksThemByIdNotByText(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	entry := nextAction(t, ms, "Verify the cache schema.")

	tk, err := Promote(ts, ms, entry.ID, PromoteOptions{Intent: IntentReadOnly})
	if err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if tk.FromMemory != entry.ID {
		t.Errorf("FromMemory = %q, want %q", tk.FromMemory, entry.ID)
	}
	if tk.Title != entry.Text {
		t.Errorf("title = %q", tk.Title)
	}
	// The entry is still active: the project still wants it done.
	got, err := ms.Get(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Status.Current() {
		t.Errorf("promotion closed the next action; it records that somebody is going "+
			"to do it, not that they have. status = %s", got.Status)
	}
}

// §39: completion closes by link, never by resemblance.
func TestCompletionClosesOnlyTheLinkedEntry(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	// Two next actions whose text is nearly identical -- exactly what
	// text matching would get wrong, and silently.
	first := nextAction(t, ms, "Verify the cache schema.")
	second := nextAction(t, ms, "Verify the cache schema for v2.")

	tk, err := Promote(ts, ms, first.ID, PromoteOptions{Intent: IntentReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	me := sess(provider.Claude, "c1")
	held, err := ts.Claim(tk.ID, tk.Version, Owner{Session: me})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompleteAndCloseNextAction(ts, ms, tk.ID, held.Version, me, Result{Verified: true}); err != nil {
		t.Fatal(err)
	}

	a, _ := ms.Get(first.ID)
	b, _ := ms.Get(second.ID)
	if a.Status.Current() {
		t.Error("the linked next action was not closed")
	}
	if !b.Status.Current() {
		t.Error("a DIFFERENT next action with similar text was closed too; " +
			"linkage must be by id, not by resemblance")
	}
}

func TestATaskWithNoMemoryLinkClosesNothing(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	// Deliberately the same words. A task nobody promoted, finishing,
	// must not close a next action that merely reads like it -- and a
	// test whose titles happen not to collide proves nothing, which is
	// how a text-matching fallback survived this check once.
	orphan := nextAction(t, ms, "Verify the cache schema.")
	tk := mustCreate(t, ts, "Verify the cache schema.")

	me := sess(provider.Claude, "c1")
	held, _ := ts.Claim(tk.ID, tk.Version, Owner{Session: me})
	if _, err := CompleteAndCloseNextAction(ts, ms, tk.ID, held.Version, me, Result{}); err != nil {
		t.Fatal(err)
	}
	got, _ := ms.Get(orphan.ID)
	if !got.Status.Current() {
		t.Error("a task with no recorded link closed an identically-worded next action. " +
			"Linkage is by id: two next actions can say the same thing, and the one " +
			"that gets closed must be the one somebody promoted.")
	}
}

func TestOnlyANextActionCanBePromoted(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	for _, kind := range []memory.Kind{memory.KindDecision, memory.KindFact,
		memory.KindConstraint, memory.KindNegative, memory.KindOpenQuestion} {
		e, err := ms.Remember(memory.Entry{Kind: kind, Text: "not an action",
			Provenance: memory.Provenance{Source: memory.SourceHuman}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Promote(ts, ms, e.ID, PromoteOptions{}); !errors.Is(err, ErrNotANextAction) {
			t.Errorf("a %s was promoted into a task: %v", kind, err)
		}
	}
}

func TestOneNextActionCannotBecomeTwoLiveTasks(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	entry := nextAction(t, ms, "Verify the cache schema.")
	first, err := Promote(ts, ms, entry.ID, PromoteOptions{Intent: IntentReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Promote(ts, ms, entry.ID, PromoteOptions{Intent: IntentReadOnly})
	if err == nil {
		t.Fatal("one next action became two live tasks; that is the duplicated work " +
			"coordination exists to prevent")
	}
	if !strings.Contains(err.Error(), first.ID) {
		t.Errorf("the refusal does not name the existing task: %v", err)
	}
	// Once the first is finished, promoting again is fine -- the action
	// may legitimately recur.
	me := sess(provider.Claude, "c1")
	held, _ := ts.Claim(first.ID, first.Version, Owner{Session: me})
	if _, err := ts.Finish(first.ID, held.Version, me, true, Result{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Promote(ts, ms, entry.ID, PromoteOptions{Intent: IntentReadOnly}); err != nil {
		t.Errorf("could not re-promote after the first task finished: %v", err)
	}
}

// A proposal from a finished task is still a proposal.
func TestWhatATaskLearnedStillNeedsAccepting(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	tk := mustCreate(t, ts, "investigate the retry path")
	me := sess(provider.Codex, "x1")
	held, _ := ts.Claim(tk.ID, tk.Version, Owner{Session: me})
	done, err := ts.Finish(tk.ID, held.Version, me, true, Result{Summary: "found it"})
	if err != nil {
		t.Fatal(err)
	}

	props, prov := CandidatesFrom(done, memory.Proposals{
		memory.KindNegative: {"retrying without jitter stampedes the API"},
	}, memory.SourceCodex)
	stored, refused := ms.Propose(props, prov)
	if len(refused) != 0 {
		t.Fatalf("refused: %v", refused)
	}
	if len(stored) != 1 {
		t.Fatalf("stored %d", len(stored))
	}
	if stored[0].Status != memory.StatusProposed {
		t.Errorf("a task finishing made its conclusion project knowledge without "+
			"anybody accepting it: status = %s", stored[0].Status)
	}
	if stored[0].Provenance.Session.ID != "x1" {
		t.Errorf("provenance lost the session: %+v", stored[0].Provenance)
	}
}

// §14: building context is not sending it.
func TestBuildingATasksContextSendsNothing(t *testing.T) {
	isolate(t)
	ts, ms := stores(t)
	if _, err := ms.Remember(memory.Entry{Kind: memory.KindDecision,
		Text: "We chose Postgres.", Provenance: memory.Provenance{Source: memory.SourceHuman}}); err != nil {
		t.Fatal(err)
	}
	tk := mustCreate(t, ts, "implement auth rotation")

	pack, err := ContextFor(ms, tk, memory.RepoState{})
	if err != nil {
		t.Fatal(err)
	}
	if pack.Empty() {
		t.Fatal("the task got no project context at all")
	}
	if !strings.Contains(pack.Render(), "Postgres") {
		t.Error("the standing decision did not reach the task's context")
	}
	// Nothing was recorded as injected: building is not sending.
	inj, err := ms.Injections()
	if err != nil {
		t.Fatal(err)
	}
	if len(inj) != 0 {
		t.Errorf("building a task's context recorded %d injections; claiming a task "+
			"must not become approval to send it anywhere", len(inj))
	}
}

func TestPromotionRefusesStoresForDifferentProjects(t *testing.T) {
	isolate(t)
	ts := openStore(t, projA)
	ms, err := memory.Open(ws("r000000000000002"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Promote(ts, ms, "m-whatever", PromoteOptions{}); err == nil {
		t.Error("a promotion spanned two projects' stores, which cannot be atomic")
	}
}
