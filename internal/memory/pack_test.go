package memory

import (
	"strings"
	"testing"
)

func fill(t *testing.T, s *Store, kind Kind, n int, prefix string) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := s.Remember(human(kind, prefix+itoa(i))); err != nil {
			t.Fatalf("Remember: %v", err)
		}
	}
}

func TestAPackCarriesOnlyCurrentKnowledge(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)

	active, _ := s.Remember(human(KindDecision, "Use SQLite for the synthetic cache."))
	proposal, _ := s.Remember(Entry{Kind: KindDecision, Text: "Rewrite in Rust.",
		Provenance: Provenance{Source: SourceClaude}})
	old, _ := s.Remember(human(KindDecision, "Use Redis."))
	if _, err := s.Supersede(old.ID, human(KindDecision, "Use Memcached.")); err != nil {
		t.Fatalf("Supersede: %v", err)
	}
	wrong, _ := s.Remember(human(KindFact, "the endpoint is idempotent"))
	if _, err := s.Invalidate(wrong.ID, "it is not"); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}

	p, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	text := p.Render()
	for _, banned := range []string{"Rewrite in Rust", "Use Redis", "the endpoint is idempotent"} {
		if strings.Contains(text, banned) {
			t.Errorf("the pack carries %q, which is a proposal, a superseded belief "+
				"or an invalidated claim — a session acting on it would act on knowledge "+
				"the project does not hold", banned)
		}
	}
	if !strings.Contains(text, "Use SQLite") || !strings.Contains(text, "Use Memcached") {
		t.Errorf("current decisions are missing:\n%s", text)
	}
	_ = active
	_ = proposal
}

// §32: bounded, and never silently.
func TestAPackIsBoundedAndSaysWhatItLeftOut(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	const made = MaxPackDecisions + 7
	fill(t, s, KindDecision, made, "decision ")

	p, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	if len(p.Decisions) != MaxPackDecisions {
		t.Errorf("pack holds %d decisions, cap is %d", len(p.Decisions), MaxPackDecisions)
	}
	if p.Omitted[KindDecision] != made-MaxPackDecisions {
		t.Errorf("Omitted says %d, want %d — a pack that quietly dropped entries "+
			"reads exactly like a project that never made them",
			p.Omitted[KindDecision], made-MaxPackDecisions)
	}
	if !strings.Contains(p.Render(), "not included") {
		t.Errorf("the rendered pack does not mention the truncation:\n%s", p.Render())
	}
}

func TestTheTotalBackstopHoldsAcrossKinds(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	for _, k := range Kinds {
		fill(t, s, k, 15, string(k)+" ")
	}
	p, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	if p.Len() > MaxPackTotal {
		t.Errorf("pack holds %d entries, backstop is %d", p.Len(), MaxPackTotal)
	}
	if len(p.Omitted) == 0 {
		t.Error("entries were dropped by the backstop and nothing recorded it")
	}
}

// §35: the same content must hash the same, twice.
func TestAPackHashIsStableAndBindsItsContent(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	fill(t, s, KindDecision, 3, "d")
	fill(t, s, KindNegative, 2, "n")

	a, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	b, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	// BuiltAt differs between the two, so the hash must not cover it --
	// otherwise "the previewed pack is the injected pack" could never
	// be true.
	if a.ID != b.ID {
		t.Errorf("two packs of identical content hash differently:\n  %s\n  %s", a.ID, b.ID)
	}
	if !a.Matches() {
		t.Error("a freshly built pack does not match its own id")
	}

	tampered := a
	tampered.Decisions = append([]PackItem(nil), a.Decisions...)
	tampered.Decisions[0].Text = "something the user never approved"
	if tampered.Matches() {
		t.Error("a pack mutated after it was built still matches its id; " +
			"an approval given for a preview would carry over to different content")
	}
}

func TestAPackChangesItsIdWhenTheMemoryChanges(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	fill(t, s, KindDecision, 2, "d")
	before, _ := s.BuildPack(PackQuery{})
	if _, err := s.Remember(human(KindConstraint, "Must stay backward compatible.")); err != nil {
		t.Fatal(err)
	}
	after, _ := s.BuildPack(PackQuery{})
	if before.ID == after.ID {
		t.Error("the pack id did not change when a constraint was added")
	}
}

// §36: the receiver is told what it is being told.
func TestEveryItemCarriesItsEpistemicStatus(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(Entry{Kind: KindFact, Text: "HEAD is abc123",
		Provenance: Provenance{Source: SourceMachine, Verified: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Remember(human(KindFact, "the API rejects field foo")); err != nil {
		t.Fatal(err)
	}
	p, _ := s.BuildPack(PackQuery{})
	text := p.Render()

	if !strings.Contains(text, "cux verified") {
		t.Errorf("nothing marks the machine-captured fact as verified:\n%s", text)
	}
	if !strings.Contains(text, "stated by the user") && !strings.Contains(text, "not verified") {
		t.Errorf("the asserted fact is not distinguished from the verified one:\n%s", text)
	}
	for _, it := range p.Items() {
		if it.Freshness == "" {
			t.Errorf("item %q carries no freshness", it.Text)
		}
		if it.Source == "" {
			t.Errorf("item %q carries no source", it.Text)
		}
	}
}

// The one sentence that must always be there.
func TestARenderedPackNeverClaimsToBeAContinuation(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	fill(t, s, KindDecision, 1, "d")
	text := strings.ToLower(s.mustPack(t).Render())
	if !strings.Contains(text, "not a continuation") {
		t.Error("the pack does not tell the receiver it is not a continuation of anything")
	}
	for _, banned := range []string{"resume", "resuming", "as we discussed", "earlier you"} {
		if strings.Contains(text, banned) {
			t.Errorf("the pack uses %q, which claims continuity cux does not have", banned)
		}
	}
}

func (s *Store) mustPack(t *testing.T) Pack {
	t.Helper()
	p, err := s.BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	return p
}

func TestStaleEntriesAreLeftOutUnlessAskedFor(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(Entry{Kind: KindFact, Text: "TestFoo fails",
		Provenance: Provenance{Source: SourceMachine, Verified: true},
		Anchor:     Anchor{Head: "abc123", Paths: []string{"internal/foo/foo.go"}}}); err != nil {
		t.Fatal(err)
	}
	repo := changed("def456", "internal/foo/foo.go")

	p, _ := s.BuildPack(PackQuery{Repo: repo})
	if strings.Contains(p.Render(), "TestFoo fails") {
		t.Error("a possibly-stale fact went into a bounded pack by default")
	}
	if p.Omitted[KindFact] != 1 {
		t.Errorf("the stale entry was dropped without being counted: %v", p.Omitted)
	}

	full, _ := s.BuildPack(PackQuery{Repo: repo, IncludeStale: true})
	text := full.Render()
	if !strings.Contains(text, "TestFoo fails") {
		t.Fatalf("IncludeStale did not include it:\n%s", text)
	}
	if !strings.Contains(text, "possibly stale") {
		t.Errorf("a stale entry was included without saying so:\n%s", text)
	}
}

func TestPathRelevancePromotesButDoesNotFilter(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	// More facts than fit, so ranking decides.
	for i := 0; i < MaxPackFacts+3; i++ {
		if _, err := s.Remember(human(KindFact, "unrelated fact "+itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Remember(Entry{Kind: KindFact, Text: "the auth handler double-frees",
		Provenance: Provenance{Source: SourceHuman},
		Anchor:     Anchor{Paths: []string{"internal/auth/auth.go"}}}); err != nil {
		t.Fatal(err)
	}
	// A decision with no anchor at all: path relevance must not filter
	// it out, since unanchored decisions are usually the most relevant
	// thing in the store.
	if _, err := s.Remember(human(KindDecision, "OAuth is required everywhere.")); err != nil {
		t.Fatal(err)
	}

	p, _ := s.BuildPack(PackQuery{Paths: []string{"internal/auth/auth.go"}})
	text := p.Render()
	if !strings.Contains(text, "double-frees") {
		t.Errorf("the path-relevant fact did not make the cut:\n%s", text)
	}
	if !strings.Contains(text, "OAuth is required everywhere") {
		t.Errorf("an unanchored decision was filtered out by a path query:\n%s", text)
	}
}

func TestVerifiedOutranksAssertedWhenRoomIsShort(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	for i := 0; i < MaxPackFacts; i++ {
		if _, err := s.Remember(human(KindFact, "asserted "+itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Remember(Entry{Kind: KindFact, Text: "HEAD is abc123",
		Provenance: Provenance{Source: SourceMachine, Verified: true}}); err != nil {
		t.Fatal(err)
	}
	p, _ := s.BuildPack(PackQuery{})
	if !strings.Contains(p.Render(), "HEAD is abc123") {
		t.Error("a machine-verified fact lost its place to asserted ones")
	}
}

func TestAPackCanBeNarrowedToKinds(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	fill(t, s, KindDecision, 2, "d")
	fill(t, s, KindFact, 2, "f")
	p, _ := s.BuildPack(PackQuery{Kinds: []Kind{KindDecision}})
	if len(p.Facts) != 0 {
		t.Errorf("a decisions-only query returned %d facts", len(p.Facts))
	}
	if len(p.Decisions) != 2 {
		t.Errorf("got %d decisions", len(p.Decisions))
	}
}

func TestAnEmptyWorkspaceProducesAnEmptyPackAndNotAnError(t *testing.T) {
	isolate(t)
	p, err := openStore(t, wsA).BuildPack(PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}
	if !p.Empty() {
		t.Errorf("a workspace with no memory produced %d items", p.Len())
	}
	if p.ID == "" {
		t.Error("even an empty pack needs an id, or an approval cannot be bound to it")
	}
}
