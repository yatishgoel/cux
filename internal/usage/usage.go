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
	"strconv"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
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

	// Other holds windows this struct has no field for.
	//
	// Claude reports four windows and they have fields, so a Claude
	// entry never populates this and its on-disk shape is byte-identical
	// to what every previous version wrote. That is the whole design
	// constraint: usage-cache.json is user-facing — `cux usage show`
	// prints it — so the format could not be replaced, only extended.
	//
	// A provider whose windows are none of the four puts them here
	// rather than being flattened into names that do not describe it.
	// Codex reports `primary` and `secondary`, positional rather than
	// named, and calling one of them `five_hour` would be inventing a
	// duration the API never stated.
	//
	// Omitted when empty, so an older cux reading a newer cache decodes
	// every field it knows and ignores this one. It will erase these
	// windows on its next save — that is what wholesale rewriting means
	// and no additive field escapes it — but it degrades an entry to
	// "no extra windows", not to an empty reading with a fresh
	// timestamp.
	Other []NamedWindow `json:"windows,omitempty"`
}

// NamedWindow is a window the four fields cannot hold.
//
// It carries what the neutral shape carries, because the point is to
// round-trip provider.UsageWindow without loss — dropping Role would
// let a deprioritising window be read back as decisive, which is the
// laundering FromSnapshot already refuses for the named four.
type NamedWindow struct {
	ID          string        `json:"id"`
	Label       string        `json:"label,omitempty"`
	Role        int           `json:"role"`
	Utilization float64       `json:"utilization"`
	ResetsAt    *time.Time    `json:"resets_at,omitempty"`
	Duration    time.Duration `json:"duration,omitempty"`
}

// Equal reports whether two readings are the same.
//
// AccountUsage stopped being comparable with == when it gained a slice.
// Written out rather than reached for with reflect.DeepEqual so that a
// field added later has to be considered here.
//
// Order in Other is significant: it is the order the provider reported,
// Snapshot preserves it, and two readings that differ only by a reorder
// compare unequal. A caller asking "did the reading change?" will see a
// pure reorder as a change.
func (u AccountUsage) Equal(v AccountUsage) bool {
	if !u.PolledAt.Equal(v.PolledAt) || u.TokenExpired != v.TokenExpired {
		return false
	}
	if !sameWindow(u.FiveHour, v.FiveHour) || !sameWindow(u.SevenDay, v.SevenDay) ||
		!sameWindow(u.SevenDaySonnet, v.SevenDaySonnet) || !sameWindow(u.SevenDayOpus, v.SevenDayOpus) {
		return false
	}
	if len(u.Other) != len(v.Other) {
		return false
	}
	for i := range u.Other {
		a, b := u.Other[i], v.Other[i]
		if a.ID != b.ID || a.Label != b.Label || a.Role != b.Role ||
			a.Utilization != b.Utilization || a.Duration != b.Duration ||
			!sameTime(a.ResetsAt, b.ResetsAt) {
			return false
		}
	}
	return true
}

func sameWindow(a, b *Window) bool {
	switch {
	case a == nil || b == nil:
		return a == b
	default:
		return a.Utilization == b.Utilization && sameTime(a.ResetsAt, b.ResetsAt)
	}
}

func sameTime(a, b *time.Time) bool {
	switch {
	case a == nil || b == nil:
		return a == b
	default:
		return a.Equal(*b)
	}
}

// Cache is the on-disk usage cache, keyed by Account.CacheKey() —
// "uuid|org", so each organization seat gets its own entry. Lookup
// falls back to the bare email for caches written before seat keying.
type Cache map[string]AccountUsage

// CacheKeyFor namespaces a cache key by provider.
//
// Claude's keys are returned unchanged, and that is the constraint that
// shapes this: usage-cache.json already holds them, `cux usage show`
// prints them, and every entry a user has would miss if the key moved.
// So Claude keeps what it has and everyone else gets a prefix.
//
// Without it, a Codex account and a Claude account sharing an email
// share a cache entry — and store.Account.CacheKey falls back to the
// bare email whenever an account has no uuid and no org, which is every
// personal Claude account today. One provider's reading would answer for
// the other's, and the fresher poll would win.
//
// An unknown provider is namespaced too rather than being refused here:
// this is a key derivation, not an authorisation, and the refusals live
// where a provider is actually acted on.
func CacheKeyFor(id provider.ID, key string) string {
	if id == provider.Claude {
		return key
	}
	// Length-prefixed, not escaped.
	//
	// Escaping the separator and then joining with it is not injective:
	// the runs merge. ("a", "\x00") and ("a\x00", "") both escape-and-join
	// to "a\x00\x00\x00", so two different providers could share a cache
	// entry. The injectivity test found that, having already found the
	// unescaped version.
	//
	// A length prefix makes the id unambiguously recoverable, so no two
	// (provider, key) pairs collide for any inputs at all.
	return strconv.Itoa(len(id)) + cacheKeySep + string(id) + key
}

// The one input for which this is not injective is a CLAUDE key that
// happens to look like a namespaced one — digits, a NUL, a provider id.
// Closing it would mean tagging Claude's keys too, which would move
// every entry in every existing usage-cache.json.
//
// That trade is deliberate: compatibility with what users already have,
// against a collision that needs a NUL inside an email or a uuid.
// store.ValidateEmail admits no NUL, and TestRealCacheKeysContainNoSeparator
// is what says so here rather than in a comment about another file.

// cacheKeySep cannot appear in an email, a uuid, or a provider id, which
// is why it separates them.
const cacheKeySep = "\x00"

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

// WindowCount is how many windows this reading holds, named and other.
//
// Used to prove a conversion lost nothing. A count rather than a
// comparison because the two shapes are different by construction —
// what must match is that every window that went in came out somewhere.
func (u AccountUsage) WindowCount() int {
	n := len(u.Other)
	for _, w := range []*Window{u.FiveHour, u.SevenDay, u.SevenDaySonnet, u.SevenDayOpus} {
		if w != nil {
			n++
		}
	}
	return n
}
