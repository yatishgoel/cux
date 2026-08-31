package memory

import (
	"testing"
	"time"
)

// changed builds a RepoState where exactly the named paths have moved.
func changed(head string, moved ...string) RepoState {
	set := map[string]bool{}
	for _, m := range moved {
		set[m] = true
	}
	return RepoState{
		Head: head,
		ChangedSince: func(_ string, paths []string) []string {
			var out []string
			for _, p := range paths {
				if set[p] {
					out = append(out, p)
				}
			}
			return out
		},
	}
}

func anchored(kind Kind, text, head string, paths ...string) Entry {
	return Entry{
		Kind: kind, Text: text, Status: StatusActive,
		Provenance: Provenance{Source: SourceMachine, Verified: true, At: time.Now()},
		Anchor:     Anchor{Head: head, Paths: paths},
	}
}

func TestAFactGoesPossiblyStaleWhenItsFilesMove(t *testing.T) {
	e := anchored(KindFact, "TestFoo fails", "abc123", "internal/foo/foo.go")
	repo := changed("def456", "internal/foo/foo.go")
	if got := e.Freshness(repo); got != FreshPossiblyStale {
		t.Errorf("freshness = %s, want possibly-stale", got)
	}
	if got := e.StalePaths(repo); len(got) != 1 || got[0] != "internal/foo/foo.go" {
		t.Errorf("StalePaths = %v, want the one file that moved", got)
	}
}

func TestAFactWhoseFilesDidNotMoveStaysCurrent(t *testing.T) {
	e := anchored(KindFact, "TestFoo fails", "abc123", "internal/foo/foo.go")
	if got := e.Freshness(changed("def456", "unrelated/bar.go")); got != FreshCurrent {
		t.Errorf("freshness = %s, want current", got)
	}
}

// §15: a decision is a choice, not an observation.
func TestADecisionDoesNotGoStaleBecauseTheCodeMoved(t *testing.T) {
	repo := changed("def456", "internal/foo/foo.go")
	for _, k := range []Kind{KindDecision, KindConstraint} {
		e := anchored(k, "we chose this", "abc123", "internal/foo/foo.go")
		if got := e.Freshness(repo); got != FreshCurrent {
			t.Errorf("a %s went %s when a file changed; marking choices doubtful "+
				"because the code moved teaches a reader to ignore the marker", k, got)
		}
	}
}

func TestAnUnanchoredEntryNeverGoesStaleOnItsOwn(t *testing.T) {
	e := Entry{Kind: KindFact, Text: "the API returns 409 on duplicates",
		Status: StatusActive, Provenance: Provenance{Source: SourceHuman}}
	if got := e.Freshness(changed("def456", "anything.go")); got != FreshCurrent {
		t.Errorf("freshness = %s; an entry that claims nothing about a particular "+
			"tree cannot be invalidated by that tree changing", got)
	}
}

// A failed lookup is not evidence.
func TestStalenessIsNotAssertedWhenItCannotBeAnswered(t *testing.T) {
	e := anchored(KindFact, "broken", "abc123", "internal/foo/foo.go")
	// No git, or a commit this clone does not have.
	if got := e.Freshness(RepoState{Head: "def456"}); got != FreshCurrent {
		t.Errorf("freshness = %s; an entry was marked doubtful because a lookup "+
			"failed, not because anything changed", got)
	}
	if got := e.StalePaths(RepoState{}); got != nil {
		t.Errorf("StalePaths = %v with no way to answer", got)
	}
}

func TestAnEntryAtTheCurrentHeadIsCurrent(t *testing.T) {
	e := anchored(KindFact, "broken", "abc123", "internal/foo/foo.go")
	// Same commit, and a ChangedSince that would say yes if consulted.
	repo := changed("abc123", "internal/foo/foo.go")
	if got := e.Freshness(repo); got != FreshCurrent {
		t.Errorf("freshness = %s at the very commit it was observed at", got)
	}
}

func TestAnAnchorWithNoPathsDoesNotGoStale(t *testing.T) {
	e := anchored(KindFact, "the build was green", "abc123")
	if got := e.Freshness(changed("def456", "anything.go")); got != FreshCurrent {
		t.Errorf("freshness = %s; the entry does not say what it depends on, "+
			"so a later commit tells us nothing about it", got)
	}
}

func TestStatusOutranksStaleness(t *testing.T) {
	repo := changed("def456", "internal/foo/foo.go")
	for status, want := range map[Status]Freshness{
		StatusProposed:    FreshProposed,
		StatusSuperseded:  FreshSuperseded,
		StatusInvalidated: FreshInvalidated,
	} {
		e := anchored(KindFact, "x", "abc123", "internal/foo/foo.go")
		e.Status = status
		if got := e.Freshness(repo); got != want {
			t.Errorf("a %s entry reports %s, want %s", status, got, want)
		}
		if got := e.Freshness(repo); got.Usable() {
			t.Errorf("a %s entry reports itself usable", status)
		}
	}
}

func TestOnlyCurrentIsUsable(t *testing.T) {
	if !FreshCurrent.Usable() {
		t.Error("current is not usable")
	}
	for _, f := range []Freshness{FreshPossiblyStale, FreshSuperseded, FreshInvalidated, FreshProposed} {
		if f.Usable() {
			t.Errorf("%s reports itself usable", f)
		}
	}
}

func TestFreshnessDescriptionsCarryTheUncertainty(t *testing.T) {
	// §36: a receiver must not be told an entry is definitely true when
	// it is not. The word matters here, so it is asserted.
	if d := FreshPossiblyStale.Describe(); !contains(d, "possibly") {
		t.Errorf("possibly-stale describes itself as %q, which does not hedge", d)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func TestNormalisePathsMakesTwoCapturesOfOneSetAgree(t *testing.T) {
	a := NormalisePaths([]string{"b.go", "a.go", "b.go", "  ", " c.go "})
	b := NormalisePaths([]string{"c.go", "a.go", "b.go"})
	if len(a) != 3 || len(b) != 3 {
		t.Fatalf("got %v and %v", a, b)
	}
	for i := range a {
		if a[i] != b[i] {
			t.Errorf("normalised to %v and %v", a, b)
		}
	}
}
