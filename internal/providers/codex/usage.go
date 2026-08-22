package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Reading Codex usage, read-only.
//
// # The endpoint is Phase 0's, and it is confirmed present
//
// GET https://chatgpt.com/backend-api/wham/usage with an Authorization
// bearer and a ChatGPT-Account-Id header. `/wham/usage` appears as an
// exact standalone string in the installed 0.146.0 binary. An earlier
// note in this repo claimed it was absent; that measurement had been
// taken against the Node shim on PATH rather than the Rust binary it
// spawns, and is withdrawn.
//
// Present is not the same as correct, and it costs nothing to make the
// endpoint overridable, exactly as Claude's is. Nothing here has ever
// been called against production: every test runs against httptest.
//
// # Windows are positional, and their names are not durations
//
// Codex reports `primary` and `secondary`. Phase 0 is explicit that the
// labels ("5h", "weekly", "monthly") are derived CLIENT-SIDE from a
// duration at a five-percent tolerance, and that nothing may key on the
// words primary/secondary as fixed durations. So cux carries the wire
// names through as ids, derives a human label from the duration when one
// is reported, and maps nothing onto Claude's window names. That
// refusal is the whole reason 6C generalised the cache.
//
// # These windows decide nothing
//
// Every window comes back with WindowIgnored. Codex usage is read-only
// this phase, and marking a window Decisive so a dashboard looks tidy
// would silently enrol Codex in Claude's threshold logic — the exact
// failure provider.WindowRole was written to prevent.

const (
	defaultUsageEndpoint = "https://chatgpt.com/backend-api/wham/usage"

	// EnvUsageEndpoint overrides the endpoint, as CUX_USAGE_ENDPOINT
	// does for Claude. Present from the start because the shape of this
	// response is a hypothesis drawn from binary strings and Phase 0
	// notes, not from a call anyone has made.
	EnvUsageEndpoint = "CUX_CODEX_USAGE_ENDPOINT"

	usageTimeout = 10 * time.Second
	maxUsageBody = 256 * 1024

	// accountHeader carries the workspace. The binary contains both
	// casings; HTTP header names are case-insensitive, so either reaches
	// the server as the same header.
	accountHeader = "ChatGPT-Account-Id"
)

// ErrUsageAuthRejected means the endpoint refused the credential.
//
// The token is NOT refreshed in response. Refreshing rotates a
// single-use token and logs out whoever holds the other copy, which in
// Phase 6 is the user's own Codex. The condition is reported and the
// caller decides.
var ErrUsageAuthRejected = errors.New("codex: Codex rejected the stored credential (re-login with `codex login`)")

// ErrUsageRateLimited means the usage endpoint itself is rate limited.
var ErrUsageRateLimited = errors.New("codex: the Codex usage endpoint is rate limiting cux")

// UsageSource polls Codex usage.
//
// Satisfies monitor.UsageSource structurally. It reads its own
// credential — see credential.go — because the monitor's extraction path
// is Claude's, so provider.UsageRequest.Token is accepted and ignored.
type UsageSource struct {
	// Client is the HTTP client. Zero value means a bounded default.
	Client *http.Client
}

// NewUsageSource returns the Codex usage source.
func NewUsageSource() *UsageSource { return &UsageSource{} }

// Poll reads current usage for the Codex login on this machine.
func (s *UsageSource) Poll(req provider.UsageRequest) (provider.UsageSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), usageTimeout)
	defer cancel()

	// req.Token is Claude-shaped and empty here; see credential.go.
	token, login, err := bearer(ctx)
	if err != nil {
		return provider.UsageSnapshot{}, err
	}

	body, status, err := s.get(ctx, token, login.Account.WorkspaceID)
	switch {
	case err != nil:
		return provider.UsageSnapshot{}, err
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// The windows are absent, not zero. A zero reading reads as
		// "plenty of room" to everything downstream.
		return provider.UsageSnapshot{
			Account:      login.Account,
			PolledAt:     time.Now().UTC(),
			TokenExpired: true,
		}, ErrUsageAuthRejected
	case status == http.StatusTooManyRequests:
		return provider.UsageSnapshot{}, ErrUsageRateLimited
	case status >= 500:
		return provider.UsageSnapshot{}, fmt.Errorf("codex: the usage endpoint returned %d", status)
	case status != http.StatusOK:
		return provider.UsageSnapshot{}, fmt.Errorf("codex: the usage endpoint returned %d", status)
	}

	windows, err := parseUsage(body)
	if err != nil {
		return provider.UsageSnapshot{}, err
	}
	return provider.UsageSnapshot{
		Account:  login.Account,
		Windows:  windows,
		PolledAt: time.Now().UTC(),
	}, nil
}

func (s *UsageSource) get(ctx context.Context, token, workspace string) ([]byte, int, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, usageEndpoint(), nil)
	if err != nil {
		// The endpoint may be user-supplied through the env var, so the
		// message names the variable rather than echoing a URL that
		// could carry anything.
		return nil, 0, fmt.Errorf("codex: the usage endpoint is not a usable URL (see %s)", EnvUsageEndpoint)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if workspace != "" {
		r.Header.Set(accountHeader, workspace)
	}
	r.Header.Set("Accept", "application/json")

	client := s.Client
	if client == nil {
		client = &http.Client{Timeout: usageTimeout}
	}
	resp, err := client.Do(r)
	if err != nil {
		// net/http errors quote the URL, and a request error can carry
		// the redirect chain — neither is credential material, but the
		// header is, and some transports include it in a wrapped error.
		// Nothing from err is forwarded.
		return nil, 0, fmt.Errorf("codex: the usage endpoint could not be reached")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBody+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("codex: reading the usage response failed")
	}
	if len(body) > maxUsageBody {
		return nil, resp.StatusCode, fmt.Errorf("codex: the usage response is larger than the %d bytes cux will read",
			maxUsageBody)
	}
	return body, resp.StatusCode, nil
}

// usageEndpoint resolves where to ask.
//
// Extracted so it can be tested without making a request. The first
// version of that test set an empty override and polled, which reached
// production chatgpt.com with a fixture bearer — a real network call
// from a unit test, and the one thing this phase must never do.
func usageEndpoint() string {
	if v := strings.TrimSpace(os.Getenv(EnvUsageEndpoint)); v != "" {
		return v
	}
	return defaultUsageEndpoint
}

// parseUsage reads whatever windows the response carries.
//
// Decoded through a map rather than a struct, because the field spelling
// is genuinely not settled: the installed binary contains THREE window
// shapes — `usedPercent/windowDurationMins/resetsAt`,
// `used_percent/window_duration_mins/resets_at`, and
// `used_percent/window_minutes/resets_at`. A struct committed to one
// silently reads zero for the others, and a zero utilisation reads as
// "plenty of room". Naming every candidate is uglier and correct.
func parseUsage(body []byte) ([]provider.UsageWindow, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		// The body is not quoted. It came from a request carrying a
		// bearer, and a server that echoes headers would put one here.
		return nil, fmt.Errorf("codex: the usage response is not a JSON object")
	}

	// The snapshot may be at the root or under a rate-limits key.
	scope := root
	for _, key := range []string{"rate_limits", "rateLimits"} {
		if raw, ok := root[key]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(raw, &nested); err == nil {
				scope = nested
				break
			}
		}
	}

	var windows []provider.UsageWindow
	for _, name := range windowNames(scope) {
		var fields map[string]any
		if err := json.Unmarshal(scope[name], &fields); err != nil {
			continue // not a window object; some siblings are scalars.
		}
		w, ok := windowFrom(name, fields)
		if !ok {
			continue
		}
		windows = append(windows, w)
	}

	// No windows is a legitimate reading — a fresh account has consumed
	// nothing — and is NOT an error. It is also indistinguishable from a
	// response shape cux cannot read, which is why the caller sees an
	// empty slice and a nil error rather than a fabricated zero window.
	return windows, nil
}

// windowNames returns the candidate window keys, in a stable order.
//
// primary and secondary first because those are the names Codex uses,
// then anything else alphabetically. Order is presentation only —
// provider.UsageSnapshot states that nothing may derive a decision from
// position — but a stable one keeps rendering and cache comparison from
// flapping between polls.
func windowNames(scope map[string]json.RawMessage) []string {
	known := []string{"primary", "secondary"}
	var rest []string
	for name := range scope {
		if name == "primary" || name == "secondary" {
			continue
		}
		rest = append(rest, name)
	}
	sort.Strings(rest)

	var out []string
	for _, name := range known {
		if _, ok := scope[name]; ok {
			out = append(out, name)
		}
	}
	return append(out, rest...)
}

// windowFrom builds one window, accepting every field spelling seen.
func windowFrom(name string, fields map[string]any) (provider.UsageWindow, bool) {
	used, ok := pickFloat(fields, "usedPercent", "used_percent")
	if !ok {
		// Without a utilisation there is no reading. A window defaulted
		// to zero would report an exhausted account as empty.
		return provider.UsageWindow{}, false
	}

	w := provider.UsageWindow{
		ID: name,
		// Ignored, always, this phase. See the package comment.
		Role:        provider.WindowIgnored,
		Utilization: used,
	}
	if mins, ok := pickFloat(fields, "windowDurationMins", "window_duration_mins", "window_minutes"); ok && mins > 0 {
		w.Duration = time.Duration(mins) * time.Minute
	}
	if secs, ok := pickFloat(fields, "resetsAt", "resets_at"); ok && secs > 0 {
		t := time.Unix(int64(secs), 0).UTC()
		w.ResetsAt = &t
	}
	w.Label = label(name, w.Duration)
	return w, true
}

// pickFloat reads the first key present, tolerating a numeric string.
func pickFloat(fields map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := fields[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case json.Number:
			f, err := n.Float64()
			if err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

// label is what a human is shown. Never parsed, by anything.
//
// Derived from the duration, not from the wire name, because Phase 0 is
// explicit that "primary" and "secondary" are positional and carry no
// fixed duration. When the duration is unknown the wire name is shown as
// itself rather than guessed at.
func label(name string, d time.Duration) string {
	switch {
	case d <= 0:
		return name
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
