package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// usageServer stands in for chatgpt.com. No test in this file reaches
// the network, and no real credential is ever read: the Codex home is a
// fixture built by validHome.
func usageServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv(EnvUsageEndpoint, srv.URL)
	return srv
}

func respond(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// The camelCase shape, which is what the app-server struct uses.
const camelBody = `{
  "limitId": "abc",
  "planType": "plus",
  "primary":   {"usedPercent": 42.5, "windowDurationMins": 300,  "resetsAt": 1787000000},
  "secondary": {"usedPercent": 7.25, "windowDurationMins": 10080, "resetsAt": 1787600000}
}`

func TestAUsageReadingBecomesANeutralSnapshot(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, camelBody))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	if got.Account.Provider != provider.Codex {
		t.Errorf("provider = %q, want codex", got.Account.Provider)
	}
	if len(got.Windows) != 2 {
		t.Fatalf("got %d windows, want 2", len(got.Windows))
	}
	if got.PolledAt.IsZero() {
		t.Error("PolledAt was not stamped")
	}
	if got.TokenExpired {
		t.Error("a 200 reading was marked expired")
	}

	first := got.Windows[0]
	if first.ID != "primary" {
		t.Errorf("first window id = %q, want the wire name verbatim", first.ID)
	}
	if first.Utilization != 42.5 {
		t.Errorf("utilization = %v, want 42.5", first.Utilization)
	}
	if first.Duration != 5*time.Hour {
		t.Errorf("duration = %v, want 5h", first.Duration)
	}
	if first.ResetsAt == nil || first.ResetsAt.Unix() != 1787000000 {
		t.Errorf("resetsAt = %v, want the unix seconds carried through", first.ResetsAt)
	}
}

// The binary contains three different spellings of the same window. A
// decoder committed to one reads ZERO for the others — and a zero
// utilization reads as "plenty of room" to everything downstream, which
// is the worst possible direction to be wrong in.
func TestEveryFieldSpellingInTheBinaryIsRead(t *testing.T) {
	bodies := map[string]string{
		"camelCase":                      `{"primary":{"usedPercent":42.5,"windowDurationMins":300,"resetsAt":1787000000}}`,
		"snake_case with duration_mins":  `{"primary":{"used_percent":42.5,"window_duration_mins":300,"resets_at":1787000000}}`,
		"snake_case with window_minutes": `{"primary":{"used_percent":42.5,"window_minutes":300,"resets_at":1787000000}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK, body))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != 1 {
				t.Fatalf("got %d windows, want 1", len(got.Windows))
			}
			w := got.Windows[0]
			if w.Utilization != 42.5 {
				t.Errorf("utilization = %v, want 42.5 — this spelling was not read", w.Utilization)
			}
			if w.Duration != 5*time.Hour {
				t.Errorf("duration = %v, want 5h — this spelling was not read", w.Duration)
			}
			if w.ResetsAt == nil {
				t.Error("resetsAt was not read for this spelling")
			}
		})
	}
}

// The snapshot may sit at the root or under a rate-limits key.
func TestTheSnapshotIsFoundAtTheRootOrNested(t *testing.T) {
	inner := `{"primary":{"usedPercent":10,"windowDurationMins":300}}`
	bodies := map[string]string{
		"at the root":       inner,
		"under rate_limits": `{"rate_limits":` + inner + `}`,
		"under rateLimits":  `{"rateLimits":` + inner + `}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK, body))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != 1 {
				t.Fatalf("got %d windows, want 1", len(got.Windows))
			}
		})
	}
}

// Codex usage is read-only this phase. A window marked Decisive would
// silently enrol Codex in Claude's threshold logic — the exact failure
// provider.WindowRole exists to prevent.
func TestNoCodexWindowMayDecideAnything(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, camelBody))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	for _, w := range got.Windows {
		if w.Role != provider.WindowIgnored {
			t.Errorf("window %q has role %v, want WindowIgnored while Codex is read-only", w.ID, w.Role)
		}
	}
}

// Labels come from the duration, never from the wire name. Phase 0 is
// explicit that primary/secondary are positional and carry no fixed
// duration; mapping them onto Claude's names is the thing 6C exists to
// avoid.
func TestLabelsComeFromTheDurationNotTheName(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, camelBody))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	want := map[string]string{"primary": "5h", "secondary": "7d"}
	for _, w := range got.Windows {
		if want[w.ID] != w.Label {
			t.Errorf("window %q label = %q, want %q", w.ID, w.Label, want[w.ID])
		}
		// And no Claude vocabulary anywhere.
		for _, claudeName := range []string{"five_hour", "seven_day", "seven_day_opus", "seven_day_sonnet"} {
			if w.ID == claudeName || w.Label == claudeName {
				t.Errorf("window %q borrowed Claude's window name %q", w.ID, claudeName)
			}
		}
	}
}

// A window with no reported duration is labelled by its wire name rather
// than given a guessed one.
func TestAWindowWithNoDurationIsNotGivenAGuessedLabel(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, `{"primary":{"usedPercent":10}}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	w := got.Windows[0]
	if w.Label != "primary" {
		t.Errorf("label = %q, want the wire name when the duration is unknown", w.Label)
	}
	if w.Duration != 0 {
		t.Errorf("duration = %v, want zero", w.Duration)
	}
	if w.ResetsAt != nil {
		t.Errorf("ResetsAt = %v, want nil — unknown is not now", w.ResetsAt)
	}
}

// 401 and 403 report the condition. They must NOT trigger a refresh:
// that rotates a single-use token and logs out whoever holds the other
// copy, which in Phase 6 is the user's own Codex.
func TestARejectedCredentialIsReportedAndNeverRefreshed(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			dir := validHome(t)
			before := homeSnapshot(t, dir)

			var hits int
			usageServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.WriteHeader(status)
			})

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if !errors.Is(err, ErrUsageAuthRejected) {
				t.Fatalf("err = %v, want ErrUsageAuthRejected", err)
			}
			if !got.TokenExpired {
				t.Error("TokenExpired was not set, so the signal is lost to the cache")
			}
			// Absent, not zero: a zero reading reads as plenty of room.
			if len(got.Windows) != 0 {
				t.Errorf("got %d windows on a rejected credential, want none", len(got.Windows))
			}
			if got.Account.Provider != provider.Codex {
				t.Error("the rejected reading is not attributable to an account")
			}
			if hits != 1 {
				t.Errorf("the endpoint was called %d times — a retry after 401 is a refresh attempt", hits)
			}
			// The strongest statement available here: nothing on disk moved.
			after := homeSnapshot(t, dir)
			for k, v := range before {
				if after[k] != v {
					t.Errorf("%s changed after a 401 — something tried to refresh", k)
				}
			}
		})
	}
}

func TestTransportFailuresAreClassified(t *testing.T) {
	cases := map[int]error{
		http.StatusTooManyRequests:     ErrUsageRateLimited,
		http.StatusInternalServerError: nil,
		http.StatusBadGateway:          nil,
		http.StatusNotFound:            nil,
	}
	for status, want := range cases {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(status, "irrelevant"))

			_, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err == nil {
				t.Fatalf("status %d was reported as success", status)
			}
			if want != nil && !errors.Is(err, want) {
				t.Fatalf("err = %v, want %v", err, want)
			}
			if want == nil && !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Errorf("err = %v, want it to name the status", err)
			}
		})
	}
}

func TestAnOversizedBodyIsRefusedRatherThanRead(t *testing.T) {
	validHome(t)
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		chunk := strings.Repeat("x", 4096)
		for written := 0; written <= maxUsageBody; written += len(chunk) {
			_, _ = w.Write([]byte(chunk))
		}
	})

	_, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err == nil {
		t.Fatal("an oversized body was read")
	}
	if !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v, want it to name the size limit", err)
	}
}

func TestAMalformedBodyIsRefusedWithoutQuotingIt(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, "not json at all "+sentinel))

	_, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err == nil {
		t.Fatal("a malformed body was accepted")
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Error("the response body was echoed into the error")
	}
}

// Unknown fields are tolerated, and a sibling that is not a window is
// not mistaken for one.
func TestUnknownFieldsAndScalarSiblingsAreTolerated(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, `{
	  "limitId": "abc", "planType": "plus", "spendControlReached": false,
	  "credits": {"hasCredits": true, "unlimited": false, "balance": 12},
	  "somethingEntirelyNew": {"nested": true},
	  "primary": {"usedPercent": 10, "windowDurationMins": 300}
	}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	// credits is an object but has no utilization, so it is not a
	// window. Inventing one would put a balance where a percentage goes.
	if len(got.Windows) != 1 {
		ids := make([]string, 0, len(got.Windows))
		for _, w := range got.Windows {
			ids = append(ids, w.ID)
		}
		t.Fatalf("got windows %v, want only primary", ids)
	}
}

// No windows at all is a legitimate reading, not an error. A fabricated
// zero window would be worse than an empty slice.
func TestAReadingWithNoWindowsIsNotAnError(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, `{"limitId":"abc"}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("an empty reading was reported as failure: %v", err)
	}
	if len(got.Windows) != 0 {
		t.Errorf("got %d windows, want none fabricated", len(got.Windows))
	}
}

// More than two windows must survive. The whole reason 6C generalised
// the cache was that Codex's set is not Claude's four.
func TestMoreThanTwoWindowsSurvive(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, `{
	  "primary":   {"usedPercent": 1, "windowDurationMins": 300},
	  "secondary": {"usedPercent": 2, "windowDurationMins": 10080},
	  "tertiary":  {"usedPercent": 3, "windowDurationMins": 43200},
	  "monthly":   {"usedPercent": 4, "windowDurationMins": 43200}
	}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	if len(got.Windows) != 4 {
		t.Fatalf("got %d windows, want all 4", len(got.Windows))
	}
	// Stable order: the wire names first, then the rest alphabetically.
	want := []string{"primary", "secondary", "monthly", "tertiary"}
	for i, id := range want {
		if got.Windows[i].ID != id {
			t.Errorf("window %d = %q, want %q", i, got.Windows[i].ID, id)
		}
	}
}

// The request must carry the bearer and the workspace, and nothing else
// that identifies the user.
func TestTheRequestCarriesTheBearerAndTheWorkspace(t *testing.T) {
	validHome(t)
	var auth, account string
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		account = r.Header.Get(accountHeader)
		_, _ = w.Write([]byte(camelBody))
	})

	if _, err := NewUsageSource().Poll(provider.UsageRequest{}); err != nil {
		t.Fatalf("polling: %v", err)
	}
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Errorf("Authorization = %q, want a bearer", redact(auth))
	}
	if account != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("%s = %q, want the workspace", accountHeader, account)
	}
}

// redact keeps a failure message from becoming the leak it is reporting.
func redact(s string) string { return fmt.Sprintf("<%d chars>", len(s)) }

// Mandatory: no outcome may surface credential material. The fixture's
// access and refresh tokens both carry the sentinel.
func TestNoUsageOutcomeSurfacesCredentialMaterial(t *testing.T) {
	handlers := map[string]http.HandlerFunc{
		"success":      respond(http.StatusOK, camelBody),
		"unauthorized": respond(http.StatusUnauthorized, `{"error":"invalid_token"}`),
		"rate limited": respond(http.StatusTooManyRequests, ""),
		"server error": respond(http.StatusInternalServerError, "boom"),
		"malformed":    respond(http.StatusOK, "{"),
		// A server that echoes the request back, which is the shape that
		// turns a permissive error into a credential leak.
		"echoes the authorization header": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(r.Header.Get("Authorization")))
		},
	}
	for name, h := range handlers {
		t.Run(name, func(t *testing.T) {
			validHome(t)
			usageServer(t, h)

			snap, err := NewUsageSource().Poll(provider.UsageRequest{})

			rendered := []string{
				fmt.Sprint(snap), fmt.Sprintf("%v %+v %#v", snap, snap, snap),
			}
			if err != nil {
				rendered = append(rendered, err.Error(), fmt.Sprintf("%v %+v", err, err))
			}
			if b, jerr := json.Marshal(snap); jerr == nil {
				rendered = append(rendered, string(b))
			}
			for _, s := range rendered {
				if strings.Contains(s, sentinel) {
					t.Fatalf("credential material reached a rendered value (%d bytes)", len(s))
				}
			}
		})
	}
}

// Polling must not disturb the credential it borrowed.
func TestPollingNeverWritesToTheCodexHome(t *testing.T) {
	dir := validHome(t)
	usageServer(t, respond(http.StatusOK, camelBody))

	before := homeSnapshot(t, dir)
	for i := 0; i < 3; i++ {
		if _, err := NewUsageSource().Poll(provider.UsageRequest{}); err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
	}
	after := homeSnapshot(t, dir)
	for k, v := range before {
		if after[k] != v {
			t.Errorf("%s changed during polling", k)
		}
	}
	for k := range after {
		if _, had := before[k]; !had {
			t.Errorf("polling created %s", k)
		}
	}
}

// No Codex, no login, or a login with no access token: each is its own
// answer, and none of them is a zero reading.
func TestAPollWithNoUsableCredentialSaysWhy(t *testing.T) {
	t.Run("no home", func(t *testing.T) {
		t.Setenv(EnvHome, filepath.Join(t.TempDir(), "absent"))
		if _, err := NewUsageSource().Poll(provider.UsageRequest{}); !errors.Is(err, ErrNoCodexHome) {
			t.Fatalf("err = %v, want ErrNoCodexHome", err)
		}
	})
	t.Run("no login", func(t *testing.T) {
		codexHome(t)
		if _, err := NewUsageSource().Poll(provider.UsageRequest{}); !errors.Is(err, ErrNotLoggedIn) {
			t.Fatalf("err = %v, want ErrNotLoggedIn", err)
		}
	})
	t.Run("no access token", func(t *testing.T) {
		dir := codexHome(t)
		doc := strings.Replace(authJSON(t, jwt(t, claims(nil))),
			`"access_token":"access-`+sentinel+`"`, `"access_token":""`, 1)
		if strings.Contains(doc, "access-"+sentinel) {
			t.Fatal("fixture still carries an access token, so this tests the wrong path")
		}
		write(t, filepath.Join(dir, "auth.json"), doc)

		if _, err := NewUsageSource().Poll(provider.UsageRequest{}); !errors.Is(err, ErrNoUsableCredential) {
			t.Fatalf("err = %v, want ErrNoUsableCredential", err)
		}
	})
}

// A slow endpoint must not hang the monitor.
func TestASlowEndpointTimesOutRatherThanHanging(t *testing.T) {
	validHome(t)
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})

	src := NewUsageSource()
	src.Client = &http.Client{Timeout: 200 * time.Millisecond}

	done := make(chan error, 1)
	go func() {
		_, err := src.Poll(provider.UsageRequest{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a hanging endpoint returned success")
		}
	case <-time.After(usageTimeout):
		t.Fatal("Poll did not return within its own timeout")
	}
}

// req.Token is Claude-shaped and empty for Codex. Accepting and ignoring
// it is what provider.UsageRequest's own doc anticipates; using it would
// authenticate Codex with a Claude credential.
func TestTheRequestTokenIsIgnored(t *testing.T) {
	validHome(t)
	var auth string
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(camelBody))
	})

	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: "a-claude-token"}); err != nil {
		t.Fatalf("polling: %v", err)
	}
	if strings.Contains(auth, "a-claude-token") {
		t.Error("the Claude-shaped request token was sent to Codex")
	}
}

// Endpoint resolution, tested WITHOUT making a request.
//
// The first version of this polled with an empty override and reached
// production chatgpt.com carrying a fixture bearer — a real network call
// from a unit test, which is the one thing this phase must never do.
func TestTheEndpointOverrideIsResolvedWithoutCallingAnything(t *testing.T) {
	cases := map[string]string{
		"":                         defaultUsageEndpoint,
		"   ":                      defaultUsageEndpoint,
		"\t\n":                     defaultUsageEndpoint,
		"http://127.0.0.1:1/usage": "http://127.0.0.1:1/usage",
		"  http://127.0.0.1:1/x  ": "http://127.0.0.1:1/x",
	}
	for override, want := range cases {
		t.Run(fmt.Sprintf("%q", override), func(t *testing.T) {
			t.Setenv(EnvUsageEndpoint, override)
			if got := usageEndpoint(); got != want {
				t.Errorf("usageEndpoint() = %q, want %q", got, want)
			}
		})
	}
}

// The default is the endpoint Phase 0 recorded, and it is confirmed
// present in the installed binary as an exact standalone string. Pinned
// so a typo cannot silently redirect a bearer token somewhere else.
func TestTheDefaultEndpointIsTheRecordedOne(t *testing.T) {
	const want = "https://chatgpt.com/backend-api/wham/usage"
	if defaultUsageEndpoint != want {
		t.Errorf("defaultUsageEndpoint = %q, want %q", defaultUsageEndpoint, want)
	}
	if !strings.HasPrefix(defaultUsageEndpoint, "https://") {
		t.Error("the default endpoint is not https, so a bearer would cross the wire in clear text")
	}
}
