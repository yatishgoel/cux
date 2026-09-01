package task

import (
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

func cand(p provider.ID, id string, avail bool, remaining float64) Candidate {
	return Candidate{
		Provider:  p,
		Account:   provider.AccountRef{Provider: p, AccountID: id, Email: id + "@example.test"},
		Available: avail, Remaining: remaining,
	}
}

func readyTask() Task {
	return Task{ID: "t-1", Title: "implement auth rotation", State: StateReady, Intent: IntentReadOnly}
}

// §24: quota trouble does not move active work.
func TestPolicyNeverRecommendsMovingAnActiveTask(t *testing.T) {
	tk := readyTask()
	tk.State = StateRunning
	tk.Owner = Owner{Session: sess(provider.Codex, "x1")}

	d := Decide(Inputs{Task: tk, Candidates: []Candidate{
		cand(provider.Codex, "codex-a", true, 0.0),   // the owner, out of quota
		cand(provider.Claude, "claude-a", true, 0.9), // plenty available
	}})
	if d.Recommends() {
		t.Fatalf("policy recommended moving an active task: %s", d.Describe())
	}
	if !strings.Contains(d.Reason, "not reassigned automatically") {
		t.Errorf("the reason does not explain the refusal: %q", d.Reason)
	}
}

// §20: a recommendation is not ownership.
func TestARecommendationDoesNotBecomeOwnership(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "task")

	d := Decide(Inputs{Task: created, Candidates: []Candidate{cand(provider.Codex, "a", true, 0.8)}})
	if !d.Recommends() {
		t.Fatalf("no recommendation: %s", d.Describe())
	}
	got, err := s.Suggest(created.ID, Suggestion{Provider: d.Provider, Account: d.Account, Reason: d.Reason})
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner.Held() {
		t.Fatal("recording a suggestion took ownership")
	}
	if got.State != StateReady {
		t.Errorf("a suggestion changed the state to %s", got.State)
	}
	if got.Suggested == nil || got.Suggested.Provider != provider.Codex {
		t.Errorf("the suggestion was not recorded: %+v", got.Suggested)
	}
}

// §23: the decision must be explicable.
func TestADecisionSaysWhatItConsideredAndWhy(t *testing.T) {
	d := Decide(Inputs{Task: readyTask(), Candidates: []Candidate{
		cand(provider.Claude, "claude-a", true, 0.2),
		cand(provider.Codex, "codex-a", true, 0.85),
		cand(provider.Codex, "codex-b", false, 0.99),
	}})
	if d.Provider != provider.Codex || d.Account.AccountID != "codex-a" {
		t.Fatalf("chose %s/%s", d.Provider, d.Account.AccountID)
	}
	text := d.Describe()
	for _, want := range []string{"because", "85%", "considered", "claude-a", "unavailable"} {
		if !strings.Contains(text, want) {
			t.Errorf("the explanation is missing %q:\n%s", want, text)
		}
	}
	if len(d.Considered) != 3 {
		t.Errorf("considered %d candidates, weighed 3", len(d.Considered))
	}
	// An unavailable account with more quota must not win.
	if d.Account.AccountID == "codex-b" {
		t.Error("an unavailable account was recommended because it had more quota")
	}
}

func TestAnExplicitPinBeatsQuota(t *testing.T) {
	d := Decide(Inputs{
		Task:           readyTask(),
		PinnedProvider: provider.Claude,
		Candidates: []Candidate{
			cand(provider.Claude, "claude-a", true, 0.05),
			cand(provider.Codex, "codex-a", true, 0.95),
		}})
	if d.Provider != provider.Claude {
		t.Errorf("an explicit pin lost to a quota reading: %s", d.Describe())
	}
	if !strings.Contains(d.Reason, "pinned") {
		t.Errorf("the reason does not mention the pin: %q", d.Reason)
	}
}

func TestAPinToAnUnavailableProviderBlocksRatherThanSubstituting(t *testing.T) {
	d := Decide(Inputs{
		Task:           readyTask(),
		PinnedProvider: provider.Claude,
		Candidates:     []Candidate{cand(provider.Codex, "codex-a", true, 0.9)},
	})
	if d.Recommends() {
		t.Errorf("a pin was silently substituted with another provider: %s", d.Describe())
	}
	if !d.Blocked || d.Blocker != BlockProvider {
		t.Errorf("blocked=%v blocker=%q", d.Blocked, d.Blocker)
	}
}

// §49: assignment is not egress approval.
func TestMovingAcrossVendorsRequiresApproval(t *testing.T) {
	tk := readyTask()
	// It has already run on Claude, so moving it carries context.
	tk.Lineage = []work.Transition{{Kind: work.NewSession, To: sess(provider.Claude, "c1")}}

	d := Decide(Inputs{Task: tk, Candidates: []Candidate{cand(provider.Codex, "codex-a", true, 0.9)}})
	if !d.RequiresApproval {
		t.Error("a cross-vendor move of a task with history did not require approval; " +
			"'assign to Codex' would have meant 'send Codex everything Claude knows'")
	}
	// Already approved: no second ask.
	d = Decide(Inputs{Task: tk, CrossProviderApproved: true,
		Candidates: []Candidate{cand(provider.Codex, "codex-a", true, 0.9)}})
	if d.RequiresApproval {
		t.Error("approval was demanded again after it was given")
	}
}

func TestABrandNewTaskDoesNotNeedEgressApproval(t *testing.T) {
	d := Decide(Inputs{Task: readyTask(), Candidates: []Candidate{cand(provider.Codex, "a", true, 0.9)}})
	if d.RequiresApproval {
		t.Error("a task that has never run anywhere required approval to start somewhere; " +
			"there is no context to send")
	}
}

func TestPolicyBlocksOnDependenciesAndWorkspaces(t *testing.T) {
	tk := readyTask()
	tk.DependsOn = []string{"t-dep"}
	d := Decide(Inputs{Task: tk, Tasks: []Task{{ID: "t-dep", State: StateRunning}},
		Candidates: []Candidate{cand(provider.Codex, "a", true, 0.9)}})
	if !d.Blocked || d.Blocker != BlockDependency {
		t.Errorf("dependency: blocked=%v blocker=%q", d.Blocked, d.Blocker)
	}

	w := readyTask()
	w.Intent, w.Workspace = IntentWrite, "/repo/main"
	d = Decide(Inputs{Task: w,
		Tasks:      []Task{{ID: "t-other", State: StateRunning, Owner: Owner{Session: sess(provider.Codex, "x")}}},
		Workspaces: []WorkspaceLease{{Path: "/repo/main", TaskID: "t-other"}},
		Candidates: []Candidate{cand(provider.Claude, "a", true, 0.9)}})
	if !d.Blocked || d.Blocker != BlockWorkspace {
		t.Errorf("workspace: blocked=%v blocker=%q", d.Blocked, d.Blocker)
	}
	if !strings.Contains(d.Reason, "t-other") {
		t.Errorf("the reason does not name the holder: %q", d.Reason)
	}
}

func TestNoCandidatesIsBlockedNotSilent(t *testing.T) {
	d := Decide(Inputs{Task: readyTask()})
	if !d.Blocked || d.Blocker != BlockProvider {
		t.Errorf("blocked=%v blocker=%q", d.Blocked, d.Blocker)
	}
	if d.Recommends() {
		t.Error("policy recommended somebody from an empty candidate list")
	}
}

func TestEveryCandidateOutOfQuotaBlocksOnQuota(t *testing.T) {
	d := Decide(Inputs{Task: readyTask(), Candidates: []Candidate{
		cand(provider.Claude, "a", true, 0), cand(provider.Codex, "b", true, 0)}})
	if !d.Blocked || d.Blocker != BlockQuota {
		t.Errorf("blocked=%v blocker=%q", d.Blocked, d.Blocker)
	}
}

// Unknown quota is not empty quota.
func TestAnUnknownQuotaIsNotTreatedAsExhausted(t *testing.T) {
	d := Decide(Inputs{Task: readyTask(), Candidates: []Candidate{cand(provider.Codex, "a", true, -1)}})
	if d.Blocked {
		t.Errorf("an account with no quota reading was treated as empty: %s", d.Describe())
	}
	if !d.Recommends() {
		t.Error("nothing was recommended")
	}
	if !strings.Contains(d.Reason, "no quota reading") {
		t.Errorf("the reason does not say the quota is unknown: %q", d.Reason)
	}
}

// The same inputs must always produce the same answer.
func TestARankingIsTotalSoDecisionsAreReproducible(t *testing.T) {
	in := Inputs{Task: readyTask(), Candidates: []Candidate{
		cand(provider.Codex, "b", true, 0.5),
		cand(provider.Claude, "a", true, 0.5),
		cand(provider.Codex, "a", true, 0.5),
	}}
	first := Decide(in)
	for i := 0; i < 20; i++ {
		got := Decide(in)
		if got.Provider != first.Provider || got.Account.AccountID != first.Account.AccountID {
			t.Fatalf("the same inputs produced %s/%s then %s/%s; a reason string that "+
				"names a different winner each run is a lie",
				first.Provider, first.Account.AccountID, got.Provider, got.Account.AccountID)
		}
	}
}

// §23: no credentials anywhere near a decision.
func TestADecisionCarriesNoCredentialShapedText(t *testing.T) {
	d := Decide(Inputs{Task: readyTask(), Candidates: []Candidate{
		cand(provider.Codex, "a", true, 0.9)}})
	text := d.Describe()
	for _, banned := range []string{"token", "secret", "Bearer", "password", "api_key"} {
		if strings.Contains(strings.ToLower(text), strings.ToLower(banned)) {
			t.Errorf("a decision mentions %q:\n%s", banned, text)
		}
	}
}

// The case the first version missed: claimed, released, then reassigned.
//
// A plain claim-then-release records no transition, so a lineage-based
// check saw a brand-new task -- while Claude had already been given the
// project's context for it.
func TestATaskThatWasWorkedOnAndReleasedStillNeedsApprovalToChangeVendor(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "investigate the retry path")
	claude := sess(provider.Claude, "c1")

	held, err := s.Claim(created.ID, created.Version, Owner{Session: claude})
	if err != nil {
		t.Fatal(err)
	}
	released, err := s.Release(created.ID, held.Version, claude, "ran out of quota")
	if err != nil {
		t.Fatal(err)
	}
	if len(released.Lineage) != 0 {
		t.Fatal("this test assumes a plain claim/release records no transition; " +
			"if that changed, the case it covers may have moved")
	}

	d := Decide(Inputs{Task: released, Candidates: []Candidate{cand(provider.Codex, "a", true, 0.9)}})
	if !d.RequiresApproval {
		t.Error("a task Claude had already worked on was moved to Codex without " +
			"approval, because releasing it left no transition behind")
	}
	// Back to the same vendor needs nothing new.
	d = Decide(Inputs{Task: released, Candidates: []Candidate{cand(provider.Claude, "a", true, 0.9)}})
	if d.RequiresApproval {
		t.Error("returning a task to the vendor that already had it demanded approval")
	}
}

func TestProvidersSeenCoversClaimsTransfersAndTheCurrentOwner(t *testing.T) {
	tk := Task{
		ID: "t", Title: "x",
		Events:  []Event{{Kind: EventClaimed, Session: sess(provider.Claude, "c1")}},
		Lineage: []work.Transition{{To: sess(provider.Codex, "x1")}},
	}
	got := providersSeen(tk)
	if len(got) != 2 {
		t.Fatalf("providersSeen = %v, want both vendors", got)
	}
	// Deterministic order, so a reason string built from it is stable.
	if got[0] > got[1] {
		t.Errorf("providersSeen is not sorted: %v", got)
	}
}
