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
		// Nothing concludes a session ended, and the obvious candidate
		// would be wrong: the child process exiting is the NORMAL
		// mechanism of a swap, so "child exit means session over" would
		// fire on every rate-limit and threshold swap while the session
		// demonstrably continues under --resume.
		SessionEnded,
		// cux does not warn about approaching a limit. It compares
		// against the threshold and swaps.
		CapacityWarning,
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
	for _, kind := range []EventKind{TurnFailed, CapacityExhausted} {
		if got := Emits(Claude, kind); got != EmitInferred {
			t.Errorf("Claude %s = %v, want inferred", kind, got)
		}
	}
	for _, kind := range []EventKind{SessionStarted, PromptSubmitted, TurnCompleted} {
		if got := Emits(Claude, kind); got != EmitObserved {
			t.Errorf("Claude %s = %v, want observed", kind, got)
		}
	}
	// cux writing to itself is neither. All five producers of the
	// underlying signal are cux code paths, one of them a separate
	// process signalling a wrapper while the runtime sits idle.
	if got := Emits(Claude, SwitchRequested); got != EmitOriginated {
		t.Errorf("Claude %s = %v, want originated", SwitchRequested, got)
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
	fabricated := Event{Kind: TurnStarted, Provider: Claude}
	if err := fabricated.Valid(); err == nil {
		t.Error("an event claiming Claude observed a turn start was accepted")
	}
	// No provider.
	if err := (Event{Kind: TurnCompleted}).Valid(); err == nil {
		t.Error("an event with no provider was accepted")
	}
	// NewEvent fills the emission in from the table rather than trusting
	// a caller.
	e, err := NewEvent(Claude, CapacityExhausted, time.Now(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if e.Emission() != EmitInferred {
		t.Errorf("Emission() = %v; it must come from the provider's table", e.Emission())
	}
}

// EVENT-006: a consumer can tell which provider an event came from, and
// two providers' sessions do not collide.
func TestEventsAreProviderQualified(t *testing.T) {
	now := time.Now()
	c, err := NewEvent(Claude, TurnCompleted, now, "signal:stopped")
	if err != nil {
		t.Fatal(err)
	}
	c = c.WithSession(SessionRef{Provider: Claude, ID: "abc"})

	// Codex cannot be constructed through NewEvent — cux has no Codex
	// event source — so the collision is shown on the session keys,
	// which is where it would actually bite.
	claudeSession := SessionRef{Provider: Claude, ID: "abc"}
	codexThread := SessionRef{Provider: Codex, ID: "abc"}

	kc, err := claudeSession.Key()
	if err != nil {
		t.Fatal(err)
	}
	kx, err := codexThread.Key()
	if err != nil {
		t.Fatal(err)
	}
	if kc == kx {
		t.Fatalf("claude session abc and codex thread abc share the key %q", kc)
	}
	if c.Session.Provider != Claude {
		t.Errorf("event session provider = %q", c.Session.Provider)
	}
	if c.Provider != Claude {
		t.Errorf("event provider = %q", c.Provider)
	}
}

// EVENT-007: Codex's absences are as informative as Claude's.
//
// Codex has no mid-turn failure hook, so TurnFailed cannot be observed
// the way Claude's is; and nothing on either side detects a stalled
// connection, which is why that kind is named but emitted by no one.
func TestCodexProducesNothingAndAgreesWithItsCapabilities(t *testing.T) {
	for _, kind := range AllEventKinds() {
		if got := Emits(Codex, kind); got != EmitNever {
			t.Errorf("Emits(codex, %s) = %v; cux has no Codex event source at all", kind, got)
		}
	}

	// The contradiction this replaced: an earlier version listed every
	// Codex kind as observed on the strength of Codex's protocol, while
	// the capability model fifty lines away deliberately marks the same
	// things runtime-probed rather than supported. A consumer would have
	// got opposite answers from Capabilities and from Emits.
	caps := Capabilities(Codex)
	if caps.Has(TypedEvents) {
		t.Fatal("premise changed: Codex now reports TypedEvents as supported")
	}
	if Emits(Codex, TurnStarted) != EmitNever {
		t.Error("Emits says Codex produces turn starts while Capabilities says its event stream is unprobed")
	}

	// Neither provider detects a stalled connection.
	for _, id := range All() {
		if Emits(id, ConnectionStalled) != EmitNever {
			t.Errorf("%s claims to detect a stalled connection; neither does", id)
		}
	}
}

// EVENT-008: cux produces exactly the kinds the signal bus can deliver.
//
// The test coupled to real code, and the one that would have caught two
// wrong classifications the rest of the suite could not see.
//
// Every other test here compares a table to a longhand restatement of
// itself, so a table that is entirely fiction passes. This one asserts
// the Claude emission table against the SIGNAL NAMES — a set defined in
// another package by what cux actually writes. A kind cux records itself
// as producing but has no signal for fails, which is how SessionEnded
// (nothing concludes it) and CapacityWarning (cux swaps rather than
// warning) were caught.
func TestClaudeEmitsExactlyWhatTheSignalBusDelivers(t *testing.T) {
	// Kinds the conversion produces, kept in sync by
	// TestConversionCoversEverySignal in internal/signals.
	produced := map[EventKind]bool{
		SessionStarted:    true,
		PromptSubmitted:   true,
		TurnCompleted:     true,
		CapacityExhausted: true,
		TurnFailed:        true,
		SwitchRequested:   true,
	}

	for _, kind := range AllEventKinds() {
		emits := Emits(Claude, kind) != EmitNever
		if emits && !produced[kind] {
			t.Errorf("Claude is recorded as producing %s, but nothing delivers it", kind)
		}
		if !emits && produced[kind] {
			t.Errorf("%s is delivered but Claude is recorded as unable to produce it", kind)
		}
	}
}

// EVENT-009: AllEventKinds lists every kind any provider is recorded as
// producing.
//
// AllEventKinds is hand-maintained, and tests that iterate it silently
// stop covering a kind that was added to a table but not to the slice.
func TestAllEventKindsIsComplete(t *testing.T) {
	listed := map[EventKind]bool{}
	for _, k := range AllEventKinds() {
		if listed[k] {
			t.Errorf("%s appears twice in AllEventKinds", k)
		}
		listed[k] = true
	}
	for _, id := range All() {
		for _, k := range AllEventKinds() {
			_ = Emits(id, k)
		}
	}
	for k := range claudeEmissions {
		if !listed[k] {
			t.Errorf("%s is in the Claude table but missing from AllEventKinds", k)
		}
	}
	for k := range codexEmissions {
		if !listed[k] {
			t.Errorf("%s is in the Codex table but missing from AllEventKinds", k)
		}
	}
}
