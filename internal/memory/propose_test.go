package memory

import (
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

func modelProv(src Source) Provenance {
	return Provenance{Source: src, Session: provider.SessionRef{Provider: provider.Claude, ID: "sess-1"}}
}

func TestEverythingASessionProposesNeedsAcceptance(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	stored, refused := s.Propose(Proposals{
		KindDecision: {"treat 409 as idempotent success"},
		KindNegative: {"retrying without jitter stampedes the API"},
	}, modelProv(SourceClaude))
	if len(refused) != 0 {
		t.Fatalf("refused: %v", refused)
	}
	if len(stored) != 2 {
		t.Fatalf("stored %d", len(stored))
	}
	for _, e := range stored {
		if e.Status != StatusProposed {
			t.Errorf("%q entered as %s, want proposed", e.Text, e.Status)
		}
	}
	// And none of it reaches a session until somebody accepts it.
	p, _ := s.BuildPack(PackQuery{})
	if !p.Empty() {
		t.Errorf("unaccepted proposals went into a pack: %s", p.Render())
	}
	pending, err := s.Pending()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Errorf("Pending returned %d, want 2", len(pending))
	}
	if _, err := s.Accept(stored[0].ID); err != nil {
		t.Fatal(err)
	}
	p, _ = s.BuildPack(PackQuery{})
	if p.Len() != 1 {
		t.Errorf("after accepting one, the pack holds %d", p.Len())
	}
}

// A refusal must be reported, not swallowed by the successes.
func TestOneBadProposalDoesNotDiscardTheGoodOnes(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	stored, refused := s.Propose(Proposals{
		KindNegative: {
			"the deploy failed",
			"the token was ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
			"the retry path is wrong",
		},
	}, modelProv(SourceCodex))
	if len(stored) != 2 {
		t.Errorf("stored %d of 3 good entries; one bad line discarded the rest", len(stored))
	}
	if len(refused) != 1 {
		t.Fatalf("refused %d, want 1: %v", len(refused), refused)
	}
	if !strings.Contains(refused[0].Error(), "GitHub token") {
		t.Errorf("the refusal does not say what was wrong: %v", refused[0])
	}
	if strings.Contains(refused[0].Error(), "ghp_") {
		t.Errorf("the refusal quoted the credential: %v", refused[0])
	}
}

func TestASubmissionThatIsATranscriptSummaryIsBounded(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	var many []string
	for i := 0; i < MaxProposalsPerKind+5; i++ {
		many = append(many, "decision "+itoa(i))
	}
	stored, refused := s.Propose(Proposals{KindDecision: many}, modelProv(SourceClaude))
	if len(stored) != MaxProposalsPerKind {
		t.Errorf("stored %d, cap is %d", len(stored), MaxProposalsPerKind)
	}
	if len(refused) == 0 {
		t.Error("the excess was dropped silently")
	}
}

// A person's statement must not be quietly demoted to a proposal.
func TestProposeRefusesAHumanSource(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	stored, refused := s.Propose(Proposals{KindDecision: {"we ship Friday"}}, Provenance{Source: SourceHuman})
	if len(stored) != 0 {
		t.Error("a human statement went through the proposal path and now needs accepting")
	}
	if len(refused) != 1 || !strings.Contains(refused[0].Error(), "Remember") {
		t.Errorf("refusal does not point at the right door: %v", refused)
	}
}

func TestInjectionRecordsWhatASessionWasTold(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "Use SQLite.")); err != nil {
		t.Fatal(err)
	}
	p, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatal(err)
	}
	sess := provider.SessionRef{Provider: provider.Codex, ID: "thread-9"}
	if err := s.RecordInjection(p, sess, "work-1"); err != nil {
		t.Fatalf("RecordInjection: %v", err)
	}
	got, err := s.Injections()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d injections", len(got))
	}
	if got[0].PackID != p.ID || got[0].Session.ID != "thread-9" || got[0].WorkID != "work-1" {
		t.Errorf("record = %+v", got[0])
	}
	if got[0].Entries != p.Len() {
		t.Errorf("Entries = %d, want %d", got[0].Entries, p.Len())
	}
}

// Recording a mutated pack would produce an audit trail that is
// confidently wrong.
func TestAMutatedPackCannotBeRecordedAsInjected(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "Use SQLite.")); err != nil {
		t.Fatal(err)
	}
	p, _ := s.BuildPack(PackQuery{})
	p.Decisions = append([]PackItem(nil), p.Decisions...)
	p.Decisions[0].Text = "Use Redis."
	err := s.RecordInjection(p, provider.SessionRef{Provider: provider.Claude, ID: "s"}, "")
	if err == nil {
		t.Fatal("a mutated pack was recorded; the log would name knowledge the session did not receive")
	}
	if got, _ := s.Injections(); len(got) != 0 {
		t.Errorf("%d records were written anyway", len(got))
	}
}

// §41: deleting a workspace's memory takes the injection log with it.
func TestTheInjectionLogLivesWithTheWorkspaceItDescribes(t *testing.T) {
	isolate(t)
	a, b := openStore(t, wsA), openStore(t, wsB)
	if _, err := a.Remember(human(KindDecision, "A's decision")); err != nil {
		t.Fatal(err)
	}
	p, _ := a.BuildPack(PackQuery{})
	if err := a.RecordInjection(p, provider.SessionRef{Provider: provider.Claude, ID: "s1"}, ""); err != nil {
		t.Fatal(err)
	}
	got, err := b.Injections()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("workspace B sees %d of A's injections", len(got))
	}
	if !strings.HasPrefix(a.injectionsFile(), a.dir) {
		t.Errorf("the injection log is outside the workspace directory: %s", a.injectionsFile())
	}
}

// §25: operational history is not project knowledge.
func TestInjectionsNeverReachAPack(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "Use SQLite.")); err != nil {
		t.Fatal(err)
	}
	p, _ := s.BuildPack(PackQuery{})
	for i := 0; i < 5; i++ {
		if err := s.RecordInjection(p, provider.SessionRef{Provider: provider.Claude, ID: "s"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	again, _ := s.BuildPack(PackQuery{})
	if again.Len() != 1 {
		t.Errorf("the pack grew to %d entries after five injections; runtime events "+
			"are accumulating as project knowledge", again.Len())
	}
	if again.ID != p.ID {
		t.Error("recording an injection changed what the pack says")
	}
}

func TestTheInjectionLogIsBounded(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "Use SQLite.")); err != nil {
		t.Fatal(err)
	}
	p, _ := s.BuildPack(PackQuery{})
	for i := 0; i < MaxInjections+10; i++ {
		if err := s.RecordInjection(p, provider.SessionRef{Provider: provider.Claude, ID: "s"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Injections()
	if len(got) != MaxInjections {
		t.Errorf("the log holds %d, cap is %d", len(got), MaxInjections)
	}
}
