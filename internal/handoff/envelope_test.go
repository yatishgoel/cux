package handoff

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func nowForTest() time.Time { return time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC) }

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An envelope cux did not capture is refused.
//
// §48: a model saying "HEAD is abc" does not make it so. The verified
// half exists to be machine-captured, and an envelope whose verified
// half was never captured has no verified half at all.
func TestAnUncapturedVerifiedHalfIsRefused(t *testing.T) {
	_, err := Build("w1", Verified{Branch: "main", Head: "abc"}, Asserted{})
	if err == nil {
		t.Fatal("an envelope with an uncaptured verified half was built")
	}
	if !strings.Contains(err.Error(), "machine-captured") {
		t.Errorf("the refusal does not say why: %v", err)
	}
}

// The id binds a preview to an execution.
//
// An envelope approved in a preview and mutated before execution has a
// different content hash, so the approval no longer applies.
func TestTheIdBindsThePreviewToTheExecution(t *testing.T) {
	e, err := Build("w1", Verified{CapturedAt: nowForTest(), Branch: "main"},
		Asserted{Objective: "do the thing"})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Matches() {
		t.Fatal("a freshly built envelope does not match its own id")
	}

	// Mutate anything at all.
	tampered := e
	tampered.Asserted.Objective = "do a different thing"
	if tampered.Matches() {
		t.Error("a tampered envelope still matches the approved id")
	}
	// Including the verified half.
	tampered2 := e
	tampered2.Verified.Head = "deadbeef"
	if tampered2.Matches() {
		t.Error("a tampered verified half still matches the approved id")
	}
	// And the id is stable for identical content.
	again, err := Build("w1", Verified{CapturedAt: nowForTest(), Branch: "main"},
		Asserted{Objective: "do the thing"})
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != e.ID {
		t.Errorf("identical content hashed differently: %s vs %s", e.ID, again.ID)
	}
}

// An envelope is bounded.
//
// §20: without limits the objective becomes a design document and the
// decisions become the conversation, and cux ships across a vendor
// boundary exactly the content it promised not to.
func TestAnEnvelopeIsBounded(t *testing.T) {
	v := Verified{CapturedAt: nowForTest()}
	if _, err := Build("w1", v, Asserted{Objective: strings.Repeat("x", MaxObjective+1)}); !errors.Is(err, ErrTooLarge) {
		t.Error("an oversized objective was accepted")
	}
	many := make([]string, MaxItems+1)
	for i := range many {
		many[i] = "a decision"
	}
	if _, err := Build("w1", v, Asserted{Decisions: many}); !errors.Is(err, ErrTooLarge) {
		t.Error("too many decisions were accepted")
	}
	if _, err := Build("w1", v, Asserted{NextActions: []string{strings.Repeat("x", MaxItemLength+1)}}); !errors.Is(err, ErrTooLarge) {
		t.Error("an oversized entry was accepted")
	}
}

// The preview keeps verified and asserted visually apart.
//
// The whole point of separating them is lost if the summary runs them
// together: a reviewer skimming it must be able to see which half git
// vouched for.
func TestThePreviewSeparatesVerifiedFromAsserted(t *testing.T) {
	e, err := Build("w1",
		Verified{CapturedAt: nowForTest(), Branch: "main", Head: "abc123def456", Dirty: true,
			ChangedFiles: []string{"a.go"}},
		Asserted{Objective: "an objective", Decisions: []string{"a decision"}})
	if err != nil {
		t.Fatal(err)
	}
	s := e.Summary()
	vi, ai := strings.Index(s, "VERIFIED"), strings.Index(s, "ASSERTED")
	if vi < 0 || ai < 0 {
		t.Fatalf("the preview does not label its halves:\n%s", s)
	}
	if vi > ai {
		t.Error("asserted context is presented before verified facts")
	}
	if !strings.Contains(s, "not verified") {
		t.Error("the preview does not say the asserted half is unverified")
	}
	// Changed files are counted, not listed with contents.
	if !strings.Contains(s, "paths only") {
		t.Error("the preview does not say file contents are excluded")
	}
}

// No credential-shaped field exists in the serialised envelope.
func TestTheSerialisedEnvelopeHasNoCredentialFields(t *testing.T) {
	e, err := Build("w1", Verified{CapturedAt: nowForTest()}, Asserted{})
	if err != nil {
		t.Fatal(err)
	}
	s := mustJSON(t, e)
	for _, forbidden := range []string{"access_token", "refresh_token", "authorization", "password", "apiKey"} {
		if strings.Contains(strings.ToLower(s), forbidden) {
			t.Errorf("the envelope shape includes %q: %s", forbidden, s)
		}
	}
}
