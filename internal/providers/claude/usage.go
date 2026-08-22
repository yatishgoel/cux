package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/usage"
)

// API endpoint and beta header. Both can be overridden via env vars
// for testing or migration to a future header value, so we don't have
// to ship a new binary if Anthropic rolls the beta tag.
const (
	defaultEndpoint = "https://api.anthropic.com/api/oauth/usage"
	defaultBetaHdr  = "oauth-2025-04-20"
	envEndpoint     = "CUX_USAGE_ENDPOINT"
	envBetaHeader   = "CUX_USAGE_BETA"
	httpTimeout     = 10 * time.Second
	maxBody         = 256 * 1024
)

// ErrTokenExpired is returned by Poll when the API rejects the token
// with 401. The returned snapshot has TokenExpired = true so the caller
// can write it through to the cache without losing the signal.
var ErrTokenExpired = errors.New("usage: token expired (re-login and `cux add`)")

// UsageSource polls Claude's OAuth usage endpoint.
//
// It owns the endpoint, the anthropic-beta header, the body limit, and
// the four window names. It owns nothing about credentials: it is handed
// an access token and never reads, refreshes, or writes one.
type UsageSource struct{}

// NewUsageSource returns the Claude usage source.
func NewUsageSource() *UsageSource { return &UsageSource{} }

// apiResponse is the subset of the usage endpoint's body cux models.
// Unknown fields are ignored by the JSON decoder, which is the right
// behavior — the API has added several non-standard windows over time
// and may add more.
type apiResponse struct {
	FiveHour       *usage.Window `json:"five_hour"`
	SevenDay       *usage.Window `json:"seven_day"`
	SevenDaySonnet *usage.Window `json:"seven_day_sonnet"`
	SevenDayOpus   *usage.Window `json:"seven_day_opus"`
}

// Poll hits the usage API with the given OAuth access token and returns
// the parsed response as a neutral snapshot. Network failures, non-200
// statuses and parse errors all surface as errors; the caller decides
// whether to mark the cached entry stale.
//
// 401 responses are detected and surfaced as ErrTokenExpired so the
// caller can mark the account for re-login. That path stamps PolledAt
// deliberately: a zero timestamp is not "unknown", it is the epoch, and
// a pool of expired markers dated 1970 opens every staleness gate at
// once.
//
// The snapshot carries no account. This source is given a credential,
// not an identity, and inventing one here would be asserting something
// it was never told — the caller knows which account it polled for.
func (s *UsageSource) Poll(want provider.UsageRequest) (provider.UsageSnapshot, error) {
	token := want.Token
	if token == "" {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: empty access token")
	}
	endpoint := os.Getenv(envEndpoint)
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	beta := os.Getenv(envBetaHeader)
	if beta == "" {
		beta = defaultBetaHdr
	}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", beta)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: httpTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: HTTP error: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: read body: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		expired := usage.AccountUsage{TokenExpired: true, PolledAt: time.Now().UTC()}
		return expired.Snapshot(provider.AccountRef{}), ErrTokenExpired
	}
	if resp.StatusCode != http.StatusOK {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: HTTP %d: %s", resp.StatusCode, snippet(body))
	}

	var raw apiResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return provider.UsageSnapshot{}, fmt.Errorf("usage: parse: %w (body: %s)", err, snippet(body))
	}
	reading := usage.AccountUsage{
		FiveHour:       raw.FiveHour,
		SevenDay:       raw.SevenDay,
		SevenDaySonnet: raw.SevenDaySonnet,
		SevenDayOpus:   raw.SevenDayOpus,
		PolledAt:       time.Now().UTC(),
	}
	// Snapshot is what assigns each window its role — decisive for the
	// account-wide windows, deprioritising for the model ones. That
	// annotation is the whole point of the neutral shape, and building
	// the snapshot by hand here would be the place it silently goes
	// missing.
	return reading.Snapshot(provider.AccountRef{}), nil
}

func snippet(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "…"
	}
	return string(b)
}
