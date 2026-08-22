package claude

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/usage"
)

// Nothing tested the usage HTTP path before #63.
//
// usage.Fetch had no direct test at all: it was reached only by tests
// pointing CUX_USAGE_ENDPOINT at a dead server to make a refresh fail,
// which exercised the error branch and nothing else. So the header, the
// 401 contract, the body limit and the decode were all unpinned, on the
// one call in cux that leaves the machine.

func serve(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv(envEndpoint, srv.URL)
}

const goodBody = `{
  "five_hour":        {"utilization": 12.5, "resets_at": "2026-01-01T00:00:00Z"},
  "seven_day":        {"utilization": 40},
  "seven_day_sonnet": {"utilization": 60},
  "seven_day_opus":   {"utilization": 90},
  "some_future_window": {"utilization": 1}
}`

// CLAUDEUSAGE-001: the request cux actually sends.
//
// The beta header is the reason this endpoint answers at all, and it is
// overridable precisely because Anthropic may roll the tag — so both the
// default and the override are pinned.
func TestPollSendsTheOAuthBetaRequest(t *testing.T) {
	var got *http.Request
	serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		fmt.Fprint(w, goodBody)
	})

	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok-123"}); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", got.Method)
	}
	if h := got.Header.Get("Authorization"); h != "Bearer tok-123" {
		t.Errorf("Authorization = %q", h)
	}
	if h := got.Header.Get("anthropic-beta"); h != defaultBetaHdr {
		t.Errorf("anthropic-beta = %q, want %q", h, defaultBetaHdr)
	}
	if h := got.Header.Get("Accept"); h != "application/json" {
		t.Errorf("Accept = %q", h)
	}

	t.Setenv(envBetaHeader, "oauth-2099-01-01")
	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok-123"}); err != nil {
		t.Fatal(err)
	}
	if h := got.Header.Get("anthropic-beta"); h != "oauth-2099-01-01" {
		t.Errorf("override ignored: anthropic-beta = %q", h)
	}
}

// CLAUDEUSAGE-002: every window arrives with its role, and an unknown
// window is carried without being modelled.
func TestPollProducesRoleAnnotatedWindows(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, goodBody) })

	snap, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]provider.WindowRole{
		usage.WindowFiveHour:       provider.WindowDecisive,
		usage.WindowSevenDay:       provider.WindowDecisive,
		usage.WindowSevenDaySonnet: provider.WindowDeprioritising,
		usage.WindowSevenDayOpus:   provider.WindowDeprioritising,
	}
	if len(snap.Windows) != len(want) {
		t.Fatalf("got %d windows, want %d: %+v", len(snap.Windows), len(want), snap.Windows)
	}
	for _, got := range snap.Windows {
		role, known := want[got.ID]
		if !known {
			t.Errorf("unexpected window %q", got.ID)
			continue
		}
		if got.Role != role {
			t.Errorf("%s role = %v, want %v", got.ID, got.Role, role)
		}
	}
	if snap.PolledAt.IsZero() {
		t.Error("PolledAt not stamped on success")
	}
	if snap.TokenExpired {
		t.Error("a 200 marked the token expired")
	}
}

// CLAUDEUSAGE-003: the 401 contract, which is the one the monitor
// branches on.
//
// A rejected token must come back as a snapshot that SAYS it was
// rejected, with a stamped PolledAt, alongside the sentinel. A zero
// PolledAt does not read as "unknown" anywhere in cux — it reads as the
// epoch, which is stale enough to open every staleness gate at once, so
// a pool of expired markers dated 1970 would kill live sessions instead
// of waiting.
func TestPollOn401ReturnsAStampedExpiredSnapshot(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})

	before := time.Now().UTC().Add(-time.Second)
	snap, err := NewUsageSource().Poll(provider.UsageRequest{Token: "stale"})
	if !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("err = %v, want ErrTokenExpired", err)
	}
	if !snap.TokenExpired {
		t.Error("snapshot does not report the token as expired")
	}
	if snap.PolledAt.IsZero() {
		t.Fatal("PolledAt not stamped on the 401 path")
	}
	if snap.PolledAt.Before(before) {
		t.Errorf("PolledAt = %v, want a time from this poll", snap.PolledAt)
	}
	// And it survives the conversion the monitor does before caching.
	back := usage.FromSnapshot(snap)
	if !back.TokenExpired || back.PolledAt != snap.PolledAt {
		t.Errorf("converted = %+v, want the marker and the timestamp intact", back)
	}
}

// A non-200 that is not 401 is an ordinary failure: no snapshot, no
// expired marker, and the body quoted so the user can see why.
func TestPollOnAnotherErrorStatusReportsIt(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream is unwell", http.StatusInternalServerError)
	})

	snap, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok"})
	if err == nil {
		t.Fatal("a 500 succeeded")
	}
	if !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "upstream is unwell") {
		t.Errorf("err = %q, want the status and the body", err)
	}
	if snap.TokenExpired {
		t.Error("a 500 marked the token expired; only a 401 may")
	}
	if !snap.PolledAt.IsZero() {
		t.Error("a failed poll stamped a time it never took")
	}
}

func TestPollRejectsAnEmptyToken(t *testing.T) {
	called := false
	serve(t, func(w http.ResponseWriter, _ *http.Request) { called = true })

	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: ""}); err == nil {
		t.Fatal("polled with no token")
	}
	if called {
		t.Error("an empty token still reached the network")
	}
}

func TestPollReportsAnUndecodableBody(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "not json") })

	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok"}); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("err = %v, want a parse failure quoting the body", err)
	}
}

// The body limit exists so a misbehaving or hostile endpoint cannot make
// cux read without bound on a path that runs at every session start,
// Stop signal and idle check.
func TestPollDoesNotReadAnUnboundedBody(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Padding INSIDE the object, before it closes. Truncating at the
		// limit cuts the document mid-string, so a reader that respects
		// the cap fails to decode; one that does not sees valid JSON.
		// Padding after the close would be trailing whitespace, which
		// decodes either way — the test would pass without testing.
		fmt.Fprint(w, `{"five_hour":{"utilization":1},"pad":"`)
		fmt.Fprint(w, strings.Repeat("x", maxBody*2))
		fmt.Fprint(w, `"}`)
	})

	if _, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok"}); err == nil {
		t.Fatal("read past the body limit and decoded anyway")
	}
}

// The snapshot carries no account. This source is handed a credential,
// not an identity; inventing one would be asserting something it was
// never told.
func TestPollDoesNotInventAnAccount(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, goodBody) })

	snap, err := NewUsageSource().Poll(provider.UsageRequest{Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Account != (provider.AccountRef{}) {
		t.Errorf("Account = %+v, want the zero ref", snap.Account)
	}
}

// The request carries an account the source is free to ignore. Claude's
// endpoint identifies the account from the bearer token, so the field is
// not used — but a source must not fail because it was told more than it
// needs.
func TestPollIgnoresAnAccountItDoesNotNeed(t *testing.T) {
	serve(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, goodBody) })

	req := provider.UsageRequest{
		Token:   "tok",
		Account: provider.AccountRef{Provider: provider.Claude, Email: "a@x.test"},
	}
	if _, err := NewUsageSource().Poll(req); err != nil {
		t.Fatalf("a request carrying an account was refused: %v", err)
	}
}
