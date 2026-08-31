package memory

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestSupersedeKeepsTheOldBeliefAndLinksBothWays(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	old, err := s.Remember(human(KindFact, "API X requires OAuth."))
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	newer, err := s.Supersede(old.ID, human(KindFact, "API X now uses service tokens."))
	if err != nil {
		t.Fatalf("Supersede: %v", err)
	}

	got, err := s.Get(old.ID)
	if err != nil {
		t.Fatalf("the old entry was destroyed: %v", err)
	}
	if got.Status != StatusSuperseded {
		t.Errorf("the old entry is %s, want superseded", got.Status)
	}
	if got.Text != "API X requires OAuth." {
		t.Errorf("the old text was rewritten to %q", got.Text)
	}
	if got.SupersededBy != newer.ID {
		t.Errorf("SupersededBy = %q, want %q", got.SupersededBy, newer.ID)
	}
	if newer.Supersedes != old.ID {
		t.Errorf("Supersedes = %q, want %q", newer.Supersedes, old.ID)
	}
	if newer.ID == old.ID {
		t.Error("the replacement reused the old id; the two are not distinguishable")
	}
}

// Both halves land or neither does.
func TestSupersedeIsOneWriteNotTwo(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	old, _ := s.Remember(human(KindDecision, "Use Redis."))

	// A replacement that cannot be stored must leave the original
	// untouched and still current -- otherwise a failed supersede
	// silently retires knowledge and puts nothing in its place.
	_, err := s.Supersede(old.ID, human(KindDecision, strings.Repeat("x", MaxText+1)))
	if err == nil {
		t.Fatal("an over-long replacement was accepted")
	}
	got, _ := s.Get(old.ID)
	if got.Status != StatusActive {
		t.Errorf("the original is %s after a failed supersede, want active", got.Status)
	}
	if got.SupersededBy != "" {
		t.Errorf("the original points at a replacement that was never stored: %q", got.SupersededBy)
	}
}

func TestAnEntryCannotBeSupersededTwice(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	old, _ := s.Remember(human(KindFact, "one"))
	first, err := s.Supersede(old.ID, human(KindFact, "two"))
	if err != nil {
		t.Fatalf("Supersede: %v", err)
	}
	if _, err := s.Supersede(old.ID, human(KindFact, "three")); err == nil {
		t.Fatal("a second supersede of the same entry was allowed; " +
			"the first replacement is now orphaned and still claims to be current")
	}
	got, _ := s.Get(old.ID)
	if got.SupersededBy != first.ID {
		t.Errorf("SupersededBy = %q, want the first replacement %q", got.SupersededBy, first.ID)
	}
}

func TestInvalidateNeedsAReasonAndKeepsTheOriginalText(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	e, _ := s.Remember(human(KindFact, "Test Y fails on main."))

	if _, err := s.Invalidate(e.ID, "  "); err == nil {
		t.Error("an entry was invalidated with no reason; a reader cannot tell " +
			"whether it was disproved or somebody was tidying up")
	}
	got, err := s.Invalidate(e.ID, "the test was deleted in #200")
	if err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	if got.Status != StatusInvalidated {
		t.Errorf("status = %s", got.Status)
	}
	if !strings.Contains(got.Because, "deleted in #200") {
		t.Errorf("the reason was not kept: %q", got.Because)
	}
	if !strings.Contains(got.Text, "Test Y fails") {
		t.Errorf("the original claim was rewritten: %q", got.Text)
	}
}

func TestInvalidationReasonsAreScreenedToo(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	e, _ := s.Remember(human(KindFact, "auth broke"))
	_, err := s.Invalidate(e.ID, "it was actually AKIAIOSFODNN7EXAMPLE all along")
	if !errors.Is(err, ErrCredential) {
		t.Errorf("a credential in an invalidation reason was accepted: %v", err)
	}
}

func TestAProposalMustBeAcceptedBeforeItIsKnowledge(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	p, _ := s.Remember(Entry{Kind: KindDecision, Text: "Adopt gRPC.",
		Provenance: Provenance{Source: SourceClaude}})
	if p.Status != StatusProposed {
		t.Fatalf("status = %s", p.Status)
	}
	got, err := s.Accept(p.ID)
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if got.Status != StatusActive {
		t.Errorf("status after Accept = %s", got.Status)
	}
	// The provenance is not laundered: it is still a model's idea, now
	// adopted, and a reader must be able to see that.
	if got.Provenance.Source != SourceClaude {
		t.Errorf("Accept rewrote the provenance to %q; an accepted proposal "+
			"must not become indistinguishable from something a person thought of",
			got.Provenance.Source)
	}
	if _, err := s.Accept(p.ID); err == nil {
		t.Error("accepting an already-active entry succeeded")
	}
}

func TestRejectRemovesAProposalButNotRealKnowledge(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	p, _ := s.Remember(Entry{Kind: KindDecision, Text: "Rewrite in Rust.",
		Provenance: Provenance{Source: SourceCodex}})
	if err := s.Reject(p.ID); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if _, err := s.Get(p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a rejected proposal survived: %v", err)
	}
	real, _ := s.Remember(human(KindDecision, "Ship it."))
	if err := s.Reject(real.ID); err == nil {
		t.Error("Reject deleted an active decision; that is Invalidate or Forget's job")
	}
}

func TestCompleteIsNotInvalidate(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	a, _ := s.Remember(human(KindNextAction, "Verify the cache schema."))
	got, err := s.Complete(a.ID)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got.Status == StatusInvalidated {
		t.Error("a completed action was marked invalidated; " +
			"'we did this' is not 'this was wrong'")
	}
	if !strings.Contains(got.Because, "done") {
		t.Errorf("nothing records that it was done: %q", got.Because)
	}
	f, _ := s.Remember(human(KindFact, "not an action"))
	if _, err := s.Complete(f.ID); err == nil {
		t.Error("Complete accepted a fact")
	}
}

// §41: a hard delete must be total, including anything derived.
func TestAHardDeleteLeavesNothingBehind(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	const leaked = "the-value-that-should-never-have-been-stored"
	e, err := s.Remember(human(KindFact, "a bug wrote "+leaked+" here"))
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if err := s.Forget(e.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	if _, err := s.Get(e.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the entry survived Forget: %v", err)
	}
	// Every file under the memory root, not just memory.json: a future
	// index or cache would be caught here rather than quietly keeping
	// the only copy of the thing the user asked to destroy.
	var survivors []string
	_ = walk(s.dir, func(path string, b []byte) {
		if strings.Contains(string(b), leaked) {
			survivors = append(survivors, path)
		}
	})
	if len(survivors) > 0 {
		t.Errorf("the deleted value survives in %v", survivors)
	}
}

func walk(dir string, fn func(string, []byte)) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, en := range ents {
		p := dir + string(os.PathSeparator) + en.Name()
		if en.IsDir() {
			_ = walk(p, fn)
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			fn(p, b)
		}
	}
	return nil
}

func TestForgettingAReplacementRestoresWhatItReplaced(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	old, _ := s.Remember(human(KindFact, "the original"))
	newer, _ := s.Supersede(old.ID, human(KindFact, "the replacement"))
	if err := s.Forget(newer.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}
	got, _ := s.Get(old.ID)
	if got.SupersededBy != "" {
		t.Errorf("the original still points at a deleted entry: %q", got.SupersededBy)
	}
	if got.Status != StatusActive {
		t.Errorf("the original is %s; it was replaced by something that no longer exists, "+
			"so it is current again", got.Status)
	}
}

func TestLifecycleOperationsOnAMissingEntrySaySo(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	for name, err := range map[string]error{
		"Get":        second(s.Get("m-nope")),
		"Accept":     second(s.Accept("m-nope")),
		"Complete":   second(s.Complete("m-nope")),
		"Invalidate": second(s.Invalidate("m-nope", "because")),
		"Forget":     s.Forget("m-nope"),
		"Reject":     s.Reject("m-nope"),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a missing entry: %v", name, err)
		}
	}
}

func second(_ Entry, err error) error { return err }
