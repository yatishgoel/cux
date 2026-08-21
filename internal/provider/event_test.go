package provider

import (
	"testing"
	"time"
)

// EVENT-001: the events Claude cannot produce are recorded as never,
// not merely as absent-so-far.
//
// The core of the model. A complete-looking event list that every
// provider nominally supports, with gaps filled by whatever is nearest,
// is worse than an incomplete one — a consumer cannot tell a real
// observation from a stand-in.
func TestClaudeCannotEmitTheEventsItHasNoSourceFor(t *testing.T) {
	for _, kind := range []EventKind{
		TurnStarted,
		AwaitingHuman,
		TokenUsageUpdated,
		SubagentStarted,
		SubagentStopped,
		ApprovalRequested,
		ConnectionStalled,
	} {
		t.Run(string(kind), func(t *testing.T) {
			if got := Emits(Claude, kind); got != EmitNever {
				t.Fatalf("Claude %s = %v, want never", kind, got)
			}
			if _, err := NewEvent(Claude, kind, time.Now(), "test"); err == nil {
				t.Fatalf("a %s event was constructible for Claude", kind)
			}
		})
	}
}

// EVENT-002: the near-miss must not be promoted.
//
// cux tracks a StartsTurn flag and the wrapper keeps a turnInFlight bit
// from it, which makes TurnStarted look available. It is not: the flag
// means "the hook did not handle this prompt itself" — a prediction made
// at prompt-submit time, before the model sees anything, falsified by a
// permission denial or an escape keypress and never corrected.
//
// Likewise idle time must not become AwaitingHuman: it is clock
// arithmetic that cannot distinguish a session parked at an empty prompt
// from one whose turn died without a Stop.
func TestNearMissesAreNotPromotedToRealEvents(t *testing.T) {
	if Emits(Claude, TurnStarted) != EmitNever {
		t.Error("TurnStarted is available for Claude; StartsTurn is a prediction, not an observation")
	}
	if Emits(Claude, AwaitingHuman) != EmitNever {
		t.Error("AwaitingHuman is available for Claude; idle time is not presence")
	}
	// PromptSubmitted IS available — the point is that it is a different
	// event, not a weaker TurnStarted.
	if Emits(Claude, PromptSubmitted) != EmitObserved {
		t.Error("PromptSubmitted should be observed for Claude")
	}
}

// EVENT-003: an inferred event is marked inferred.
//
// The difference is invisible at the point of consumption and material
// to what a consumer may do. cux's CapacityExhausted for Claude comes
// from matching prose against a substring list — the same mechanism that
// once matched "concurrent subagent limit reached" and restarted healthy
// sessions.
func TestJudgementsAreMarkedInferred(t *testing.T) {
	for _, kind := range []EventKind{TurnFailed, CapacityExhausted, CapacityWarning, SessionEnded} {
		if got := Emits(Claude, kind); got != EmitInferred {
			t.Errorf("Claude %s = %v, want inferred", kind, got)
		}
	}
	for _, kind := range []EventKind{SessionStarted, PromptSubmitted, TurnCompleted, SwitchRequested} {
		if got := Emits(Claude, kind); got != EmitObserved {
			t.Errorf("Claude %s = %v, want observed", kind, got)
		}
	}
}

// EVENT-004: an unknown provider emits nothing, and the zero emission is
// never.
func TestUnknownProviderEmitsNothing(t *testing.T) {
	for _, id := range []ID{Unknown, ID("gemini")} {
		for _, kind := range AllEventKinds() {
			if got := Emits(id, kind); got != EmitNever {
				t.Errorf("Emits(%q, %s) = %v", id, kind, got)
			}
		}
	}
	var zero Emission
	if zero != EmitNever {
		t.Error("the zero emission is not never")
	}
	if Emits(Claude, EventKind("invented")) != EmitNever {
		t.Error("an unknown kind is emittable")
	}
}

// EVENT-005: an event must name a provider and a kind it can produce.
//
// Event has exported fields, so a literal can claim anything. Valid is
// what a consumer checks, and NewEvent is what looks the emission up
// rather than letting a caller assert it.
func TestFabricatedEventsAreRefused(t *testing.T) {
	// Claims an observation Claude cannot make.
	fabricated := Event{Kind: TurnStarted, Provider: Claude, Emission: EmitObserved}
	if err := fabricated.Valid(); err == nil {
		t.Error("an event claiming Claude observed a turn start was accepted")
	}
	// No provider.
	if err := (Event{Kind: TurnCompleted, Emission: EmitObserved}).Valid(); err == nil {
		t.Error("an event with no provider was accepted")
	}
	// NewEvent fills the emission in from the table rather than trusting
	// a caller.
	e, err := NewEvent(Claude, CapacityExhausted, time.Now(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if e.Emission != EmitInferred {
		t.Errorf("NewEvent set emission %v; it must come from the provider's table", e.Emission)
	}
}

// EVENT-006: a consumer can tell which provider an event came from, and
// two providers' sessions do not collide.
func TestEventsAreProviderQualified(t *testing.T) {
	c, err := NewEvent(Claude, TurnCompleted, time.Now(), "signal:stopped")
	if err != nil {
		t.Fatal(err)
	}
	c = c.WithSession(SessionRef{Provider: Claude, ID: "abc"})

	x, err := NewEvent(Codex, TurnCompleted, time.Now(), "notification")
	if err != nil {
		t.Fatal(err)
	}
	x = x.WithSession(SessionRef{Provider: Codex, ID: "abc"})

	if c.Provider == x.Provider {
		t.Fatal("two providers' events are indistinguishable")
	}
	kc, err := c.Session.Key()
	if err != nil {
		t.Fatal(err)
	}
	kx, err := x.Session.Key()
	if err != nil {
		t.Fatal(err)
	}
	if kc == kx {
		t.Fatalf("claude session abc and codex thread abc share the key %q", kc)
	}
}

// EVENT-007: Codex's absences are as informative as Claude's.
//
// Codex has no mid-turn failure hook, so TurnFailed cannot be observed
// the way Claude's is; and nothing on either side detects a stalled
// connection, which is why that kind is named but emitted by no one.
func TestCodexAbsencesAreRecorded(t *testing.T) {
	if Emits(Codex, TurnFailed) != EmitNever {
		t.Error("Codex claims to observe turn failure; it has no mid-turn failure hook")
	}
	for _, id := range All() {
		if Emits(id, ConnectionStalled) != EmitNever {
			t.Errorf("%s claims to detect a stalled connection; neither provider does", id)
		}
	}
	// And the asymmetry that motivates the whole vocabulary.
	for _, kind := range []EventKind{TurnStarted, AwaitingHuman, TokenUsageUpdated, SubagentStarted} {
		if Emits(Claude, kind) != EmitNever || Emits(Codex, kind) != EmitObserved {
			t.Errorf("%s should be Codex-only: claude=%v codex=%v", kind, Emits(Claude, kind), Emits(Codex, kind))
		}
	}
}

// EVENT-008: an inferred event cannot be relabelled as observed.
//
// The upgrade direction is the dangerous one — it is how a judgement
// comes to be trusted as a report. Valid checks the claimed emission
// against the provider's own table rather than against itself, which is
// the only way to catch it.
func TestInferredEventCannotBeRelabelledObserved(t *testing.T) {
	upgraded := Event{
		Kind:     CapacityExhausted,
		Provider: Claude,
		Emission: EmitObserved, // it is inferred
	}
	if err := upgraded.Valid(); err == nil {
		t.Fatal("an inferred event relabelled as observed was accepted")
	}

	// The downgrade direction is refused too — an event that understates
	// its own provenance is still a claim the table disagrees with.
	downgraded := Event{Kind: TurnCompleted, Provider: Claude, Emission: EmitInferred}
	if err := downgraded.Valid(); err == nil {
		t.Fatal("an observed event relabelled as inferred was accepted")
	}
}
