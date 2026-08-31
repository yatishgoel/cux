package handoff

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

func envelopeFor(t *testing.T, a Asserted) Envelope {
	t.Helper()
	v := Verified{
		Workspace:      work.WorkspaceRef{ID: "r000000000000001", Root: "/repo", Remote: "github.com/acme/repo", Git: true},
		Branch:         "main",
		Head:           "abc123",
		SourceProvider: provider.Claude,
		SourceSession:  provider.SessionRef{Provider: provider.Claude, ID: "sess-1"},
		CapturedAt:     time.Now().UTC(),
	}
	e, err := Build("work-1", v, a)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return e
}

func packWith(t *testing.T, decisions ...string) memory.Pack {
	t.Helper()
	var p memory.Pack
	items := make([]memory.PackItem, 0, len(decisions))
	for i, d := range decisions {
		items = append(items, memory.PackItem{
			ID: "m-" + string(rune('a'+i)), Text: d,
			Source: memory.SourceHuman, Freshness: memory.FreshCurrent,
		})
	}
	p = memory.Pack{
		Version:   memory.PackVersion,
		Workspace: work.WorkspaceRef{ID: "r000000000000001", Root: "/repo", Remote: "github.com/acme/repo", Git: true},
		Decisions: items,
	}
	return p
}

func TestAnEnvelopeKeepsProjectMemoryApartFromWhatASessionClaims(t *testing.T) {
	e := envelopeFor(t, Asserted{
		Objective: "fix the retry path",
		Decisions: []string{"I think we should use exponential backoff."},
	})
	withMem, err := e.WithMemory(packWith(t, "The project uses linear backoff, decided in #42."))
	if err != nil {
		t.Fatalf("WithMemory: %v", err)
	}

	// Serialised, the two live in different places. A receiver that
	// cannot separate them will weight a session's guess like a
	// project decision.
	b, err := json.Marshal(withMem)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["memory"]; !ok {
		t.Fatal("the pack did not survive serialisation")
	}
	if strings.Contains(string(raw["asserted"]), "linear backoff") {
		t.Error("project memory leaked into the asserted half")
	}
	if strings.Contains(string(raw["memory"]), "exponential backoff") {
		t.Error("a session's claim leaked into the project memory half")
	}

	summary := withMem.Summary()
	if !strings.Contains(summary, "PROJECT MEMORY") {
		t.Errorf("the preview does not show the pack:\n%s", summary)
	}
	if !strings.Contains(summary, "linear backoff") {
		t.Error("the preview summarises the pack instead of showing it; " +
			"a user cannot approve content they cannot see")
	}
}

// An envelope with no memory serialises without the key.
func TestAnEnvelopeWithoutMemoryDoesNotClaimAnEmptyProject(t *testing.T) {
	e := envelopeFor(t, Asserted{Objective: "x"})
	b, _ := json.Marshal(e)
	if strings.Contains(string(b), `"memory"`) {
		t.Errorf("an envelope with no pack still carries a memory key: %s", b)
	}
}

// Adding a pack changes the envelope's identity.
func TestAddingMemoryInvalidatesAnEarlierApproval(t *testing.T) {
	e := envelopeFor(t, Asserted{Objective: "x"})
	before := e.ID
	withMem, err := e.WithMemory(packWith(t, "something the user never saw"))
	if err != nil {
		t.Fatalf("WithMemory: %v", err)
	}
	if withMem.ID == before {
		t.Fatal("the envelope kept its id after gaining a pack; an approval given " +
			"for the version without project memory would carry over to one that " +
			"sends it across a vendor boundary")
	}
	if !withMem.Matches() {
		t.Error("the envelope does not match its own recomputed id")
	}
}

// §28: previewing must not write.
func TestBuildingAndPreviewingAnEnvelopeIsPure(t *testing.T) {
	a := Asserted{
		Decisions:         []string{"we chose Postgres"},
		NegativeKnowledge: []string{"Redis needs a server the harness cannot assume"},
	}
	first := envelopeFor(t, a)
	p, _ := first.Candidates()
	// Called repeatedly, as a preview loop would.
	for i := 0; i < 5; i++ {
		_ = first.Summary()
		got, _ := first.Candidates()
		if len(got[memory.KindDecision]) != len(p[memory.KindDecision]) {
			t.Fatal("Candidates is not stable across calls")
		}
	}
	if !first.Matches() {
		t.Error("previewing changed the envelope")
	}
}

func TestCandidatesCoverTheAssertedHalfAndNotTheVerifiedOne(t *testing.T) {
	e := envelopeFor(t, Asserted{
		Objective:         "fix the retry path",
		Decisions:         []string{"treat 409 as idempotent success"},
		NegativeKnowledge: []string{"retrying without a jitter stampedes the API"},
		OpenQuestions:     []string{"does the same hold for 429?"},
		NextActions:       []string{"add the jitter"},
	})
	p, prov := e.Candidates()

	for kind, want := range map[memory.Kind]string{
		memory.KindDecision:     "409",
		memory.KindNegative:     "stampedes",
		memory.KindOpenQuestion: "429",
		memory.KindNextAction:   "jitter",
	} {
		if len(p[kind]) != 1 || !strings.Contains(p[kind][0], want) {
			t.Errorf("%s candidates = %v", kind, p[kind])
		}
	}
	// The verified half describes a moment on one machine, not the
	// project. Storing it durably is the runtime noise §25 rules out.
	flat := strings.Join(append(append([]string{}, p[memory.KindFact]...), p[memory.KindConstraint]...), " ")
	for _, banned := range []string{"abc123", "main", "sess-1"} {
		if strings.Contains(flat, banned) {
			t.Errorf("the verified half was mined into memory: %q appears in %v", banned, flat)
		}
	}
	// And the objective is a work item's, not a durable project fact.
	for _, list := range p {
		for _, s := range list {
			if strings.Contains(s, "fix the retry path") {
				t.Error("the objective became a candidate memory entry")
			}
		}
	}

	if prov.Source != memory.SourceHandoff {
		t.Errorf("provenance source = %q, want handoff", prov.Source)
	}
	if prov.Verified {
		t.Error("candidates from a handoff claim to be verified")
	}
	if prov.EnvelopeID != e.ID || prov.WorkID != "work-1" {
		t.Errorf("provenance does not point back at the envelope: %+v", prov)
	}
	if prov.Session.ID != "sess-1" {
		t.Errorf("provenance lost the source session: %+v", prov.Session)
	}
}

func TestAnEmptyEnvelopeProposesNothing(t *testing.T) {
	e := envelopeFor(t, Asserted{Objective: "just carrying on"})
	p, _ := e.Candidates()
	for kind, list := range p {
		if len(list) != 0 {
			t.Errorf("%s proposed %v from an envelope with no asserted knowledge", kind, list)
		}
	}
}
