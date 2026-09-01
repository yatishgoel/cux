package propose

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/integrate"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/remote"
)

const (
	head  = "cand1111111111111111111111111111111111111"
	other = "othr2222222222222222222222222222222222222"
	base  = "base0000000000000000000000000000000000000"
)

// readOnly is a Reader and nothing else.
//
// A test that supplies this is structurally incapable of mutating the
// remote, which is how §44's "dry run causes no mutation" is proved
// rather than asserted: there is no Writer to call.
type readOnly struct {
	branches map[string]string
	pr       *remote.PullRequest
	checks   remote.Checks
	reads    []string
}

func (r *readOnly) Repository(context.Context, string) (remote.Repo, error) {
	return remote.Repo{Owner: "acme", Name: "demo", DefaultBranch: "main"}, nil
}
func (r *readOnly) Branch(_ context.Context, _, name string) (remote.BranchRef, error) {
	r.reads = append(r.reads, "branch "+name)
	return remote.BranchRef{Name: name, SHA: r.branches[name], ReadAt: time.Now()}, nil
}
func (r *readOnly) PullRequestFor(context.Context, string, string) (*remote.PullRequest, error) {
	r.reads = append(r.reads, "prfor")
	return r.pr, nil
}
func (r *readOnly) PullRequest(_ context.Context, _ string, n int) (remote.PullRequest, error) {
	if r.pr != nil && r.pr.Number == n {
		return *r.pr, nil
	}
	return remote.PullRequest{}, remote.ErrNotFound
}
func (r *readOnly) ChecksFor(_ context.Context, _, sha string) (remote.Checks, error) {
	r.reads = append(r.reads, "checks "+sha)
	c := r.checks
	c.SHA = sha
	return c, nil
}

func candidate() integrate.Candidate {
	return integrate.Candidate{
		ID: "cand-abcdef0123456789", TaskID: "t-1",
		Author: provider.SessionRef{Provider: provider.Claude, ID: "author"},
		Facts: integrate.GitFacts{
			Head: head, MergeBase: base, Target: "main",
			ChangedFiles: []string{"internal/thing.go"},
		},
	}
}

func ready() integrate.Decision { return integrate.Decision{Ready: true} }

// §44: a dry run touches nothing, and cannot.
func TestBuildOnlyReadsTheRemote(t *testing.T) {
	r := &readOnly{branches: map[string]string{"main": base}}
	pl, err := Build(context.Background(), r, "acme/demo", "fix the thing", candidate(),
		integrate.DefaultPolicy(), ready())
	if err != nil {
		t.Fatal(err)
	}
	if pl.NextStep != StepPush {
		t.Errorf("next step = %q, want push", pl.NextStep)
	}
	if !strings.Contains(pl.Describe(), "Nothing above has been done") {
		t.Error("the dry run does not say it did nothing")
	}
	if len(r.reads) == 0 {
		t.Error("it read nothing")
	}
}

// The local decision gates everything remote.
func TestALocallyBlockedCandidateGetsNoRemoteSteps(t *testing.T) {
	r := &readOnly{branches: map[string]string{"main": base}}
	blocked := integrate.Decision{Ready: false, Blockers: []integrate.Blocker{
		{Kind: integrate.BlockVerification, Detail: `required check "tests" failed`},
	}}
	pl, err := Build(context.Background(), r, "acme/demo", "x", candidate(),
		integrate.DefaultPolicy(), blocked)
	if err != nil {
		t.Fatal(err)
	}
	if pl.NextStep != StepNothing {
		t.Fatalf("a locally blocked candidate would %q; remote CI must never be able "+
			"to erase a failed local required check, and the cheapest way to honour "+
			"that is to publish nothing", pl.NextStep)
	}
	if !strings.Contains(pl.Describe(), "tests") {
		t.Errorf("the plan does not carry the local reason:\n%s", pl.Describe())
	}
}

// §14: an existing PR is adopted only if its identity matches.
func TestAPullRequestProposingAnotherCommitIsNotAdopted(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: other, HeadRef: BranchFor(c), BaseRef: "main"},
	}
	pl, err := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if err != nil {
		t.Fatal(err)
	}
	if pl.NextStep != StepNothing {
		t.Fatalf("next step = %q; a pull request proposing a different commit was adopted", pl.NextStep)
	}
	if !strings.Contains(strings.Join(pl.Blockers, " "), "proposes") {
		t.Errorf("blockers = %v", pl.Blockers)
	}
}

func TestAPullRequestTargetingAnotherBranchIsNotAdopted(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: head, HeadRef: BranchFor(c), BaseRef: "develop"},
	}
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep != StepNothing {
		t.Fatalf("a pull request targeting another branch was adopted: %q", pl.NextStep)
	}
}

// A branch under cux's prefix holding a different commit is a stop.
func TestABranchHoldingAnotherCommitBlocks(t *testing.T) {
	c := candidate()
	r := &readOnly{branches: map[string]string{"main": base, BranchFor(c): other}}
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep != StepNothing {
		t.Fatalf("next step = %q with the branch at another commit", pl.NextStep)
	}
}

// §17, at the plan level: CI for the wrong commit is not CI.
func TestChecksForAnotherCommitDoNotAdvanceThePlan(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: head, HeadRef: BranchFor(c), BaseRef: "main"},
		// Green, but the Checks carry the OTHER commit.
		checks: remote.Checks{SHA: other, Runs: []remote.Check{
			{Name: "Go", SHA: other, Conclusion: remote.CheckSuccess}}},
	}
	// ChecksFor overwrites SHA with what was asked, so build the case
	// where the runs themselves are about another commit.
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep == StepMerge {
		t.Fatal("a plan reached merge on checks that ran against a different commit")
	}
}

func TestPendingChecksWaitRatherThanMerge(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: head, HeadRef: BranchFor(c), BaseRef: "main"},
		checks: remote.Checks{Runs: []remote.Check{
			{Name: "Go", Conclusion: remote.CheckPending}}},
	}
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep != StepAwaitCI {
		t.Errorf("next step = %q with a pending check, want wait-for-ci", pl.NextStep)
	}
}

func TestFailingChecksStopRatherThanMerge(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: head, HeadRef: BranchFor(c), BaseRef: "main"},
		checks: remote.Checks{Runs: []remote.Check{
			{Name: "Go", Conclusion: remote.CheckFailure}}},
	}
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep == StepMerge {
		t.Fatal("a plan reached merge with a failing check")
	}
}

func TestNoChecksAtAllIsNotMergeReady(t *testing.T) {
	c := candidate()
	r := &readOnly{
		branches: map[string]string{"main": base, BranchFor(c): head},
		pr: &remote.PullRequest{Number: 7, State: remote.PROpen,
			HeadSHA: head, HeadRef: BranchFor(c), BaseRef: "main"},
	}
	pl, _ := Build(context.Background(), r, "acme/demo", "x", c, integrate.DefaultPolicy(), ready())
	if pl.NextStep == StepMerge {
		t.Fatal("a plan reached merge with no checks reported at all")
	}
}

// §6, §40: ownership is a naming convention cux controls.
func TestBranchOwnershipIsLegible(t *testing.T) {
	c := candidate()
	if !OwnedByCux(BranchFor(c)) {
		t.Error("cux does not recognise its own branch")
	}
	for _, other := range []string{"main", "phase2/4-updater", "codex/2-phase1", "docs/17"} {
		if OwnedByCux(other) {
			t.Errorf("cux claims ownership of %q, which it did not create", other)
		}
	}
	// Two captures of one commit give one branch; different commits do not.
	c2 := candidate()
	c2.ID = "cand-9999999999999999"
	if BranchFor(c) == BranchFor(c2) {
		t.Error("two different candidates share a branch name")
	}
}

// §11: the title is derived, not written by an agent.
func TestTheTitleComesFromTheObjective(t *testing.T) {
	c := candidate()
	if got := Title("fix the retry path", c); got != "fix the retry path" {
		t.Errorf("title = %q", got)
	}
	long := strings.Repeat("a very long objective ", 10)
	got := Title(long, c)
	if len([]rune(got)) > 72 {
		t.Errorf("title is %d runes: %q", len([]rune(got)), got)
	}
	if got := Title("", c); !strings.Contains(got, c.TaskID) {
		t.Errorf("an empty objective produced %q, which names nothing", got)
	}
}

// §10: bounded machine facts, and no transcript.
func TestTheBodyCarriesFactsAndNothingElse(t *testing.T) {
	c := candidate()
	c.Summary = "I rewrote everything and it is perfect"
	c.Verifications = []integrate.Verification{
		{Head: head, Name: "tests", Importance: integrate.Required, Passed: true},
	}
	c.Reviews = []integrate.Review{
		{Head: head, Verdict: integrate.Approve,
			Reviewer: integrate.Reviewer{Kind: integrate.ReviewerHuman, Name: "somebody"}},
	}
	body := Body("fix the retry path", c, integrate.DefaultPolicy())

	for _, want := range []string{c.ID, "cand1111", "internal/thing.go", "tests", "approve"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body is missing %q:\n%s", want, body)
		}
	}
	// The author's own account is NOT in the body: it is asserted, and
	// a pull request body is where cux states what it checked.
	if strings.Contains(body, "I rewrote everything") {
		t.Error("the author's asserted summary was put in the pull request body as " +
			"though it were something cux verified")
	}
	for _, banned := range []string{"ghp_", "Bearer", "Authorization", "token"} {
		if strings.Contains(body, banned) {
			t.Errorf("the body mentions %q", banned)
		}
	}
	if !strings.Contains(body, "nothing here is a model's account") {
		t.Error("the body does not say what kind of statements it contains")
	}
}
