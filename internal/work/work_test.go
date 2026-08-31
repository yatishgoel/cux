package work

import (
	"errors"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

func ws() WorkspaceRef {
	return WorkspaceRef{ID: "r0123456789abcde", Root: "/w", Remote: "github.com/example/repo", Git: true}
}

func sess(p provider.ID, id string) provider.SessionRef {
	return provider.SessionRef{Provider: p, ID: id}
}

func acct(p provider.ID, id string) provider.AccountRef {
	return provider.AccountRef{Provider: p, AccountID: id}
}

// A handoff is never continuity, and the type says so.
//
// The single most available way for cux to claim something it does not
// have. A user reading "resumed on account B" believes the model still
// knows what was said; if cux started a fresh session and pasted a
// summary in, that belief is false and they will not repeat context
// they think is already there.
func TestOnlyTwoTransitionsContinueANativeSession(t *testing.T) {
	for _, tc := range []struct {
		kind      Kind
		continues bool
	}{
		{ContinueNative, true},
		{SwitchAccount, true},
		{Handoff, false},
		{NewSession, false},
		{KindUnknown, false},
	} {
		if got := tc.kind.ContinuesNativeSession(); got != tc.continues {
			t.Errorf("%s.ContinuesNativeSession() = %v, want %v", tc.kind, got, tc.continues)
		}
	}
	// And no description calls a handoff a resume.
	for _, k := range []Kind{ContinueNative, SwitchAccount, Handoff, NewSession, KindUnknown} {
		d := strings.ToLower(k.Describe())
		if k == Handoff && strings.Contains(d, "resum") {
			t.Errorf("Handoff describes itself as %q", d)
		}
		if d == "" {
			t.Errorf("%s has no description", k)
		}
	}
}

// A work item tracks lineage without claiming one conversation.
func TestLineageIsNotOneConversation(t *testing.T) {
	it, err := New("w1", ws(), "make the thing work")
	if err != nil {
		t.Fatal(err)
	}

	it.Record(Transition{Kind: NewSession, To: sess(provider.Claude, "c1"), ToAccount: acct(provider.Claude, "a1")})
	it.Record(Transition{
		Kind: Handoff, Reason: "quota-exhausted", EnvelopeID: "env-1",
		From: sess(provider.Claude, "c1"), To: sess(provider.Codex, "x1"),
		FromAccount: acct(provider.Claude, "a1"), ToAccount: acct(provider.Codex, "b1"),
	})
	it.Record(Transition{
		Kind: Handoff, EnvelopeID: "env-2",
		From: sess(provider.Codex, "x1"), To: sess(provider.Claude, "c2"),
	})

	sessions := it.NativeSessions()
	if len(sessions) != 3 {
		t.Fatalf("lineage holds %d native sessions, want 3: %+v", len(sessions), sessions)
	}
	// Three separate conversations that served one objective.
	if sessions[0].ID != "c1" || sessions[1].ID != "x1" || sessions[2].ID != "c2" {
		t.Errorf("lineage order wrong: %+v", sessions)
	}
	// And not one of the moves claims the runtime remembered anything.
	for _, tr := range it.Lineage[1:] {
		if tr.Kind.ContinuesNativeSession() {
			t.Errorf("a handoff claimed native continuity: %+v", tr)
		}
	}
	if it.Provider != provider.Claude || it.Session.ID != "c2" {
		t.Errorf("current owner = %s/%s", it.Provider, it.Session.ID)
	}
}

// A Codex item with a live thread is pinned.
//
// Phase 11 left cross-account continuity unproven, so a quota-driven
// reselection would be moving work to an account that cannot continue
// it.
func TestACodexItemWithALiveThreadIsPinned(t *testing.T) {
	it, _ := New("w1", ws(), "")
	it.Record(Transition{Kind: NewSession, To: sess(provider.Codex, "x1"), ToAccount: acct(provider.Codex, "b1")})
	if !it.Pinned {
		t.Fatal("a Codex thread is not pinned")
	}
	// A handoff to Claude un-pins it: Claude's continuity rules are
	// its own, and the Codex constraint does not travel.
	it.Record(Transition{Kind: Handoff, From: sess(provider.Codex, "x1"), To: sess(provider.Claude, "c1")})
	if it.Pinned {
		t.Error("the Codex pin survived a handoff to Claude")
	}
}

// A work record is an index, not a document.
func TestAWorkRecordIsAnIndexNotADocument(t *testing.T) {
	if _, err := New("w1", ws(), strings.Repeat("x", MaxObjective+1)); !errors.Is(err, ErrObjectiveTooLong) {
		t.Errorf("an oversized objective was accepted: %v", err)
	}
	// Lineage is bounded, and it is the RECENT past that survives --
	// "where did this go" is a question about the end, not the start.
	it, _ := New("w1", ws(), "")
	for i := 0; i < MaxLineage+10; i++ {
		it.Record(Transition{Kind: Handoff, Reason: strings.Repeat("r", 1), To: sess(provider.Claude, "c"+string(rune('a'+i%26)))})
	}
	if len(it.Lineage) != MaxLineage {
		t.Errorf("lineage grew to %d, limit %d", len(it.Lineage), MaxLineage)
	}
}
