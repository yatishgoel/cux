package signals

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

func ctx() EventContext {
	return EventContext{
		Session: provider.SessionRef{Provider: provider.Claude, ID: "sess-1"},
		Account: provider.AccountRef{Provider: provider.Claude, AccountID: "u1", WorkspaceID: "o1", Email: "a@x.test"},
	}
}

// EVENTCONV-001: every signal converts to the neutral kind it means, not
// the one it is named after.
//
// The pairs are not obvious from the names — Stopped is TurnCompleted,
// RateLimited is CapacityExhausted — which is why the mapping is a table
// and why it is asserted rather than left to be read.
func TestEverySignalConvertsToTheKindItMeans(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name Name
		body []byte
		want provider.EventKind
	}{
		{SessionStarted, mustJSON(t, SessionStartedPayload{SessionID: "s", Timestamp: now}), provider.SessionStarted},
		{PromptSubmitted, mustJSON(t, PromptSubmittedPayload{Timestamp: now, StartsTurn: true}), provider.PromptSubmitted},
		{Stopped, mustJSON(t, StoppedPayload{SessionID: "s", Timestamp: now}), provider.TurnCompleted},
		{RateLimited, mustJSON(t, RateLimitedPayload{Timestamp: now}), provider.CapacityExhausted},
		{TurnFailed, mustJSON(t, TurnFailedPayload{Timestamp: now}), provider.TurnFailed},
		{SwitchRequested, mustJSON(t, SwitchRequestedPayload{Timestamp: now}), provider.SwitchRequested},
	}
	for _, c := range cases {
		t.Run(string(c.name), func(t *testing.T) {
			e, ok := ToEvent(c.name, c.body, ctx())
			if !ok {
				t.Fatalf("%s did not convert", c.name)
			}
			if e.Kind != c.want {
				t.Fatalf("%s -> %s, want %s", c.name, e.Kind, c.want)
			}
			if err := e.Valid(); err != nil {
				t.Fatalf("%s produced an invalid event: %v", c.name, err)
			}
			if e.Provider != provider.Claude {
				t.Errorf("event provider = %q", e.Provider)
			}
			if e.Source == "" {
				t.Error("event carries no source")
			}
		})
	}
}

// EVENTCONV-002: StartsTurn does not become TurnStarted.
//
// The single most important assertion in this file. The flag is right
// there in the payload and the kind is right there in the vocabulary,
// and joining them would hand consumers a turn-start that fires before
// the model has seen anything and is never retracted when the turn does
// not happen.
func TestStartsTurnDoesNotBecomeTurnStarted(t *testing.T) {
	now := time.Now().UTC()
	for _, starts := range []bool{true, false} {
		body := mustJSON(t, PromptSubmittedPayload{Timestamp: now, StartsTurn: starts})
		e, ok := ToEvent(PromptSubmitted, body, ctx())
		if !ok {
			t.Fatal("prompt-submitted did not convert")
		}
		if e.Kind == provider.TurnStarted {
			t.Fatalf("StartsTurn=%v became TurnStarted", starts)
		}
		if e.Kind != provider.PromptSubmitted {
			t.Fatalf("StartsTurn=%v produced %s", starts, e.Kind)
		}
	}
	// And no conversion anywhere produces one.
	for name := range eventKindFor {
		if eventKindFor[name] == provider.TurnStarted {
			t.Errorf("%s maps to TurnStarted, which Claude cannot observe", name)
		}
	}
}

// EVENTCONV-003: the conversion covers every signal, and only kinds
// Claude is recorded as producing.
//
// The earlier version asserted only that each mapped kind was not
// EmitNever — satisfied by ANY mapping into Claude's non-never kinds, so
// Stopped -> SessionStarted would have passed. It also never checked the
// converse, so deleting a row made a live signal silently stop
// converting while the test stayed green.
//
// Both directions now. The signal name set is the coupling: it is
// defined by what cux actually writes, so a signal added without a
// mapping fails here rather than vanishing at runtime.
func TestConversionCoversEverySignal(t *testing.T) {
	all := []Name{SessionStarted, Stopped, RateLimited, SwitchRequested, TurnFailed, PromptSubmitted}

	for _, name := range all {
		kind, ok := eventKindFor[name]
		if !ok {
			t.Errorf("signal %s has no neutral kind; it would silently stop converting", name)
			continue
		}
		if provider.Emits(provider.Claude, kind) == provider.EmitNever {
			t.Errorf("signal %s maps to %s, which Claude is recorded as unable to produce", name, kind)
		}
	}
	if len(eventKindFor) != len(all) {
		t.Errorf("the mapping has %d entries for %d signals", len(eventKindFor), len(all))
	}

	// No two signals may collapse onto one kind: that would make the
	// events indistinguishable at exactly the point a consumer acts.
	seen := map[provider.EventKind]Name{}
	for _, name := range all {
		kind := eventKindFor[name]
		if prev, dup := seen[kind]; dup {
			t.Errorf("%s and %s both map to %s", prev, name, kind)
		}
		seen[kind] = name
	}
}

// EVENTCONV-004: identity the payloads do not carry comes from the
// consumer, and is preserved.
//
// No signal carries an account and four of six carry no session, so both
// are supplied at read time.
func TestSuppliedIdentityIsPreserved(t *testing.T) {
	now := time.Now().UTC()
	e, ok := ToEvent(RateLimited, mustJSON(t, RateLimitedPayload{Timestamp: now}), ctx())
	if !ok {
		t.Fatal("rate-limited did not convert")
	}
	if e.Session.ID != "sess-1" || e.Session.Provider != provider.Claude {
		t.Errorf("session = %+v", e.Session)
	}
	if e.Account.AccountID != "u1" || e.Account.WorkspaceID != "o1" {
		t.Errorf("account = %+v", e.Account)
	}

	// With no context supplied the event is still valid — legitimately
	// unattributed rather than wrongly attributed.
	bare, ok := ToEvent(RateLimited, mustJSON(t, RateLimitedPayload{Timestamp: now}), EventContext{})
	if !ok {
		t.Fatal("conversion requires a context it should not")
	}
	if err := bare.Valid(); err != nil {
		t.Fatalf("an unattributed event is invalid: %v", err)
	}
}

// EVENTCONV-005: the hook's own timestamp is used, not the read time.
//
// Every payload carries the moment its hook fired and nothing has ever
// read it — the wrapper stamps time.Now() at consumption instead. The
// neutral event is the first thing to use it, and the difference matters
// because consumption can be a poll tick or more later.
func TestHookTimestampIsCarriedNotTheReadTime(t *testing.T) {
	fired := time.Now().UTC().Add(-42 * time.Second)
	e, ok := ToEvent(Stopped, mustJSON(t, StoppedPayload{SessionID: "s", Timestamp: fired}), ctx())
	if !ok {
		t.Fatal("stopped did not convert")
	}
	if !e.At.Equal(fired) {
		t.Fatalf("At = %v, want the hook's timestamp %v", e.At, fired)
	}
}

// EVENTCONV-006: an unrecognised signal does not become a zero event.
func TestUnknownSignalDoesNotConvert(t *testing.T) {
	if _, ok := ToEvent(Name("invented"), nil, ctx()); ok {
		t.Fatal("an unrecognised signal converted")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// EVENTCONV-007: the payload fields a consumer needs are carried.
//
// The conversion originally kept only the timestamp. Four of the dropped
// fields are read by wrapper.step today — the switch target, the
// classifier's prose behind an inferred event, and the StartsTurn flag
// that is the sole input to idle migration — so Phase 5 could not have
// consumed events without re-reading the signal file it had just
// converted.
func TestLoadBearingPayloadFieldsAreCarried(t *testing.T) {
	now := time.Now().UTC()

	sw, ok := ToEvent(SwitchRequested, mustJSON(t, SwitchRequestedPayload{Target: "2", Timestamp: now}), ctx())
	if !ok {
		t.Fatal("switch-requested did not convert")
	}
	if sw.Target != "2" {
		t.Errorf("Target = %q; it is the entire content of a switch request", sw.Target)
	}

	rl, ok := ToEvent(RateLimited, mustJSON(t, RateLimitedPayload{Message: "usage limit reached", Timestamp: now}), ctx())
	if !ok {
		t.Fatal("rate-limited did not convert")
	}
	if rl.Detail != "usage limit reached" {
		t.Errorf("Detail = %q; an inferred event without its evidence cannot be weighed", rl.Detail)
	}

	for _, starts := range []bool{true, false} {
		ps, ok := ToEvent(PromptSubmitted, mustJSON(t, PromptSubmittedPayload{StartsTurn: starts, Timestamp: now}), ctx())
		if !ok {
			t.Fatal("prompt-submitted did not convert")
		}
		if ps.Dispatched != starts {
			t.Errorf("Dispatched = %v, want %v", ps.Dispatched, starts)
		}
	}

	for _, src := range []string{"resume", "startup"} {
		ss, ok := ToEvent(SessionStarted, mustJSON(t, SessionStartedPayload{SessionID: "s", Source: src, Timestamp: now}), ctx())
		if !ok {
			t.Fatal("session-started did not convert")
		}
		if want := src == "resume"; ss.Resumed != want {
			t.Errorf("Source=%q gave Resumed=%v", src, ss.Resumed)
		}
	}
}

// EVENTCONV-008: an undecodable payload does not become an event dated
// year one.
//
// The timestamp helper's failure return used to be discarded, so a
// malformed or truncated signal produced At = 0001-01-01. Any consumer
// computing an age from that gets two millennia and fires every
// staleness and idle threshold at once — the opposite of the rule
// applied everywhere else, that an unverifiable reading means do
// nothing.
func TestUndecodablePayloadDoesNotBecomeAZeroDatedEvent(t *testing.T) {
	for _, body := range [][]byte{
		[]byte("{not json"),
		[]byte(`{"timestamp":`),
		[]byte(`["an array"]`),
	} {
		e, ok := ToEvent(Stopped, body, ctx())
		if ok {
			t.Fatalf("an undecodable payload converted, dated %v", e.At)
		}
	}

	// A zero-byte marker decodes to a zero payload, which NewEvent
	// refuses for having no timestamp rather than accepting year one.
	if _, ok := ToEvent(Stopped, nil, ctx()); ok {
		t.Error("a zero-byte marker produced an event with no timestamp")
	}
}

// EVENT-SESSION: the session comes from the payload, not the consumer.
//
// Phase 4 had this backwards: Event.Session was taken from the
// EventContext the consumer supplied. But at the moment the supervisor
// consumes session-started, the id is precisely what it does NOT know —
// it is learning it from that payload. Taking the context's session
// there overwrites what was just learned with what was already believed,
// and every swap relaunches into a fresh session, discarding the
// conversation.
func TestPayloadSessionOutranksTheContextSession(t *testing.T) {
	believed := provider.SessionRef{Provider: provider.Claude, ID: "what-cux-believed"}
	ctx := EventContext{Session: believed}

	for _, c := range []struct {
		name Name
		body any
	}{
		{SessionStarted, SessionStartedPayload{SessionID: "learned-from-hook", Timestamp: time.Now().UTC()}},
		{Stopped, StoppedPayload{SessionID: "learned-from-hook", Timestamp: time.Now().UTC()}},
	} {
		b, err := json.Marshal(c.body)
		if err != nil {
			t.Fatal(err)
		}
		e, ok := ToEvent(c.name, b, ctx)
		if !ok {
			t.Fatalf("%s did not convert", c.name)
		}
		if e.Session.ID != "learned-from-hook" {
			t.Errorf("%s: session = %q, want the payload's", c.name, e.Session.ID)
		}
		if e.Session.Provider != provider.Claude {
			t.Errorf("%s: session provider = %q", c.name, e.Session.Provider)
		}
	}

	// The four payloads that carry no session still take the consumer's,
	// which is the only thing available and is legitimately what it
	// believes.
	b, err := json.Marshal(RateLimitedPayload{Timestamp: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	e, ok := ToEvent(RateLimited, b, ctx)
	if !ok {
		t.Fatal("rate-limited did not convert")
	}
	if e.Session != believed {
		t.Errorf("session = %+v, want the context's %+v", e.Session, believed)
	}
}

// The intercepted prompt survives conversion. It is the entire
// difference between "the user asked to switch" and "cux took the user's
// prompt away and owes it back".
func TestSwitchRequestCarriesItsResumePrompt(t *testing.T) {
	b, err := json.Marshal(SwitchRequestedPayload{
		Target:        "b@x.test",
		ResumeMessage: "carry on with the migration",
		Timestamp:     time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	e, ok := ToEvent(SwitchRequested, b, EventContext{})
	if !ok {
		t.Fatal("did not convert")
	}
	if e.ResumePrompt != "carry on with the migration" {
		t.Errorf("ResumePrompt = %q; the user's prompt was dropped", e.ResumePrompt)
	}
	if e.Target != "b@x.test" {
		t.Errorf("Target = %q", e.Target)
	}
	// Not folded into Detail: one is prose for a human, the other is
	// input to replay into a model.
	if e.Detail != "" {
		t.Errorf("Detail = %q, want empty", e.Detail)
	}
}

// ToObservation reports presence even when the payload will not parse,
// which ToEvent alone cannot express.
func TestToObservationSeparatesPresenceFromPayload(t *testing.T) {
	obs, ok := ToObservation(Stopped, []byte("{not json"), EventContext{})
	if !ok {
		t.Fatal("an unreadable stop was discarded entirely")
	}
	if obs.Kind != provider.TurnCompleted {
		t.Errorf("kind = %v", obs.Kind)
	}
	if obs.Decoded {
		t.Error("reported as decoded")
	}

	b, err := json.Marshal(StoppedPayload{SessionID: "s", Timestamp: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	obs, ok = ToObservation(Stopped, b, EventContext{})
	if !ok || !obs.Decoded || obs.Event.Session.ID != "s" {
		t.Errorf("a good payload did not decode: %+v", obs)
	}
}
