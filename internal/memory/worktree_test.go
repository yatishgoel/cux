package memory

import (
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/work"
)

// Two worktrees of one repository, as work.Workspace builds them.
func mainTree() work.WorkspaceRef {
	return work.WorkspaceRef{ID: "r000000000000001", Root: "/repo",
		Remote: "github.com/acme/repo", Git: true}
}

func linkedTree() work.WorkspaceRef {
	return work.WorkspaceRef{ID: "w000000000000002", Root: "/repo-feature",
		Remote: "github.com/acme/repo", Worktree: "/repo-feature", Git: true}
}

// §54: project-level knowledge is shared.
func TestTwoWorktreesOfOneRepositoryShareTheProjectsDecisions(t *testing.T) {
	isolate(t)
	mainStore, err := Open(mainTree())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mainStore.Remember(human(KindDecision, "We chose Postgres.")); err != nil {
		t.Fatal(err)
	}
	if _, err := mainStore.Remember(human(KindConstraint, "Must stay backward compatible.")); err != nil {
		t.Fatal(err)
	}

	// A user runs `git worktree add` and starts working there.
	feature, err := Open(linkedTree())
	if err != nil {
		t.Fatal(err)
	}
	d, err := feature.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 2 {
		t.Fatalf("the worktree sees %d of the project's 2 entries; adding a worktree "+
			"silently forgot everything cux knew about the project", len(d.Entries))
	}
	p, err := feature.BuildPack(PackQuery{Repo: RepoState{Worktree: "/repo-feature"}})
	if err != nil {
		t.Fatal(err)
	}
	text := p.Render()
	if !strings.Contains(text, "Postgres") || !strings.Contains(text, "backward compatible") {
		t.Errorf("the project's decisions did not reach the worktree:\n%s", text)
	}
}

// But a different repository is still a different project.
func TestADifferentRepositoryIsStillSeparate(t *testing.T) {
	isolate(t)
	a, _ := Open(mainTree())
	other := work.WorkspaceRef{ID: "r000000000000009", Root: "/other",
		Remote: "github.com/acme/other", Git: true}
	b, _ := Open(other)
	if _, err := a.Remember(human(KindDecision, "A chose Postgres.")); err != nil {
		t.Fatal(err)
	}
	d, _ := b.Read()
	if len(d.Entries) != 0 {
		t.Errorf("an unrelated repository sees %d entries", len(d.Entries))
	}
}

// §54's other half: evidence stays scoped.
func TestAnObservationFromAnotherWorktreeIsNotJudgedHere(t *testing.T) {
	isolate(t)
	mainStore, _ := Open(mainTree())
	// Observed on main, anchored to a commit and a file.
	if _, err := mainStore.Remember(Entry{
		Kind: KindFact, Text: "TestFoo fails",
		Provenance: Provenance{Source: SourceMachine, Verified: true},
		Anchor:     Anchor{Head: "abc123", Paths: []string{"internal/foo/foo.go"}},
	}); err != nil {
		t.Fatal(err)
	}

	feature, _ := Open(linkedTree())
	entries, err := feature.Entries()
	if err != nil {
		t.Fatal(err)
	}
	var fact Entry
	for _, e := range entries {
		if e.Kind == KindFact {
			fact = e
		}
	}
	if fact.ID == "" {
		t.Fatal("the fact did not reach the other worktree at all")
	}
	if fact.Provenance.Worktree != "" {
		t.Errorf("the fact records worktree %q, want the main tree", fact.Provenance.Worktree)
	}

	// Judged from the feature worktree, where a completely different
	// commit is checked out.
	here := RepoState{Head: "zzz999", Worktree: "/repo-feature",
		ChangedSince: func(string, []string) []string { return []string{"internal/foo/foo.go"} }}
	got := fact.Freshness(here)
	if got == FreshCurrent {
		t.Error("an observation from another branch was reported as current here")
	}
	if got == FreshPossiblyStale {
		t.Error("an observation from another worktree was reported as possibly stale; " +
			"that says the ground moved under a claim checked here, when it was never checked here")
	}
	if got != FreshOtherWorktree {
		t.Errorf("freshness = %s, want other-worktree", got)
	}
	if got.Usable() {
		t.Error("an unchecked observation reports itself usable")
	}
	if !strings.Contains(got.Describe(), "another worktree") {
		t.Errorf("the description does not say where it came from: %q", got.Describe())
	}
}

// A decision is a decision wherever it was made.
func TestADecisionFromAnotherWorktreeIsStillCurrent(t *testing.T) {
	e := Entry{Kind: KindDecision, Text: "We chose Postgres.", Status: StatusActive,
		Provenance: Provenance{Source: SourceHuman, Worktree: "/repo-feature"},
		Anchor:     Anchor{Head: "abc123", Paths: []string{"db.go"}}}
	here := RepoState{Head: "zzz", Worktree: "",
		ChangedSince: func(string, []string) []string { return []string{"db.go"} }}
	if got := e.Freshness(here); got != FreshCurrent {
		t.Errorf("a decision made in another worktree reports %s; decisions are true "+
			"of the project, not of a checkout", got)
	}
}

// An unanchored observation makes no claim about any tree.
func TestAnUnanchoredFactFromAnotherWorktreeIsNotFlagged(t *testing.T) {
	e := Entry{Kind: KindFact, Text: "the API returns 409 on duplicates", Status: StatusActive,
		Provenance: Provenance{Source: SourceHuman, Worktree: "/repo-feature"}}
	if got := e.Freshness(RepoState{Worktree: ""}); got != FreshCurrent {
		t.Errorf("freshness = %s; an observation that names no files and no commit "+
			"is not about a checkout", got)
	}
}

func TestOtherWorktreeEvidenceStaysOutOfAPackUnlessAskedFor(t *testing.T) {
	isolate(t)
	mainStore, _ := Open(mainTree())
	if _, err := mainStore.Remember(Entry{Kind: KindFact, Text: "TestFoo fails",
		Provenance: Provenance{Source: SourceMachine, Verified: true},
		Anchor:     Anchor{Head: "abc123", Paths: []string{"foo.go"}}}); err != nil {
		t.Fatal(err)
	}
	feature, _ := Open(linkedTree())
	here := RepoState{Head: "zzz", Worktree: "/repo-feature"}

	p, _ := feature.BuildPack(PackQuery{Repo: here})
	if strings.Contains(p.Render(), "TestFoo fails") {
		t.Error("an observation nobody checked in this worktree went into a bounded pack")
	}
	if p.Omitted[KindFact] != 1 {
		t.Errorf("it was dropped without being counted: %v", p.Omitted)
	}

	full, _ := feature.BuildPack(PackQuery{Repo: here, IncludeStale: true})
	text := full.Render()
	if !strings.Contains(text, "TestFoo fails") {
		t.Fatalf("IncludeStale did not include it:\n%s", text)
	}
	if !strings.Contains(text, "another worktree") {
		t.Errorf("it was included without saying it was never checked here:\n%s", text)
	}
}

// A repository with no remote has no project identity beyond its path.
func TestALocalOnlyRepositoryKeysOnItself(t *testing.T) {
	local := work.WorkspaceRef{ID: "c000000000000003", Root: "/local", Git: true}
	if got := work.ProjectID(local); got.String() != local.ID {
		t.Errorf("ProjectID = %q, want the workspace id %q; inventing a project "+
			"identity would merge unrelated directories that share a name", got, local.ID)
	}
	nonGit := work.WorkspaceRef{ID: "p000000000000004", Root: "/notes"}
	if got := work.ProjectID(nonGit); got.String() != nonGit.ID {
		t.Errorf("ProjectID = %q, want %q", got, nonGit.ID)
	}
}

func TestTheProjectKeyIsRecordedInTheFile(t *testing.T) {
	isolate(t)
	s, _ := Open(linkedTree())
	if _, err := s.Remember(human(KindDecision, "x")); err != nil {
		t.Fatal(err)
	}
	d, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if d.Project == "" {
		t.Error("the store does not record which project it is filed under")
	}
	if d.Project != work.ProjectID(mainTree()) {
		t.Errorf("the worktree filed under %q, the main tree under %q; they are one project",
			d.Project, work.ProjectID(mainTree()))
	}
}
