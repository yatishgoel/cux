package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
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
	// 401 only. 403 is a different condition and has its own test —
	// conflating them marks the account TokenExpired, which downstream
	// means "no capacity".
	for _, status := range []int{http.StatusUnauthorized} {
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

// A slow endpoint must not hang the monitor — bounded by CUX's timeout,
// not by a client the test supplied.
//
// The first version injected a 200ms client, which replaces the default
// entirely and fires long before the package's own deadline. Review
// showed that removing BOTH bounds left it green: it verified net/http.
func TestASlowEndpointIsBoundedByCuxsOwnTimeout(t *testing.T) {
	restore := usageTimeout
	usageTimeout = 250 * time.Millisecond
	t.Cleanup(func() { usageTimeout = restore })

	validHome(t)
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})

	// No client injected: the default path is the one that ships.
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := NewUsageSource().Poll(provider.UsageRequest{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a hanging endpoint returned success")
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("took %v against a %v timeout", elapsed, usageTimeout)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Poll did not return — neither the context nor the client bounded it")
	}
}

// The transport error is not forwarded. net/http returns a *url.Error,
// which embeds the full request URL — under an env override that may
// carry userinfo, and after a redirect it names the host the token
// actually went to. The comment saying so was pinned by nothing.
func TestATransportFailureForwardsNothingFromTheError(t *testing.T) {
	validHome(t)
	// A loopback port nothing is listening on: refused immediately, and
	// the resulting *url.Error quotes this whole URL.
	const marker = "unmistakable-path-marker"
	t.Setenv(EnvUsageEndpoint, "http://127.0.0.1:1/"+marker)

	_, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err == nil {
		t.Fatal("an unreachable endpoint reported success")
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("the request URL was forwarded into the error: %v", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("the endpoint host reached the error: %v", err)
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
// TestMain now refuses such a dial outright; this still tests resolution
// directly, because a guard that fires is a worse diagnostic than a
// value that is simply right.
func TestTheEndpointOverrideIsResolvedWithoutCallingAnything(t *testing.T) {
	cases := map[string]string{
		"":                         defaultUsageEndpoint,
		"   ":                      defaultUsageEndpoint,
		"\t\n":                     defaultUsageEndpoint,
		"http://127.0.0.1:1/usage": "http://127.0.0.1:1/usage",
		"  http://127.0.0.1:1/x  ": "http://127.0.0.1:1/x",
		"https://example.test/u":   "https://example.test/u",
		"http://localhost:9/usage": "http://localhost:9/usage",
	}
	for override, want := range cases {
		t.Run(fmt.Sprintf("%q", override), func(t *testing.T) {
			t.Setenv(EnvUsageEndpoint, override)
			got, err := usageEndpoint()
			if err != nil {
				t.Fatalf("usageEndpoint() = %v", err)
			}
			if got != want {
				t.Errorf("usageEndpoint() = %q, want %q", got, want)
			}
		})
	}
}

// The default being pinned to https is worth nothing if the override
// that replaces it is unchecked — and the override is the actual
// redirect vector, since anything able to set an env var for the cux
// process can aim a live bearer wherever it likes.
func TestAnEndpointThatWouldExposeTheBearerIsRefused(t *testing.T) {
	for _, override := range []string{
		"http://example.test/usage", // cleartext to a real host
		"http://10.0.0.5/usage",     // cleartext, private but not loopback
		"ftp://example.test/usage",
		"//example.test/usage", // scheme-relative
		"://nonsense",
	} {
		t.Run(override, func(t *testing.T) {
			t.Setenv(EnvUsageEndpoint, override)
			got, err := usageEndpoint()
			if err == nil {
				t.Fatalf("usageEndpoint() accepted %q, returning %q", override, got)
			}
			if !strings.Contains(err.Error(), EnvUsageEndpoint) {
				t.Errorf("err = %v, want it to name the variable so the user can fix it", err)
			}
		})
	}
}

// Go strips Authorization across hostnames, but isDomainOrSubdomain
// compares the HOSTNAME only — not the scheme, not the port. So a
// same-host redirect from https to http keeps the header and puts a live
// bearer on the wire in clear text. cux refuses redirects rather than
// reasoning about which hops are safe.
func TestARedirectNeverCarriesTheBearerOnward(t *testing.T) {
	var leaked string
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(camelBody))
	}))
	t.Cleanup(final.Close)

	validHome(t)
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL, http.StatusFound)
	})

	_, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err == nil {
		t.Fatal("a redirected poll was reported as success")
	}
	if leaked != "" {
		t.Fatalf("the bearer followed the redirect (%s)", redact(leaked))
	}
}

// The redirect refusal must not be bypassable by injecting a client,
// which is the seam every test uses.
func TestAnInjectedClientCannotReEnableRedirects(t *testing.T) {
	var leaked string
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(camelBody))
	}))
	t.Cleanup(final.Close)

	validHome(t)
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, final.URL, http.StatusFound)
	})

	src := NewUsageSource()
	// A client that explicitly wants to follow redirects.
	src.Client = &http.Client{CheckRedirect: nil}

	_, _ = src.Poll(provider.UsageRequest{})
	if leaked != "" {
		t.Fatalf("an injected client re-enabled redirects and the bearer followed (%s)", redact(leaked))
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

// A present-but-empty envelope must not hide the windows beside it.
//
// The first version switched scope the moment `rate_limits`
// unmarshalled at all — so a null envelope beside a 99%-consumed
// primary returned ZERO windows and a nil error, which reads as an
// account with plenty of room. That is the failure direction this whole
// file is written against.
func TestAnEmptyEnvelopeDoesNotHideRootWindows(t *testing.T) {
	for _, envelope := range []string{"null", "{}", `{"foo":1}`, `"a string"`, "[]"} {
		t.Run(envelope, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK,
				`{"rate_limits":`+envelope+`,"primary":{"usedPercent":99,"windowDurationMins":300}}`))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != 1 {
				t.Fatalf("got %d windows, want the root's primary — an empty envelope hid a 99%% reading",
					len(got.Windows))
			}
			if got.Windows[0].Utilization != 99 {
				t.Errorf("utilization = %v, want 99", got.Windows[0].Utilization)
			}
		})
	}
}

// A numeric value arriving as a string must still be read. A window that
// disappears reads as no information, which reads as room.
func TestNumbersArrivingAsStringsAreStillRead(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK,
		`{"primary":{"usedPercent":"42.5","windowDurationMins":"300","resetsAt":"1787000000"}}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	if len(got.Windows) != 1 {
		t.Fatalf("got %d windows, want 1 — a stringified number deleted the window", len(got.Windows))
	}
	w := got.Windows[0]
	if w.Utilization != 42.5 || w.Duration != 5*time.Hour || w.ResetsAt == nil {
		t.Errorf("window = %+v, want the string values parsed", w)
	}
}

// provider.UsageWindow documents Utilization as 0-100. Values outside
// that are clamped or refused rather than carried through — inert while
// every Codex window is Ignored, and a live hazard the moment one is
// not, because IsOverThreshold's >= 100 fires on 4200 and never fires on
// a fraction.
func TestOutOfRangeReadingsAreNotCarriedThrough(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		windows int
		want    float64
	}{
		{"over 100 is clamped", `{"primary":{"usedPercent":4200}}`, 1, 100},
		{"negative is refused", `{"primary":{"usedPercent":-5}}`, 0, 0},
		{"NaN is refused", `{"primary":{"usedPercent":"NaN"}}`, 0, 0},
		{"infinity is refused", `{"primary":{"usedPercent":"Inf"}}`, 0, 0},
		{"exactly 100 is kept", `{"primary":{"usedPercent":100}}`, 1, 100},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK, c.body))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != c.windows {
				t.Fatalf("got %d windows, want %d", len(got.Windows), c.windows)
			}
			if c.windows == 1 && got.Windows[0].Utilization != c.want {
				t.Errorf("utilization = %v, want %v", got.Windows[0].Utilization, c.want)
			}
		})
	}
}

// A timestamp that is not a plausible time is not carried. Milliseconds
// where seconds were expected lands in the year 58597; a saturating
// float lands in 292277026596.
func TestAnImplausibleResetTimeIsDroppedRatherThanRendered(t *testing.T) {
	for _, body := range []string{
		`{"primary":{"usedPercent":10,"resetsAt":1787000000000}}`,
		`{"primary":{"usedPercent":10,"resetsAt":1e30}}`,
		`{"primary":{"usedPercent":10,"resetsAt":-5}}`,
	} {
		t.Run(body, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK, body))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != 1 {
				t.Fatalf("got %d windows, want 1 — the reading itself is fine", len(got.Windows))
			}
			if got.Windows[0].ResetsAt != nil {
				t.Errorf("ResetsAt = %v, want nil — unknown is better than absurd", got.Windows[0].ResetsAt)
			}
		})
	}
}

// 403 is not 401. Downstream TokenExpired means "this account has no
// capacity" and the message sends the user to `codex login`; a 403 from
// a usage endpoint is more plausibly a workspace or plan refusal, which
// re-logging in will not fix.
func TestForbiddenIsNotReportedAsAnExpiredToken(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusForbidden, `{"error":"workspace_not_permitted"}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if !errors.Is(err, ErrUsageForbidden) {
		t.Fatalf("err = %v, want ErrUsageForbidden", err)
	}
	if errors.Is(err, ErrUsageAuthRejected) {
		t.Error("403 was conflated with a rejected credential")
	}
	if got.TokenExpired {
		t.Error("403 marked the account TokenExpired, which downstream means it has no capacity")
	}
}

// One Codex home serves one account. Returning this machine's reading
// for a different account would be a confident wrong answer.
func TestAReadingIsRefusedWhenItIsNotTheAccountAskedAbout(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, camelBody))

	other := provider.AccountRef{Provider: provider.Codex, AccountID: "someone-else"}
	if _, err := NewUsageSource().Poll(provider.UsageRequest{Account: other}); !errors.Is(err, ErrWrongAccount) {
		t.Fatalf("err = %v, want ErrWrongAccount", err)
	}

	// The account this machine does hold is still served.
	mine := provider.AccountRef{Provider: provider.Codex, AccountID: "user-abc123"}
	if _, err := NewUsageSource().Poll(provider.UsageRequest{Account: mine}); err != nil {
		t.Fatalf("the machine's own account was refused: %v", err)
	}
}

// A 5xx is typed apart from a 4xx: one is the server having a bad
// moment, the other is cux asking wrongly, and a caller deciding whether
// to try again later needs to tell them apart.
func TestServerFailuresAreTypedApartFromClientErrors(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusInternalServerError, ""))
	if _, err := NewUsageSource().Poll(provider.UsageRequest{}); !errors.Is(err, ErrUsageUnavailable) {
		t.Fatalf("err = %v, want ErrUsageUnavailable", err)
	}

	validHome(t)
	usageServer(t, respond(http.StatusNotFound, ""))
	if _, err := NewUsageSource().Poll(provider.UsageRequest{}); errors.Is(err, ErrUsageUnavailable) {
		t.Error("a 404 was typed as a server failure")
	}
}

// Window ids reach diagnostics and come from a server. The same hazard
// this package closed for the capability probe, one file apart.
func TestAWindowIdCannotRepaintTheTerminal(t *testing.T) {
	validHome(t)
	// The ESC arrives as a JSON escape, which is how a server would
	// actually deliver one.
	usageServer(t, respond(http.StatusOK,
		`{"pri\u001b[31mmary":{"usedPercent":10}}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	if len(got.Windows) != 1 {
		t.Fatalf("got %d windows, want 1", len(got.Windows))
	}
	for _, s := range []string{got.Windows[0].ID, got.Windows[0].Label} {
		if strings.ContainsRune(s, 0x1b) {
			t.Error("a raw escape byte survived into a window id or label")
		}
	}
}

// A 90-minute window labelled "1h" is worse than one labelled nothing.
func TestLabelsRoundRatherThanTruncate(t *testing.T) {
	cases := map[float64]string{
		90:    "2h",
		300:   "5h",
		354:   "6h",
		10080: "7d",
		45:    "45m",
	}
	for mins, want := range cases {
		t.Run(want, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK,
				fmt.Sprintf(`{"primary":{"usedPercent":1,"windowDurationMins":%v}}`, mins)))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if got.Windows[0].Label != want {
				t.Errorf("%v minutes labelled %q, want %q", mins, got.Windows[0].Label, want)
			}
		})
	}
}

// The real thing. testdata/codex-usage-0.146.0.json is a captured 200
// from the live endpoint with its identity fields scrubbed.
//
// It exists because #91 built to a recorded shape that turned out wrong
// in three of four field names — the parser found nothing in a response
// that plainly had two windows in it. A fixture taken from the wire is
// the only thing that would have caught that, and is the only thing
// that will catch the next drift.
func TestTheLiveResponseShapeIsParsed(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "codex-usage-0.146.0.json"))
	if err != nil {
		t.Fatalf("reading the captured response: %v", err)
	}
	validHome(t)
	usageServer(t, respond(http.StatusOK, string(b)))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	if len(got.Windows) != 2 {
		ids := make([]string, 0, len(got.Windows))
		for _, w := range got.Windows {
			ids = append(ids, w.ID)
		}
		t.Fatalf("parsed %d windows %v from a real response, want 2", len(got.Windows), ids)
	}

	first, second := got.Windows[0], got.Windows[1]
	if first.ID != "primary_window" || second.ID != "secondary_window" {
		t.Errorf("ids = %q, %q; want the wire names", first.ID, second.ID)
	}
	// Non-zero on purpose in the fixture: a defaulted zero is the failure
	// mode this whole file guards against, and it is indistinguishable
	// from a real zero unless the fixture has real numbers.
	if first.Utilization != 37 {
		t.Errorf("primary utilization = %v, want 37", first.Utilization)
	}
	if second.Utilization != 4 {
		t.Errorf("secondary utilization = %v, want 4", second.Utilization)
	}
	// 18000s and 604800s, in SECONDS. Reading them as minutes would make
	// a five-hour window 5000 hours long.
	if first.Duration != 5*time.Hour {
		t.Errorf("primary duration = %v, want 5h", first.Duration)
	}
	if second.Duration != 7*24*time.Hour {
		t.Errorf("secondary duration = %v, want 7d", second.Duration)
	}
	if first.Label != "5h" || second.Label != "7d" {
		t.Errorf("labels = %q, %q; want 5h and 7d", first.Label, second.Label)
	}
	if first.ResetsAt == nil || second.ResetsAt == nil {
		t.Error("reset_at was not read")
	}
	for _, w := range got.Windows {
		if w.Role != provider.WindowIgnored {
			t.Errorf("window %q has role %v; Codex decides nothing this phase", w.ID, w.Role)
		}
	}
}

// The siblings in a real response are not windows and must not become
// them: credits carries a balance, spend_control a flag.
func TestTheLiveResponseSiblingsAreNotMistakenForWindows(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "codex-usage-0.146.0.json"))
	if err != nil {
		t.Fatal(err)
	}
	validHome(t)
	usageServer(t, respond(http.StatusOK, string(b)))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	for _, w := range got.Windows {
		switch w.ID {
		case "credits", "spend_control", "rate_limit_reset_credits", "rate_limit":
			t.Errorf("%q was reported as a usage window", w.ID)
		}
	}
}

// Seconds and minutes both appear in the wild, and confusing them is not
// a rounding error — it is a five-hour window rendered as 5000 hours.
func TestWindowDurationUnitsAreNotConfused(t *testing.T) {
	cases := map[string]struct {
		body string
		want time.Duration
	}{
		"limit_window_seconds": {`{"rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":18000}}}`, 5 * time.Hour},
		"window_duration_mins": {`{"primary":{"used_percent":1,"window_duration_mins":300}}`, 5 * time.Hour},
		"window_minutes":       {`{"primary":{"used_percent":1,"window_minutes":300}}`, 5 * time.Hour},
		"windowDurationMins":   {`{"primary":{"usedPercent":1,"windowDurationMins":300}}`, 5 * time.Hour},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			validHome(t)
			usageServer(t, respond(http.StatusOK, c.body))

			got, err := NewUsageSource().Poll(provider.UsageRequest{})
			if err != nil {
				t.Fatalf("polling: %v", err)
			}
			if len(got.Windows) != 1 {
				t.Fatalf("parsed %d windows, want 1", len(got.Windows))
			}
			if got.Windows[0].Duration != c.want {
				t.Errorf("duration = %v, want %v", got.Windows[0].Duration, c.want)
			}
		})
	}
}

// The known window names lead, whatever they sort as.
//
// The parser finds any object sibling carrying a utilisation, so the
// known list changes ORDER rather than discovery — which means a test
// using only primary/secondary cannot tell whether the list is honoured
// at all, since those already sort first. A sibling that sorts BEFORE
// them is what makes the ordering observable, and order is a stated
// behaviour: two polls of an unchanged account should render the same.
func TestKnownWindowNamesLeadRegardlessOfSortOrder(t *testing.T) {
	validHome(t)
	usageServer(t, respond(http.StatusOK, `{"rate_limit":{
	  "aaa_window":       {"used_percent": 1, "limit_window_seconds": 60},
	  "secondary_window": {"used_percent": 2, "limit_window_seconds": 604800},
	  "primary_window":   {"used_percent": 3, "limit_window_seconds": 18000}
	}}`))

	got, err := NewUsageSource().Poll(provider.UsageRequest{})
	if err != nil {
		t.Fatalf("polling: %v", err)
	}
	ids := make([]string, 0, len(got.Windows))
	for _, w := range got.Windows {
		ids = append(ids, w.ID)
	}
	want := []string{"primary_window", "secondary_window", "aaa_window"}
	if len(ids) != len(want) {
		t.Fatalf("got %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("order = %v, want the known names first then the rest: %v", ids, want)
		}
	}
}
