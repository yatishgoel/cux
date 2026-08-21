package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/history"
	"github.com/inulute/cux/internal/paths"
	"github.com/inulute/cux/internal/signals"
	"github.com/inulute/cux/internal/store"
	"github.com/inulute/cux/internal/usage"
)

// Characterization tests for the Claude failure classifier, covering the
// tiers apifailure_test.go does not already exercise.
//
// The classifier is the single most provider-specific piece of cux: it
// is pure natural-language matching over Claude Code's prose. The Phase 0
// report found Codex replaces it with a typed enum, so these tests exist
// to pin exactly which inputs produce which signal today, before any
// event-model generalisation.

// ---------------------------------------------------------------------
// Tier coverage
// ---------------------------------------------------------------------

// CLASS-001: the classification tiers, positive and negative.
func TestClassifyFailureTierBoundaries(t *testing.T) {
	cases := []struct {
		name string
		in   rateLimitHookInput
		want signals.Name
		why  string
	}{
		{
			name: "strong prose fires on ANY event, no context word needed",
			in: rateLimitHookInput{
				HookEventName: "PostToolUseFailure",
				Error:         rawStr("Your usage limit will reset at 4pm"),
			},
			want: signals.RateLimited,
			why:  "tier A is deliberately event-agnostic",
		},
		{
			name: "error-type token needs StopFailure",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("overloaded_error"),
			},
			want: signals.RateLimited,
			why:  "tier B: error types, StopFailure-gated",
		},
		{
			name: "same error-type token on PostToolUseFailure does NOT fire",
			in: rateLimitHookInput{
				HookEventName: "PostToolUseFailure",
				Error:         rawStr("overloaded_error"),
			},
			want: "",
			why:  "tier B is StopFailure-gated; a tool's stderr is not a turn failure",
		},
		{
			name: "generic token WITHOUT an api-context word does NOT fire",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("429"),
			},
			want: "",
			why:  "tier C requires a generic token AND a context word",
		},
		{
			name: "generic token WITH an api-context word fires",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("429 response"),
			},
			want: signals.RateLimited,
			why:  "tier C satisfied: '429' + 'response'",
		},
		{
			name: "quota exceeded with context fires",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api returned quota exceeded"),
			},
			want: signals.RateLimited,
			why:  "tier C: 'quota exceeded' + 'api'",
		},
		{
			name: "a permanent condition wearing API wording classifies as nothing",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api error: context window exceeded, rate limit not the issue"),
			},
			want: "",
			why:  "the permanent-condition guard gates the transient path too",
		},
		{
			name: "denylisted text with no api-failure wording classifies as nothing",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("context window exceeded — rate limit not the issue"),
			},
			want: "",
			why:  "denylist declines the cap, and nothing matches isAPIFailure",
		},
		{
			name: "5xx on StopFailure is a transient turn failure, not a cap",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api_error: 503 service unavailable"),
			},
			want: signals.TurnFailed,
			why:  "isAPIFailure tier",
		},
		{
			name: "5xx on PostToolUseFailure does NOT fire at all",
			in: rateLimitHookInput{
				HookEventName: "PostToolUseFailure",
				Error:         rawStr("api_error: 503 service unavailable"),
			},
			want: "",
			why:  "the turn-failed tier is StopFailure-gated",
		},
		{
			name: "assistant prose alone cannot produce a turn failure",
			in: rateLimitHookInput{
				HookEventName:        "StopFailure",
				Error:                rawStr("stopped"),
				LastAssistantMessage: rawStr("the connection was refused, let me retry"),
			},
			want: "",
			why:  "turn-failed searches only structured fields, never assistant text",
		},
		{
			name: "ordinary user text mentioning rate limits does not fire",
			in: rateLimitHookInput{
				HookEventName:        "StopFailure",
				Error:                rawStr("stopped"),
				LastAssistantMessage: rawStr("I'll add a rate limit to the upload endpoint."),
			},
			want: "",
			why:  "no strong prose, and weak tiers see only structured fields for turn-failure",
		},
		{
			name: "unknown failure text classifies as nothing",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("the frobnicator declined"),
			},
			want: "",
			why:  "no tier matches",
		},
		{
			name: "entirely empty input classifies as nothing",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
			},
			want: "",
			why:  "combined text is empty",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := classifyFailure(c.in)
			if got != c.want {
				t.Errorf("classifyFailure() = %q, want %q (%s)", got, c.want, c.why)
			}
		})
	}
}

// CLASS-002: message selection differs between the two tiers.
// A rate-limit prefers the assistant's prose (what the user reads);
// a turn failure prefers the structured error (what a machine reads).
func TestClassifyFailureMessagePreferenceDiffersByTier(t *testing.T) {
	rl := rateLimitHookInput{
		HookEventName:        "StopFailure",
		Error:                rawStr("rate_limit"),
		ErrorDetails:         rawStr("429 Too Many Requests"),
		LastAssistantMessage: rawStr("You've hit your usage limit · resets 5pm"),
	}
	name, msg := classifyFailure(rl)
	if name != signals.RateLimited {
		t.Fatalf("expected a rate limit, got %q", name)
	}
	if !strings.Contains(msg, "resets 5pm") {
		t.Fatalf("rate-limit message = %q, want the assistant prose", msg)
	}

	tf := rateLimitHookInput{
		HookEventName: "StopFailure",
		Error:         rawStr("api_error"),
		ErrorDetails:  rawStr("connection reset by peer"),
	}
	name, msg = classifyFailure(tf)
	if name != signals.TurnFailed {
		t.Fatalf("expected a turn failure, got %q", name)
	}
	if !strings.Contains(msg, "connection reset") {
		t.Fatalf("turn-failed message = %q, want the structured detail", msg)
	}
}

// CLASS-003: extractErrorText accepts both wire shapes Claude Code uses —
// a bare string and a {type,message} object, preferring message.
func TestClassifyFailureAcceptsObjectShapedErrors(t *testing.T) {
	obj, err := json.Marshal(map[string]string{
		"type":    "rate_limit_error",
		"message": "You've reached your usage limit",
	})
	if err != nil {
		t.Fatal(err)
	}

	got, msg := classifyFailure(rateLimitHookInput{
		HookEventName: "StopFailure",
		Error:         obj,
	})
	if got != signals.RateLimited {
		t.Fatalf("object-shaped error classified as %q, want rate-limited", got)
	}
	if !strings.Contains(msg, "usage limit") {
		t.Fatalf("message = %q, want the object's message field", msg)
	}
}

// ---------------------------------------------------------------------
// Defect H — RateLimit drops events whose top-level error is absent
// ---------------------------------------------------------------------

func wrapRateLimitEnv(t *testing.T) int {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("CUX_WRAPPED", "1")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_DATA_HOME", tmp)
	t.Setenv("CUX_CREDS_BACKEND", "file")
	pid := os.Getpid()
	t.Setenv("CUX_WRAPPER_PID", fmt.Sprintf("%d", pid))
	signals.CleanupForPID(pid)
	t.Cleanup(func() { signals.CleanupForPID(pid) })
	return pid
}

// CLASS-004: a cap is classified from whichever field carries the
// wording. Claude Code does not guarantee that the top-level `error`
// field is populated.
//
// This was a BUG until #10. RateLimit returned early when `error` was
// absent, so a genuine cap reported only in `error_details` produced no
// signal at all and the wrapper never swapped — even though
// classifyFailure handled that input correctly.
//
// Evolved from
// `TestRateLimitDropsDetailOnlyEventDespiteClassifierHandlingIt_BUG`.
func TestRateLimitClassifiesFromAnyPopulatedField(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  signals.Name
	}{
		{
			name:  "detail only",
			input: `{"hook_event_name":"StopFailure","error_details":"You've hit your usage limit · resets 9pm"}`,
			want:  signals.RateLimited,
		},
		{
			name:  "assistant message only",
			input: `{"hook_event_name":"StopFailure","last_assistant_message":"You've hit your usage limit · resets 9pm"}`,
			want:  signals.RateLimited,
		},
		{
			name:  "detail only, transient api failure",
			input: `{"hook_event_name":"StopFailure","error_details":"api_error: 503 service unavailable"}`,
			want:  signals.TurnFailed,
		},
		{
			name:  "error field still works",
			input: `{"hook_event_name":"StopFailure","error":"You've hit your usage limit"}`,
			want:  signals.RateLimited,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pid := wrapRateLimitEnv(t)
			if err := RateLimit(strings.NewReader(c.input)); err != nil {
				t.Fatalf("RateLimit returned %v", err)
			}
			if _, present, _ := signals.Read(pid, c.want); !present {
				t.Fatalf("no %s signal written for %s", c.want, c.name)
			}
		})
	}
}

// CLASS-014: removing the pre-filter must not weaken the issue #39
// protections. A noisy tool failure still must not rotate the seat.
//
// These are the exact shapes that caused #39: a concurrency refusal and a
// fetched page documenting its own rate limits. Both arrive with no
// top-level `error` populated here, so they specifically exercise the
// path the pre-filter used to short-circuit.
func TestRemovingThePreFilterDoesNotWeakenIssue39Protections(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{
			name: "concurrency refusal via error_details",
			input: `{"hook_event_name":"PostToolUseFailure",
			         "error_details":"Concurrent subagent limit reached. You can run 20 subagents at once. Do not retry."}`,
		},
		{
			name: "fetched page documenting rate limits via error_details",
			input: `{"hook_event_name":"PostToolUseFailure",
			         "error_details":"Exit code 1\nURL: https://developers.example.com/apps/\nRate limits\n1000/day"}`,
		},
		{
			name: "a tool's own stderr mentioning 429 via error_details",
			input: `{"hook_event_name":"PostToolUseFailure",
			         "error_details":"HTTP 429 Too Many Requests from api.github.com"}`,
		},
		{
			name: "assistant discussing rate limits, nothing structured",
			input: `{"hook_event_name":"StopFailure",
			         "last_assistant_message":"I'll add a rate limit to the upload endpoint."}`,
		},
		{
			name:  "entirely empty payload",
			input: `{"hook_event_name":"StopFailure"}`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pid := wrapRateLimitEnv(t)
			if err := RateLimit(strings.NewReader(c.input)); err != nil {
				t.Fatalf("RateLimit returned %v", err)
			}
			for _, n := range []signals.Name{signals.RateLimited, signals.TurnFailed} {
				if _, present, _ := signals.Read(pid, n); present {
					t.Fatalf("%s wrote a %s signal; the issue #39 guards weakened", c.name, n)
				}
			}
		})
	}
}

// CLASS-005: an `error` present but empty is classified from the other
// fields, exactly like an absent one. Before #10 these two inputs behaved
// differently, which is what made the defect so easy to miss.
func TestRateLimitEmptyStringErrorStillClassifies(t *testing.T) {
	pid := wrapRateLimitEnv(t)

	input := `{
		"hook_event_name": "StopFailure",
		"error": "",
		"error_details": "You've hit your usage limit · resets 9pm"
	}`
	if err := RateLimit(strings.NewReader(input)); err != nil {
		t.Fatalf("RateLimit returned %v", err)
	}

	if _, present, _ := signals.Read(pid, signals.RateLimited); !present {
		t.Fatal("an empty-string error should still be classified; only an ABSENT error is dropped")
	}
}

// CLASS-006: a classified-as-nothing event writes no signal at all,
// leaving the wrapper's poll loop with nothing to consume.
func TestRateLimitWritesNoSignalForUnclassifiedFailure(t *testing.T) {
	pid := wrapRateLimitEnv(t)

	input := `{"hook_event_name":"PostToolUseFailure","error":"curl: (7) could not connect"}`
	if err := RateLimit(strings.NewReader(input)); err != nil {
		t.Fatalf("RateLimit returned %v", err)
	}

	for _, n := range []signals.Name{signals.RateLimited, signals.TurnFailed} {
		if _, present, _ := signals.Read(pid, n); present {
			t.Fatalf("unclassified failure wrote a %s signal", n)
		}
	}
}

// CLASS-007: a transient API failure writes turn-failed, not
// rate-limited — the distinction that decides backoff vs swap.
func TestRateLimitWritesTurnFailedForTransientAPIError(t *testing.T) {
	pid := wrapRateLimitEnv(t)

	input := `{"hook_event_name":"StopFailure","error":"api_error: 502 bad gateway"}`
	if err := RateLimit(strings.NewReader(input)); err != nil {
		t.Fatalf("RateLimit returned %v", err)
	}

	if _, present, _ := signals.Read(pid, signals.RateLimited); present {
		t.Fatal("a 502 must not be classified as a usage cap")
	}
	b, present, _ := signals.Read(pid, signals.TurnFailed)
	if !present {
		t.Fatal("a 502 on StopFailure should write turn-failed")
	}
	p, err := signals.DecodeTurnFailed(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Message, "502") {
		t.Fatalf("turn-failed message = %q, want it to carry the error text", p.Message)
	}
}

// CLASS-008: every hook body is inert when the session is not wrapped,
// so cux's installed hooks are harmless under a bare `claude`.
func TestRateLimitIsInertWhenUnwrapped(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("XDG_DATA_HOME", tmp)
	os.Unsetenv("CUX_WRAPPED")
	pid := os.Getpid()
	t.Setenv("CUX_WRAPPER_PID", fmt.Sprintf("%d", pid))
	signals.CleanupForPID(pid)
	t.Cleanup(func() { signals.CleanupForPID(pid) })

	input := `{"hook_event_name":"StopFailure","error":"You've hit your usage limit"}`
	if err := RateLimit(strings.NewReader(input)); err != nil {
		t.Fatalf("RateLimit unwrapped returned %v, want nil", err)
	}
	if _, present, _ := signals.Read(pid, signals.RateLimited); present {
		t.Fatal("unwrapped RateLimit wrote a signal")
	}
}

// CLASS-009: a permanent condition is never routed into retry, whatever
// wording it happens to carry.
//
// This was a BUG until #11. The denylist lived inside classifyRateLimit,
// so it stopped a permanent condition being read as a usage cap but not
// as a transient API failure. "api error: prompt exceeds the maximum
// context window" contains isAPIFailure wording, so it produced
// turn-failed and drove the wrapper's fibonacci backoff — retrying
// something that cannot succeed. Neither swapping nor waiting helps.
//
// Evolved from `TestDenylistDoesNotGuardTheTurnFailedPath_BUG`.
func TestPermanentConditionsAreNeverRetriedOrSwapped(t *testing.T) {
	// Each permanent term, paired with wording that would otherwise make
	// isAPIFailure fire.
	permanent := []string{
		"context window", "context length", "maximum context",
		"token limit", "output limit", "output token", "max tokens",
		"character limit", "file size", "recursion limit",
		"do not retry", "concurrent subagent",
	}

	for _, term := range permanent {
		t.Run(term, func(t *testing.T) {
			withAPIWording := rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api error: request failed, " + term + " exceeded"),
			}
			if got, _ := classifyFailure(withAPIWording); got != "" {
				t.Errorf("%q with API wording classified as %q, want no signal", term, got)
			}

			// And paired with cap wording, so neither path claims it.
			withCapWording := rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("you have hit your usage limit: " + term + " exceeded"),
			}
			if got, _ := classifyFailure(withCapWording); got != "" {
				t.Errorf("%q with cap wording classified as %q, want no signal", term, got)
			}
		})
	}
}

// CLASS-015: the guards must not swallow genuine failures. A real
// transient error still retries and a real cap still swaps — the
// permanent guard is narrow, not a blanket veto.
func TestGenuineFailuresStillClassifyAfterTheGuardHoist(t *testing.T) {
	cases := []struct {
		name string
		in   rateLimitHookInput
		want signals.Name
	}{
		{
			name: "real 5xx still retries",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api_error: 503 service unavailable"),
			},
			want: signals.TurnFailed,
		},
		{
			name: "real connection failure still retries",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("api_error: connection reset by peer"),
			},
			want: signals.TurnFailed,
		},
		{
			name: "real cap still swaps",
			in: rateLimitHookInput{
				HookEventName: "StopFailure",
				Error:         rawStr("You've hit your usage limit · resets 5pm"),
			},
			want: signals.RateLimited,
		},
		{
			name: "cap via a tool call still swaps",
			in: rateLimitHookInput{
				HookEventName: "PostToolUseFailure",
				Error:         rawStr("Claude usage limit reached. Your limit will reset at 3pm."),
			},
			want: signals.RateLimited,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, _ := classifyFailure(c.in); got != c.want {
				t.Errorf("classifyFailure() = %q, want %q", got, c.want)
			}
		})
	}
}

// CLASS-010: the pre-turn threshold swap is recorded in swap history,
// like every other account transition.
//
// This was a BUG until #13. The kill+resume path in internal/wrapper
// appended a history entry; this one did not — the package could not even
// import internal/history — so the most common automatic swap was
// invisible to `cux history` and to any postmortem, which is what the log
// exists for.
//
// Evolved from `TestHooksPackageCannotWriteSwapHistory_BUG`, which could
// only assert the missing import.
func TestThresholdSwapIsRecordedInHistory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("CUX_WRAPPED", "1")
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_DATA_HOME", tmp)
	t.Setenv("CUX_CREDS_BACKEND", "file")
	t.Setenv("CUX_CONFIG_FILE", filepath.Join(tmp, "config.json"))

	claudeDir := filepath.Join(tmp, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"emailAddress":"blocked@x.test","accountUuid":"u1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Live credentials for the outgoing account. Without these,
	// switcher.SwitchTo cannot identify the account being left — `current`
	// is best-effort — and reports an empty From. Seeding them exercises
	// the realistic path where both ends of the swap are known.
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"),
		[]byte(`{"claudeAiOauth":{"accessToken":"test-token-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	acct1 := paths.AccountDir(1, "blocked@x.test")
	if err := os.MkdirAll(acct1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acct1, "credentials.json"),
		[]byte(`{"claudeAiOauth":{"accessToken":"test-token-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acct1, "oauth.json"),
		[]byte(`{"emailAddress":"blocked@x.test","accountUuid":"u1"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Keep the in-hook RefreshAll hermetic: a failing endpoint leaves the
	// seeded cache in place.
	apiDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "usage endpoint unavailable in test", http.StatusInternalServerError)
	}))
	defer apiDown.Close()
	t.Setenv("CUX_USAGE_ENDPOINT", apiDown.URL)

	acct2 := paths.AccountDir(2, "free@x.test")
	if err := os.MkdirAll(acct2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acct2, "credentials.json"),
		[]byte(`{"claudeAiOauth":{"accessToken":"test-token-2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acct2, "oauth.json"),
		[]byte(`{"emailAddress":"free@x.test","accountUuid":"u2"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "blocked@x.test"},
			2: {Slot: 2, Email: "free@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}
	if err := usage.SaveCache(usage.Cache{
		"blocked@x.test": hookAccountUsage(100, 31),
		"free@x.test":    hookAccountUsage(4, 50),
	}); err != nil {
		t.Fatal(err)
	}

	if err := history.Clear(); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := UserPromptSubmit(strings.NewReader(`{"prompt":"do something"}`), &out); err != nil {
		t.Fatalf("UserPromptSubmit returned error: %v", err)
	}
	if out.String() != "" {
		t.Fatalf("hook should approve the prompt with empty stdout, got: %s", out.String())
	}

	entries, err := history.Tail(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("history has %d entries after a threshold swap, want 1: %+v", len(entries), entries)
	}
	e := entries[0]
	if e.Trigger != history.TriggerThreshold {
		t.Errorf("Trigger = %q, want %q", e.Trigger, history.TriggerThreshold)
	}
	if e.From != "blocked@x.test" || e.To != "free@x.test" {
		t.Errorf("From/To = %q/%q, want blocked@x.test/free@x.test", e.From, e.To)
	}
	if e.Reason == "" {
		t.Error("Reason is empty; it should carry the same text as the narration")
	}
	if e.FromUsage5h != 100 {
		t.Errorf("FromUsage5h = %v, want 100", e.FromUsage5h)
	}
	if e.ToUsage5h != 4 {
		t.Errorf("ToUsage5h = %v, want 4", e.ToUsage5h)
	}
	if e.Timestamp.IsZero() {
		t.Error("Timestamp not stamped")
	}
}

// CLASS-016: thresholdSwapEntry reads both accounts through the canonical
// seat key, so an organization seat records real figures — the same
// defect HIST-001 fixed on the wrapper side.
func TestThresholdSwapEntryUsesCanonicalSeatKeys(t *testing.T) {
	from := store.Account{Slot: 1, Email: "alice@example.com", UUID: "u-a", OrgUUID: "org-1"}
	to := store.Account{Slot: 2, Email: "alice@example.com", UUID: "u-a", OrgUUID: "org-2"}

	f5, f7 := usage.Window{Utilization: 97}, usage.Window{Utilization: 60}
	t5, t7 := usage.Window{Utilization: 3}, usage.Window{Utilization: 11}
	cache := usage.Cache{
		from.CacheKey(): usage.AccountUsage{FiveHour: &f5, SevenDay: &f7},
		to.CacheKey():   usage.AccountUsage{FiveHour: &t5, SevenDay: &t7},
	}

	got := thresholdSwapEntry(from, to, "5h utilization 97% >= threshold 90%", cache)

	if got.FromUsage5h != 97 || got.FromUsage7d != 60 {
		t.Errorf("from usage = %v/%v, want 97/60", got.FromUsage5h, got.FromUsage7d)
	}
	if got.ToUsage5h != 3 || got.ToUsage7d != 11 {
		t.Errorf("to usage = %v/%v, want 3/11", got.ToUsage5h, got.ToUsage7d)
	}
	if got.Trigger != history.TriggerThreshold {
		t.Errorf("Trigger = %q, want threshold", got.Trigger)
	}

	// A missing cache must not fail; the log is best-effort.
	empty := thresholdSwapEntry(from, to, "reason", nil)
	if empty.ToUsage5h != 0 || empty.From != from.Email {
		t.Errorf("nil cache produced %+v", empty)
	}
}
