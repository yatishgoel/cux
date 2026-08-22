// Package usage holds what cux knows about how much of each account's
// budget is gone: the reading, the cache it is kept in, and the
// threshold rules the wrapper swaps on.
//
// It no longer fetches anything. The HTTP call, the endpoint, the
// `anthropic-beta` header and the four window names moved to
// internal/providers/claude in #63 — they are one provider's API, and
// the shape of a usage cache is not.
//
// What stays is cux's own and is a user-facing contract:
// usage-cache.json's format (`cux usage show` prints it), the seat-key
// lookup with its legacy email fallback, staleness, window settling, and
// IsOverThreshold. AccountUsage still models a small set of
// always-present windows plus model-specific ones that may appear or
// disappear over time, and Snapshot/FromSnapshot convert it to and from
// the neutral shape — the conversion the monitor does at the boundary.
//
// All on-disk state goes through `atomicfile` at mode 0600.
package usage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
)

// The endpoint, the beta header and their env overrides moved to
// internal/providers/claude in #63 — they are one provider's API, not
// the shape of a usage cache. What stays here is the cache: its file
// name, its on-disk format, and the seat-key lookup, all of which are
// cux's own and a user-facing contract (`cux usage show` prints them).
const cacheFileName = "usage-cache.json"

// Window is one usage interval reported by the API.
type Window struct {
	Utilization float64    `json:"utilization"`         // 0.0–100.0
	ResetsAt    *time.Time `json:"resets_at,omitempty"` // nil if API returned null
}

// AccountUsage is one account's snapshot of every window we care
// about. PolledAt records when this snapshot was captured;
// TokenExpired is set when fetching with the account's stored token
// returned 401 (so the user knows to `claude login` and `cux add`
// again).
type AccountUsage struct {
	FiveHour       *Window   `json:"five_hour,omitempty"`
	SevenDay       *Window   `json:"seven_day,omitempty"`
	SevenDaySonnet *Window   `json:"seven_day_sonnet,omitempty"`
	SevenDayOpus   *Window   `json:"seven_day_opus,omitempty"`
	PolledAt       time.Time `json:"polled_at"`
	TokenExpired   bool      `json:"token_expired,omitempty"`
}

// Cache is the on-disk usage cache, keyed by Account.CacheKey() —
// "uuid|org", so each organization seat gets its own entry. Lookup
// falls back to the bare email for caches written before seat keying.
type Cache map[string]AccountUsage

// StaleAfter is how long a cached reading may stand in for a live one.
// Past it the entry records what was true once, not what is true now, and
// every surface that shows it must say so.
//
// A failed poll leaves the previous entry in place — deliberately, so a
// network blip doesn't erase the pool's last known state — which means age
// is the only evidence that a reading has stopped tracking reality. When
// credentials become unreadable, nothing else distinguishes a twelve-day-old
// number from one fetched a second ago (issue #46).
//
// The bound has to clear the wrapper's coalescing windows (20 s between
// sibling sessions, 2 min for idle ones) by a wide margin. Those windows
// exist so a burst of sessions collapses into a single API sweep instead of
// getting rate-limited (issue #39); a bound anywhere near them would mark
// the whole pool unknown during exactly the load they were built to absorb.
const StaleAfter = 30 * time.Minute

// Age reports how long ago u was polled. ok is false for an entry that was
// never polled, which has no age rather than an age of zero.
func (u AccountUsage) Age(now time.Time) (age time.Duration, ok bool) {
	if u.PolledAt.IsZero() {
		return 0, false
	}
	return now.Sub(u.PolledAt), true
}

// StaleReading reports whether u is old enough to mislead: it was polled,
// and that poll is now too far in the past to stand for the present.
//
// Deliberately not the negation of "fresh". An entry carrying no polled_at
// has an *unknown* age, not a proven stale one — cache files written before
// the field existed look like that — and relabelling those as stale would
// declare a whole pool untrustworthy on no evidence. Surfaces already have
// wording for "no usage data"; that case belongs to them.
func (u AccountUsage) StaleReading(now time.Time) bool {
	age, ok := u.Age(now)
	return ok && age >= StaleAfter
}

// Staleness summarises how much of the cache has stopped tracking reality.
// It is what the banner line is built from.
type Staleness struct {
	Stale  int           // entries present but older than StaleAfter
	Total  int           // entries present for the requested keys
	Oldest time.Duration // age of the oldest stale entry
}

// Any reports whether at least one reading is too old to act on.
func (s Staleness) Any() bool { return s.Stale > 0 }

// All reports whether every reading the pool has is too old to act on.
func (s Staleness) All() bool { return s.Total > 0 && s.Stale == s.Total }

// Lookup returns the reading for one seat, trying the canonical cache key
// first and falling back to the email for legacy entries written before
// the key carried UUIDs.
//
// Every consumer must go through this rather than indexing the map
// directly. A raw cache[email] lookup silently misses any seat whose
// CacheKey() is "uuid|org" — i.e. every organization seat — and yields a
// zero reading that looks like real data.
func (c Cache) Lookup(cacheKey, email string) (AccountUsage, bool) {
	if c == nil {
		return AccountUsage{}, false
	}
	if cacheKey != "" {
		if u, ok := c[cacheKey]; ok {
			return u, true
		}
	}
	if email != "" {
		if u, ok := c[email]; ok {
			return u, true
		}
	}
	return AccountUsage{}, false
}

// Staleness measures the entries stored under cacheKeys. Only entries that
// carry a poll time are counted, so Total is the number of readings whose
// age is knowable and Oldest is always a real measured age.
func (c Cache) Staleness(cacheKeys []string, now time.Time) Staleness {
	var out Staleness
	for _, k := range cacheKeys {
		u, ok := c[k]
		if !ok {
			continue
		}
		age, dated := u.Age(now)
		if !dated {
			continue
		}
		out.Total++
		if age < StaleAfter {
			continue
		}
		out.Stale++
		if age > out.Oldest {
			out.Oldest = age
		}
	}
	return out
}

// HumanAge renders a duration the way the status surfaces do: coarse, and
// never more precise than the number deserves.
func HumanAge(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%.1f d", d.Hours()/24)
	case d >= 2*time.Hour:
		return fmt.Sprintf("%.0f h", d.Hours())
	case d >= time.Minute:
		return fmt.Sprintf("%.0f min", d.Minutes())
	default:
		return "under a minute"
	}
}

// Thresholds are integer percentages 0–100. A threshold of 100 means
// "reactive only" — never preemptively swap on this window.
type Thresholds struct {
	FiveHour int `json:"five_hour"`
	SevenDay int `json:"seven_day"`
}

// Default thresholds.
func DefaultThresholds() Thresholds {
	return Thresholds{FiveHour: 100, SevenDay: 100}
}

// LoadCache reads the on-disk usage cache. A missing file yields an
// empty cache, not an error — fresh installs are normal.
func LoadCache() (Cache, error) {
	b, err := os.ReadFile(cachePath())
	if err != nil {
		if os.IsNotExist(err) {
			return Cache{}, nil
		}
		return nil, fmt.Errorf("usage: read cache: %w", err)
	}
	if len(b) == 0 {
		return Cache{}, nil
	}
	c := Cache{}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("usage: parse cache: %w", err)
	}
	return c, nil
}

// SaveCache writes the usage cache atomically at mode 0600.
func SaveCache(c Cache) error {
	if err := os.MkdirAll(paths.RuntimeDir(), 0o700); err != nil {
		return fmt.Errorf("usage: mkdir runtime: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("usage: marshal cache: %w", err)
	}
	return atomicfile.Write(cachePath(), data, 0o600)
}

// IsOverThreshold reports whether u has crossed either configured
// threshold. Returns the human-readable reason if so; the caller logs
// it into the swap history.
//
// A threshold of 100 means "reactive only" — never trigger preemptively
// on that window. However, when utilization is genuinely at the hard limit
// (100%), the account is blocked regardless of threshold preference, so we
// always return true. This ensures the session-limit case (where Claude Code
// blocks at the UI layer before any tool use, so PostToolUseFailure never
// fires) is still caught by the prompt-submit and stop-signal paths.
//
// We treat a missing window (nil pointer) as "no data, no decision" — never
// as "definitely under threshold."
func IsOverThreshold(u AccountUsage, t Thresholds) (over bool, reason string) {
	// Hard-limit check: genuinely exhausted accounts must always trigger a
	// switch regardless of the configured threshold.
	if u.FiveHour != nil && u.FiveHour.Utilization >= 100 {
		return true, "5h utilization at hard limit (100%)"
	}
	if u.SevenDay != nil && u.SevenDay.Utilization >= 100 {
		return true, "7d utilization at hard limit (100%)"
	}
	if t.SevenDay > 0 && t.SevenDay < 100 && u.SevenDay != nil {
		if u.SevenDay.Utilization >= float64(t.SevenDay) {
			return true, fmt.Sprintf("7d utilization %.0f%% ≥ threshold %d%%",
				u.SevenDay.Utilization, t.SevenDay)
		}
	}
	if t.FiveHour > 0 && t.FiveHour < 100 && u.FiveHour != nil {
		if u.FiveHour.Utilization >= float64(t.FiveHour) {
			return true, fmt.Sprintf("5h utilization %.0f%% ≥ threshold %d%%",
				u.FiveHour.Utilization, t.FiveHour)
		}
	}
	return false, ""
}

// Settled returns u with every window whose reset instant has already
// passed cleared to nil. That window has rolled over, so the utilization
// recorded against it describes a period that is over, not the budget the
// account has now.
//
// nil rather than 0 on purpose: nil is the "unknown" every consumer here
// already handles — IsOverThreshold skips it, usageHasPromptCapacity reads
// it as room, isHardLimitUsage as not-capped — whereas 0 would be a number
// cux invented. The direction is the same one staleness takes: an answer we
// cannot support must not become a reason to move a session.
func (u AccountUsage) Settled(now time.Time) AccountUsage {
	elapsed := func(w *Window) bool {
		return w != nil && w.ResetsAt != nil && !w.ResetsAt.After(now)
	}
	out := u
	if elapsed(out.FiveHour) {
		out.FiveHour = nil
	}
	if elapsed(out.SevenDay) {
		out.SevenDay = nil
	}
	if elapsed(out.SevenDaySonnet) {
		out.SevenDaySonnet = nil
	}
	if elapsed(out.SevenDayOpus) {
		out.SevenDayOpus = nil
	}
	return out
}

// IsOverThresholdAt is IsOverThreshold over a Settled reading, and is what
// every swap decision should call.
//
// IsOverThreshold itself consults only utilization, so a window that reset
// minutes ago still reports its pre-reset figure — enough to swap a session
// off an account that has in fact just recovered. Kept as a separate
// function rather than a signature change so the plain predicate stays
// available for rendering, where the raw recorded number is what a caller
// asking for it wants.
func IsOverThresholdAt(u AccountUsage, t Thresholds, now time.Time) (over bool, reason string) {
	return IsOverThreshold(u.Settled(now), t)
}

// --- internals -------------------------------------------------------------

func cachePath() string {
	return filepath.Join(paths.RuntimeDir(), cacheFileName)
}

// HasAnyWindow reports whether this reading carries any window at all.
//
// The distinction it exists for is between "every window is at zero" and
// "cux modelled none of what was reported". Both look like an
// AccountUsage with four nil pointers, and nil reads as no information,
// which reads as room.
func (u AccountUsage) HasAnyWindow() bool {
	return u.FiveHour != nil || u.SevenDay != nil || u.SevenDaySonnet != nil || u.SevenDayOpus != nil
}
