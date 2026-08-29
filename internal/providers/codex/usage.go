package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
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
// # The shape, now measured rather than assumed
//
// Phase 0 recorded this response from source reading and #91 built to
// it. A live 200 against 0.146.0 shows three of the four field names
// were wrong, which is exactly why the endpoint was made overridable
// and never called until a person asked for it:
//
//	recorded                     actual
//	rate_limits / rateLimits     rate_limit          (singular)
//	primary / secondary          primary_window / secondary_window
//	windowDurationMins etc.      limit_window_seconds (SECONDS)
//	resetsAt / resets_at         reset_at
//
// used_percent was right. Every recorded spelling is still accepted —
// they cost nothing and a different build may use them — but the live
// ones are what the parser is now built around, and
// testdata/codex-usage-0.146.0.json is a real captured response with
// its identity fields scrubbed.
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

	maxUsageBody = 256 * 1024

	// maxWindowMinutes and maxResetsAtSeconds bound values that arrive as
	// numbers and are used as time. Ten years of minutes, and a unix
	// second in the year 2100. Neither is a reading; both are what a
	// millisecond timestamp or a saturating float looks like, and
	// time.Unix on 1e30 lands in the year 292277026596.
	maxWindowMinutes   = 10 * 365 * 24 * 60
	maxResetsAtSeconds = 4102444800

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

// ErrWrongAccount means the caller asked about an account this machine's
// Codex home does not hold.
//
// Phase 6 reads one CODEX_HOME, so it can serve exactly one Codex
// account. Returning the machine's reading for a different account
// would be a confident wrong answer; refusing is the honest one, and
// isolating multiple homes is Phase 7's subject.
var ErrWrongAccount = errors.New("codex: this machine's Codex login is a different account")

// ErrUsageForbidden means the endpoint accepted the credential and
// refused the request.
//
// Deliberately distinct from ErrUsageAuthRejected. Conflating them
// marks the account TokenExpired, which downstream means "no capacity",
// and sends the user to `codex login` for something a re-login will not
// fix.
var ErrUsageForbidden = errors.New("codex: Codex refused the usage request for this workspace")

// usageTimeout bounds one poll.
//
// A var so a test can shrink it. Review showed the slow-endpoint test
// injecting a 200ms client — which replaces the default entirely and
// fires long before this deadline, so it verified net/http rather than
// this package: removing BOTH bounds left it green.
var usageTimeout = 10 * time.Second

// ErrUsageUnavailable means the endpoint itself is failing.
//
// Distinct from a 4xx: a caller deciding whether to try again later
// needs to know whether the server had a bad moment or cux asked
// wrongly.
var ErrUsageUnavailable = errors.New("codex: the Codex usage endpoint is unavailable")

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

	// HomeFor resolves the Codex home holding one account's credential.
	//
	// This is the seam #116 exists to add, and where it lives was the
	// decision to make deliberately. Two shapes were available and both
	// were worse.
	//
	// Growing provider.UsageRequest a Home field puts a Codex
	// filesystem path into a provider-NEUTRAL struct. Claude has no
	// home; the next provider will not either. A shared seam that
	// carries one implementation's storage model is how the seam stops
	// being shared.
	//
	// Resolving it inside this package means importing cux's slot store
	// into a Codex adapter — an adapter reaching into the orchestrator's
	// state, which is the direction ARCH-003 exists to forbid.
	//
	// So it is a function the CONSUMER supplies, per poll, keyed on the
	// account the request already names. The adapter learns nothing
	// about how cux stores slots, and the neutral struct stays neutral.
	//
	// A nil HomeFor means the ambient CODEX_HOME: the Phase 6
	// behaviour, which is still right for the machine's native login.
	HomeFor func(provider.AccountRef) (string, error)
}

// NewUsageSource returns a source that reads the machine's native
// Codex login.
func NewUsageSource() *UsageSource { return &UsageSource{} }

// NewUsageSourceIn returns a source that asks homeFor which home holds
// each account's credential.
func NewUsageSourceIn(homeFor func(provider.AccountRef) (string, error)) *UsageSource {
	return &UsageSource{HomeFor: homeFor}
}

// home picks the Codex home this request should be answered from.
func (s *UsageSource) home(ref provider.AccountRef) (string, error) {
	if s.HomeFor == nil {
		h, exists := Home()
		if !exists {
			return "", ErrNoCodexHome
		}
		return h, nil
	}
	return s.HomeFor(ref)
}

// Poll reads current usage for the Codex login on this machine.
func (s *UsageSource) Poll(req provider.UsageRequest) (provider.UsageSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), usageTimeout)
	defer cancel()

	home, err := s.home(req.Account)
	if err != nil {
		return provider.UsageSnapshot{}, err
	}

	// req.Token is Claude-shaped and empty here; see credential.go.
	token, login, err := bearerIn(ctx, home)
	if err != nil {
		return provider.UsageSnapshot{}, err
	}

	// The reading must belong to the account that was asked for.
	//
	// This check mattered in Phase 6 because there was one home and it
	// might not be the right one. It matters MORE now that a resolver
	// chooses the home, because the resolver is the thing that can be
	// wrong: a misconfigured or stale mapping hands back another slot's
	// directory, and without this the poll would succeed and file that
	// slot's reading under this account's key. Two accounts, one
	// reading, and no error anywhere — which is the exact failure
	// provider.UsageRequest's shape exists to prevent.
	//
	// The identity is read from the credential that was actually
	// loaded, so it cannot agree by construction with the account that
	// was requested.
	if req.Account.AccountID != "" && req.Account.AccountID != login.Account.AccountID {
		return provider.UsageSnapshot{}, ErrWrongAccount
	}

	body, status, err := s.get(ctx, token, login.Account.WorkspaceID)
	switch {
	case err != nil:
		return provider.UsageSnapshot{}, err
	case status == http.StatusUnauthorized:
		// The windows are absent, not zero. A zero reading reads as
		// "plenty of room" to everything downstream.
		return provider.UsageSnapshot{
			Account:      login.Account,
			PolledAt:     time.Now().UTC(),
			TokenExpired: true,
		}, ErrUsageAuthRejected
	case status == http.StatusForbidden:
		// NOT TokenExpired, which Claude's sibling also reserves for
		// 401. Downstream, TokenExpired means "this account has no
		// capacity" — hooks refuse a prompt on it — and a 403 from a
		// usage endpoint is more plausibly a workspace or plan refusal
		// than a dead bearer. Telling the user to re-login would not fix
		// it, and marking the account empty would be a lie about why.
		return provider.UsageSnapshot{}, ErrUsageForbidden
	case status == http.StatusTooManyRequests:
		return provider.UsageSnapshot{}, ErrUsageRateLimited
	case status >= 500:
		// Typed apart from a 4xx: one is the server having a bad
		// moment and the other is cux asking wrongly, and a caller
		// deciding whether to try again later needs to tell them apart.
		// The first version produced byte-identical errors for both,
		// which made this arm dead code that read as a distinction.
		return provider.UsageSnapshot{}, fmt.Errorf("%w: %d", ErrUsageUnavailable, status)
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
	endpoint, err := usageEndpoint()
	if err != nil {
		return nil, 0, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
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
	// Refuse redirects, and refuse them HERE rather than only on the
	// default client, so an injected one cannot bypass it.
	//
	// Go strips Authorization when a redirect leaves the original
	// hostname — but isDomainOrSubdomain compares the HOSTNAME only, not
	// the scheme and not the port. So `https://chatgpt.com/...` →
	// `302 http://chatgpt.com/...` keeps the header and puts a live
	// bearer on the wire in clear text, and any subdomain keeps it too.
	// A fixed-shape API GET has no business being redirected, so the
	// answer is not to reason about which hops are safe.
	//
	// Copied rather than mutated: the caller's client is theirs.
	safe := *client
	safe.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := safe.Do(r)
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
func usageEndpoint() (string, error) {
	raw := strings.TrimSpace(os.Getenv(EnvUsageEndpoint))
	if raw == "" {
		return defaultUsageEndpoint, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		// The value is not echoed. It is an env var a wrapper script may
		// have set, and it can carry userinfo.
		return "", fmt.Errorf("codex: %s is not a usable URL", EnvUsageEndpoint)
	}
	// https, or loopback for a test server. Anything else would put a
	// live bearer on the wire in clear text or send it to a host nobody
	// vetted — and the default being pinned to https is worth nothing if
	// the override that replaces it is unchecked.
	if u.Scheme == "https" || isLoopback(u.Hostname()) {
		return raw, nil
	}
	return "", fmt.Errorf("codex: %s must be https (or a loopback address for testing); refusing to send a credential over %q",
		EnvUsageEndpoint, u.Scheme)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

	// The snapshot may sit at the root or under a rate-limits key.
	//
	// An envelope is preferred only when it actually yields windows. The
	// first version switched scope the moment the key unmarshalled at
	// all — so `{"rate_limits":null,"primary":{"usedPercent":99}}`
	// returned ZERO windows and a nil error, which reads as an account
	// with plenty of room. A present-but-empty envelope is an ordinary
	// thing for an API to send, and the wire shape here is explicitly a
	// hypothesis.
	windows := windowsIn(root)
	for _, key := range []string{"rate_limit", "rate_limits", "rateLimits"} {
		raw, ok := root[key]
		if !ok {
			continue
		}
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err != nil {
			continue
		}
		if inner := windowsIn(nested); len(inner) > 0 {
			windows = inner
			break
		}
	}

	// No windows is a legitimate reading — a fresh account has consumed
	// nothing — and is NOT an error. It is also indistinguishable from a
	// response shape cux cannot read, which is why the caller sees an
	// empty slice and a nil error rather than a fabricated zero window.
	return windows, nil
}

// windowsIn reads every window in one object.
func windowsIn(scope map[string]json.RawMessage) []provider.UsageWindow {
	var windows []provider.UsageWindow
	for _, name := range windowNames(scope) {
		var fields map[string]any
		if err := json.Unmarshal(scope[name], &fields); err != nil {
			continue // not a window object; some siblings are scalars.
		}
		if w, ok := windowFrom(name, fields); ok {
			windows = append(windows, w)
		}
	}
	return windows
}

// windowNames returns the candidate window keys, in a stable order.
//
// primary and secondary first because those are the names Codex uses,
// then anything else alphabetically. Order is presentation only —
// provider.UsageSnapshot states that nothing may derive a decision from
// position — but a stable one keeps rendering and cache comparison from
// flapping between polls.
func windowNames(scope map[string]json.RawMessage) []string {
	// The names the live API uses come first. 0.146.0 sends
	// primary_window / secondary_window inside a rate_limit object; the
	// bare primary / secondary spellings are kept because Phase 0
	// recorded them and an older or newer build may yet use them.
	known := []string{"primary_window", "secondary_window", "primary", "secondary"}
	isKnown := func(n string) bool {
		for _, k := range known {
			if n == k {
				return true
			}
		}
		return false
	}
	var rest []string
	for name := range scope {
		if isKnown(name) {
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
	if !ok || !usable(used) || used < 0 {
		// Without a utilisation there is no reading. A window defaulted
		// to zero would report an exhausted account as empty, and a
		// negative one is not a percentage of anything.
		return provider.UsageWindow{}, false
	}
	// provider.UsageWindow documents Utilization as 0-100. An account
	// past its cap is fully consumed by any decision that could ever
	// read this, so clamping is both contract-honest and conservative in
	// the safe direction.
	//
	// What canNOT be detected here: a provider that switches to a
	// FRACTION. 0.425 is a legal 0.425% and an exhausted account
	// reported as almost idle, and nothing in the response distinguishes
	// them. Recorded rather than guessed at.
	if used > 100 {
		used = 100
	}

	w := provider.UsageWindow{
		// firstLine, because these strings reach diagnostics and the
		// wire key is arbitrary bytes from a server. The same hazard
		// this package already closed for the capability probe.
		ID: firstLine(name),
		// Ignored, always, this phase. See the package comment.
		Role:        provider.WindowIgnored,
		Utilization: used,
	}
	// Duration arrives in two units, and getting that wrong is not a
	// rounding error — it is a 5-hour window labelled "5000h". The live
	// 0.146.0 field is limit_window_seconds (18000 for the five-hour
	// window); the minute-named fields are what Phase 0 recorded.
	switch secs, ok := pickFloat(fields, "limit_window_seconds", "window_seconds"); {
	case ok && usable(secs) && secs > 0 && secs < maxWindowMinutes*60:
		w.Duration = time.Duration(secs * float64(time.Second))
	default:
		if mins, ok := pickFloat(fields, "windowDurationMins", "window_duration_mins", "window_minutes"); ok &&
			usable(mins) && mins > 0 && mins < maxWindowMinutes {
			w.Duration = time.Duration(mins * float64(time.Minute))
		}
	}
	// reset_at is the live spelling; resets_at/resetsAt are Phase 0's.
	if secs, ok := pickFloat(fields, "reset_at", "resetsAt", "resets_at"); ok &&
		usable(secs) && secs > 0 && secs < maxResetsAtSeconds {
		t := time.Unix(int64(secs), 0).UTC()
		w.ResetsAt = &t
	}
	w.Label = label(w.ID, w.Duration)
	return w, true
}

// pickFloat reads the first key present, tolerating a numeric string.
//
// The string arm is not decoration: review found the original claiming
// this tolerance in its doc while the only non-float case was
// json.Number, which plain json.Unmarshal into map[string]any never
// produces. A `"usedPercent": "42.5"` therefore deleted the whole
// window — and a window that disappears reads as no information, which
// reads as room.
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
			if f, err := n.Float64(); err == nil {
				return f, true
			}
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

// usable reports whether a number is one cux can carry.
//
// NaN and the infinities are not readings. They survive JSON only as
// strings, which is exactly the path pickFloat now accepts.
func usable(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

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
		return fmt.Sprintf("%dm", int(math.Round(d.Minutes())))
	case d < 24*time.Hour:
		// Rounded, not truncated: a 90-minute window labelled "1h" is
		// worse than one labelled nothing.
		return fmt.Sprintf("%dh", int(math.Round(d.Hours())))
	default:
		return fmt.Sprintf("%dd", int(math.Round(d.Hours()/24)))
	}
}
