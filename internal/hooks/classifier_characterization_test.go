package hooks

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/signals"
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

// CLASS-010 (BUG, defect G): the pre-turn threshold swap performed inside
// this package writes NO history entry.
//
// hooks.handleAutoSwitchPrompt calls switcher.SwitchTo directly and then
// prints to stderr. The kill+resume path in internal/wrapper appends a
// history.Entry; this path does not — so the most common automatic swap
// is invisible to `cux history`.
//
// Asserted structurally: the hooks package does not import
// internal/history at all, so it cannot record a swap even in principle.
// Pins CURRENT behavior. Phase 2 owns the fix.
func TestHooksPackageCannotWriteSwapHistory_BUG(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}

	for name, pkg := range pkgs {
		for path, file := range pkg.Files {
			for _, imp := range file.Imports {
				if strings.Contains(imp.Path.Value, "internal/history") {
					t.Fatalf("defect G appears fixed: %s (package %s) now imports %s. "+
						"Update docs/behavior-inventory.md (CLASS-010) and this test together.",
						path, name, imp.Path.Value)
				}
			}
		}
	}

	// Sanity: the package DOES import switcher, i.e. it really does
	// perform swaps — otherwise the absence of history would be trivial.
	foundSwitcher := false
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, imp := range file.Imports {
				if strings.Contains(imp.Path.Value, "internal/switcher") {
					foundSwitcher = true
				}
			}
		}
	}
	if !foundSwitcher {
		t.Fatal("hooks no longer imports switcher; the premise of defect G moved")
	}
}
