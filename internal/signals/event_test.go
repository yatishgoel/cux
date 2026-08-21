package signals

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/inulute/cux/internal/provider"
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

// EVENTCONV-003: the conversion never produces an event Claude cannot
// emit.
//
// The mapping table and the emission table are separate declarations and
// could disagree. If they did, ToEvent would silently return ok=false
// and a signal would vanish.
func TestConversionAndEmissionTableAgree(t *testing.T) {
	for name, kind := range eventKindFor {
		if got := provider.Emits(provider.Claude, kind); got == provider.EmitNever {
			t.Errorf("signal %s maps to %s, which Claude is recorded as unable to emit", name, kind)
		}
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
