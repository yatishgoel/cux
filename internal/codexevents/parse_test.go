package codexevents

import (
	"encoding/json"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// turn/completed is the TERMINAL notification, not the success one.
//
// It carries a status of completed, interrupted or failed, so a failed
// turn arrives under that name. This is the single most available way
// to report a failed turn as a good one, and the test states all four
// statuses rather than the one that goes wrong, so the pair "terminal"
// and "succeeded" cannot drift apart.
func TestTurnCompletedIsTerminalNotSuccessful(t *testing.T) {
	for _, tc := range []struct {
		status    string
		terminal  bool
		succeeded bool
		kind      provider.EventKind
		hasKind   bool
	}{
		{"completed", true, true, provider.TurnCompleted, true},
		{"failed", true, false, provider.TurnFailed, true},
		// Interrupted is neither a success nor a failure, and cux has no
		// neutral kind for "somebody stopped it". Reporting no kind is
		// correct; picking the nearer wrong one is not.
		{"interrupted", true, false, "", false},
		{"inProgress", false, false, "", false},
		{"somethingNew", false, false, "", false},
	} {
		e := Parse("turn/completed", raw(t, map[string]any{
			"threadId": "th-1",
			"turn":     map[string]any{"id": "tu-1", "status": tc.status},
		}))
		if e.Terminal != tc.terminal {
			t.Errorf("status %q: Terminal = %v, want %v", tc.status, e.Terminal, tc.terminal)
		}
		if got := e.Status.Succeeded(); got != tc.succeeded {
			t.Errorf("status %q: Succeeded = %v, want %v", tc.status, got, tc.succeeded)
		}
		if e.KindKnown != tc.hasKind || (tc.hasKind && e.Kind != tc.kind) {
			t.Errorf("status %q: kind = %q/%v, want %q/%v", tc.status, e.Kind, e.KindKnown, tc.kind, tc.hasKind)
		}
		if e.TurnID != "tu-1" || e.ThreadID != "th-1" {
			t.Errorf("status %q: identifiers lost: %+v", tc.status, e)
		}
	}
}

// A retryable error is progress, not failure.
//
// Upstream: "Set to true if the error is transient and the app-server
// process will automatically retry. If true, this will not interrupt a
// turn." Reporting it as a failure would have cux abandon turns that go
// on to succeed.
func TestARetryableErrorIsNotAFailure(t *testing.T) {
	e := Parse("error", raw(t, map[string]any{
		"threadId": "th-1", "turnId": "tu-1", "willRetry": true,
		"error": map[string]any{"message": "boom", "codexErrorInfo": "server_overloaded"},
	}))
	if e.Terminal {
		t.Error("a retryable error was reported as terminal")
	}
	if e.KindKnown && e.Kind == provider.TurnFailed {
		t.Error("a retryable error was reported as a turn failure")
	}
	if !e.WillRetry {
		t.Error("willRetry was not carried")
	}
	if e.ErrClass != ErrServerOverloaded {
		t.Errorf("class = %q", e.ErrClass)
	}

	// And the same error WITHOUT willRetry is a failure.
	e2 := Parse("error", raw(t, map[string]any{
		"threadId": "th-1", "turnId": "tu-1", "willRetry": false,
		"error": map[string]any{"message": "boom", "codexErrorInfo": "server_overloaded"},
	}))
	if !e2.KindKnown || e2.Kind != provider.TurnFailed {
		t.Errorf("a non-retryable error read as %q/%v", e2.Kind, e2.KindKnown)
	}
}

// Quota, transport and auth are three different answers.
//
// They drive different recovery: a quota exhaustion is a reason to
// consider another account, a network failure is a reason to wait, and
// unauthorized is neither. Upstream gives three variants, so cux never
// has to guess -- and this test exists to stop somebody collapsing them
// into "retryable".
func TestQuotaTransportAndAuthAreDistinct(t *testing.T) {
	for _, tc := range []struct {
		info                     string
		quota, transport, isAuth bool
		kindWhenFinal            provider.EventKind
	}{
		{"usage_limit_exceeded", true, false, false, provider.CapacityExhausted},
		{"session_budget_exceeded", true, false, false, provider.CapacityExhausted},
		{"http_connection_failed", false, true, false, provider.TurnFailed},
		{"response_stream_disconnected", false, true, false, provider.TurnFailed},
		{"server_overloaded", false, true, false, provider.TurnFailed},
		{"unauthorized", false, false, true, provider.TurnFailed},
		{"context_window_exceeded", false, false, false, provider.TurnFailed},
	} {
		e := Parse("error", raw(t, map[string]any{
			"threadId": "th", "turnId": "tu", "willRetry": false,
			"error": map[string]any{"codexErrorInfo": tc.info},
		}))
		if e.ErrClass.IsQuota() != tc.quota {
			t.Errorf("%s: IsQuota = %v, want %v", tc.info, e.ErrClass.IsQuota(), tc.quota)
		}
		if e.ErrClass.IsTransport() != tc.transport {
			t.Errorf("%s: IsTransport = %v, want %v", tc.info, e.ErrClass.IsTransport(), tc.transport)
		}
		if e.ErrClass.IsAuth() != tc.isAuth {
			t.Errorf("%s: IsAuth = %v, want %v", tc.info, e.ErrClass.IsAuth(), tc.isAuth)
		}
		if e.Kind != tc.kindWhenFinal {
			t.Errorf("%s: kind = %q, want %q", tc.info, e.Kind, tc.kindWhenFinal)
		}
	}
}

// A structured variant with fields is read from its object form.
func TestAnErrorVariantWithFieldsIsClassified(t *testing.T) {
	e := Parse("error", raw(t, map[string]any{
		"threadId": "th", "turnId": "tu",
		"error": map[string]any{"codexErrorInfo": map[string]any{
			"http_connection_failed": map[string]any{"httpStatusCode": 503},
		}},
	}))
	if e.ErrClass != ErrHTTPConnectionFailed {
		t.Errorf("class = %q, want http_connection_failed", e.ErrClass)
	}
}

// An error class this build does not recognise is preserved, not
// collapsed to "other".
//
// "cux does not know this class" and "Codex said other" are different
// sentences, and only one of them is a fact about Codex.
func TestAnUnrecognisedErrorClassIsPreservedNotFlattened(t *testing.T) {
	e := Parse("error", raw(t, map[string]any{
		"threadId": "th", "turnId": "tu",
		"error": map[string]any{"codexErrorInfo": "quantum_flux_exceeded"},
	}))
	if e.ErrClass != ErrUnclassified {
		t.Errorf("class = %q, want unclassified", e.ErrClass)
	}
	if e.RawErrClass != "quantum_flux_exceeded" {
		t.Errorf("the wire value was lost: %q", e.RawErrClass)
	}
	if e.ErrClass == ErrOther {
		t.Error("an unknown class was reported as Codex having said \"other\"")
	}
	// And an ABSENT class is also unclassified, with nothing invented.
	e2 := Parse("error", raw(t, map[string]any{
		"threadId": "th", "turnId": "tu", "error": map[string]any{"message": "no info"},
	}))
	if e2.ErrClass != ErrUnclassified || e2.RawErrClass != "" {
		t.Errorf("an absent class produced %q/%q", e2.ErrClass, e2.RawErrClass)
	}
}

// Upstream's own two non-turn-failing classes are mirrored.
func TestTheTwoClassesThatDoNotFailATurn(t *testing.T) {
	for _, c := range []ErrorClass{ErrThreadRollbackFailed, ErrTurnNotSteerable} {
		if c.AffectsTurn() {
			t.Errorf("%s fails a turn; upstream's affects_turn_status says it does not", c)
		}
	}
	for _, c := range []ErrorClass{ErrUsageLimitExceeded, ErrUnauthorized, ErrOther, ErrUnclassified} {
		if !c.AffectsTurn() {
			t.Errorf("%s does not fail a turn", c)
		}
	}
}

// AwaitingHuman comes from the thread's own active flags.
//
// Stated natively by the protocol, so cux never infers it from silence
// -- which matters because that state produces no token movement, and a
// watchdog reading it as a stall would be killing a runtime that is
// waiting for the user.
func TestAwaitingHumanComesFromTheThreadsOwnFlags(t *testing.T) {
	for _, flag := range []string{"waitingOnApproval", "waitingOnUserInput"} {
		e := Parse("thread/status/changed", raw(t, map[string]any{
			"threadId": "th-1",
			"status":   map[string]any{"type": "active", "activeFlags": []string{flag}},
		}))
		if !e.AwaitingHuman {
			t.Errorf("%s did not produce AwaitingHuman", flag)
		}
		if e.HumanReason != flag {
			t.Errorf("reason = %q, want %q", e.HumanReason, flag)
		}
		if !e.KindKnown || e.Kind != provider.AwaitingHuman {
			t.Errorf("%s: kind = %q", flag, e.Kind)
		}
	}
	// An active thread with NO flags is working, not waiting.
	e := Parse("thread/status/changed", raw(t, map[string]any{
		"threadId": "th-1",
		"status":   map[string]any{"type": "active", "activeFlags": []string{}},
	}))
	if e.AwaitingHuman {
		t.Error("a busy thread was reported as awaiting a human")
	}
}

// An approval REQUEST also means a person is being asked.
func TestAnApprovalRequestIsAwaitingHuman(t *testing.T) {
	for _, m := range []string{
		"item/commandExecution/requestApproval", "item/fileChange/requestApproval",
		"item/permissions/requestApproval", "item/tool/requestUserInput",
		"mcpServer/elicitation/request",
	} {
		if !IsApprovalRequest(m) {
			t.Errorf("%s is not recognised as an approval request", m)
		}
		e := Parse(m, raw(t, map[string]any{"threadId": "th-1"}))
		if !e.AwaitingHuman || e.Kind != provider.ApprovalRequested {
			t.Errorf("%s: %+v", m, e)
		}
	}
}

// An unknown notification is delivered, not dropped and not fatal.
func TestAnUnknownNotificationIsDelivered(t *testing.T) {
	e := Parse("thread/telepathy/established", raw(t, map[string]any{"threadId": "th-9"}))
	if !e.Unknown {
		t.Error("a method from a future Codex was not marked unknown")
	}
	if e.Method != "thread/telepathy/established" {
		t.Errorf("the method was lost: %q", e.Method)
	}
	if e.ThreadID != "th-9" {
		t.Errorf("identifiers were lost: %q", e.ThreadID)
	}
	if e.KindKnown {
		t.Errorf("an unknown method was given the neutral kind %q", e.Kind)
	}
	// A method 0.146.0 defines but cux has no neutral kind for is NOT
	// unknown -- otherwise the one signal meaning "Codex added
	// something" fires forty times a turn and gets ignored.
	if Parse("item/reasoning/textDelta", nil).Unknown {
		t.Error("a known 0.146.0 notification was reported as unknown")
	}
}

// A payload that will not parse still produces an event.
func TestAnUnparseablePayloadStillProducesAnEvent(t *testing.T) {
	for _, p := range []json.RawMessage{
		json.RawMessage(`{"threadId":`), json.RawMessage(`"not an object"`),
		json.RawMessage(`null`), nil,
	} {
		e := Parse("turn/completed", p)
		if e.Method != "turn/completed" {
			t.Errorf("payload %q lost the method", p)
		}
		// And nothing was invented from a payload nobody could read.
		if e.Terminal || e.Status != StatusUnknown {
			t.Errorf("payload %q produced an outcome: %+v", p, e)
		}
	}
}

// Turn tokens are not account quota.
func TestTurnTokensAreNotAccountQuota(t *testing.T) {
	// The payload shape is the one a REAL 0.146.0 server sent during
	// the first managed turn, not one written from the field names.
	// The first version of this fixture assumed a flat breakdown, the
	// parser assumed the same, and the pair agreed with each other and
	// with nothing else -- every real reading parsed as zero until a
	// live turn showed it.
	e := Parse("thread/tokenUsage/updated", raw(t, map[string]any{
		"threadId": "th", "turnId": "tu",
		"tokenUsage": map[string]any{
			"total": map[string]any{
				"totalTokens": 15, "inputTokens": 10, "cachedInputTokens": 2,
				"cacheWriteInputTokens": 0, "outputTokens": 5, "reasoningOutputTokens": 3,
			},
			"last": map[string]any{
				"totalTokens": 15, "inputTokens": 10, "cachedInputTokens": 2,
				"cacheWriteInputTokens": 0, "outputTokens": 5, "reasoningOutputTokens": 3,
			},
			"modelContextWindow": 272000,
		},
	}))
	if e.Tokens == nil {
		t.Fatal("token usage lost")
	}
	if e.Tokens.Total.TotalTokens != 15 || e.Tokens.Total.Input != 10 || e.Tokens.Total.Output != 5 {
		t.Fatalf("the breakdown did not parse: %+v", e.Tokens.Total)
	}
	if e.Tokens.ContextWindow == nil || *e.Tokens.ContextWindow != 272000 {
		t.Errorf("context window = %v", e.Tokens.ContextWindow)
	}
	if e.Kind != provider.TokenUsageUpdated {
		t.Errorf("kind = %q", e.Kind)
	}
	// The account-quota notification is a DIFFERENT kind. Conflating
	// them would have a turn's tokens read as headroom.
	q := Parse("account/rateLimits/updated", raw(t, map[string]any{}))
	if q.Kind == provider.TokenUsageUpdated {
		t.Error("account rate limits were reported as turn token usage")
	}
}
