package usage

import (
	"time"

	"github.com/inulute/cux/internal/provider"
)

// Conversion between Claude's usage shape and the neutral one.
//
// This file is the Claude half of the neutral usage vocabulary: it is
// where Anthropic's window names live, so that provider.UsageSnapshot
// does not have to know them. A Codex adapter will produce the same
// neutral shape from positional windows without either side learning the
// other's vocabulary.
//
// Nothing in cux consumes the neutral shape yet. Phase 5 moves the
// decisions; this phase proves the conversion loses nothing they need.

// Claude's window identifiers, carried verbatim into the neutral shape.
//
// These are the JSON keys Anthropic's usage endpoint returns and the
// keys of the on-disk cache, so they are a wire format rather than a
// naming choice. Reusing them as neutral window ids keeps the mapping
// obvious and means a reader of a neutral snapshot can still find the
// field it came from.
const (
	WindowFiveHour       = "five_hour"
	WindowSevenDay       = "seven_day"
	WindowSevenDaySonnet = "seven_day_sonnet"
	WindowSevenDayOpus   = "seven_day_opus"
)

// windowSpec fixes each Claude window's label and, crucially, its role.
//
// Order matters: it is the order the windows appear in a snapshot, and
// it matches the order IsOverThreshold consults them for the hard-limit
// case. Callers must not depend on it for decisions — they ask for a
// role — but a stable order keeps rendering and test output predictable.
var windowSpecs = []struct {
	id       string
	label    string
	role     provider.WindowRole
	duration time.Duration
	get      func(AccountUsage) *Window
}{
	{
		WindowFiveHour, "5h", provider.WindowDecisive, 5 * time.Hour,
		func(u AccountUsage) *Window { return u.FiveHour },
	},
	{
		WindowSevenDay, "7d", provider.WindowDecisive, 7 * 24 * time.Hour,
		func(u AccountUsage) *Window { return u.SevenDay },
	},
	// The model windows are deprioritising, not decisive, and that is the
	// single most load-bearing line in this file.
	//
	// A user's thresholds express intent about the account-wide windows,
	// and a model window a plan does not report stays absent — which
	// reads as room. So an exhausted Opus window must never make an
	// account look over threshold. It may only make cux prefer a
	// different destination, and only when fully consumed.
	//
	// Promoting either of these to decisive does not fail loudly. It
	// makes an account with ten percent real usage report a hard limit,
	// which then skips both manual-switch guards, can render a healthy
	// pool as exhausted, and removes the drain pass that keeps an
	// all-model-capped pool usable.
	{
		WindowSevenDaySonnet, "7d sonnet", provider.WindowDeprioritising, 7 * 24 * time.Hour,
		func(u AccountUsage) *Window { return u.SevenDaySonnet },
	},
	{
		WindowSevenDayOpus, "7d opus", provider.WindowDeprioritising, 7 * 24 * time.Hour,
		func(u AccountUsage) *Window { return u.SevenDayOpus },
	},
}

// Snapshot converts a Claude reading into the neutral shape.
//
// Absent windows are omitted rather than zeroed. A nil window means the
// plan does not report it, which every Claude decision already treats as
// "no information" — never as zero utilisation and never as exhausted.
// Emitting it as a zero-valued window would turn "unknown" into "empty",
// which reads as room.
func (u AccountUsage) Snapshot(account provider.AccountRef) provider.UsageSnapshot {
	s := provider.UsageSnapshot{
		Account:      account,
		PolledAt:     u.PolledAt,
		TokenExpired: u.TokenExpired,
	}
	for _, spec := range windowSpecs {
		w := spec.get(u)
		if w == nil {
			continue
		}
		s.Windows = append(s.Windows, provider.UsageWindow{
			ID:          spec.id,
			Label:       spec.label,
			Role:        spec.role,
			Utilization: w.Utilization,
			ResetsAt:    w.ResetsAt,
			Duration:    spec.duration,
		})
	}
	return s
}

// FromSnapshot converts a neutral snapshot back into Claude's shape.
//
// The reverse direction exists to make the conversion testable as a
// round trip: a decision taken on the original reading and on the
// rebuilt one must agree, for every reading and every threshold. Without
// it "the conversion loses nothing" would be an assertion rather than a
// property.
//
// A window the neutral snapshot carries but Claude has no field for is
// dropped, which mirrors the decoder: the endpoint has added windows over
// time and cux tolerates ones it does not model.
func FromSnapshot(s provider.UsageSnapshot) AccountUsage {
	u := AccountUsage{PolledAt: s.PolledAt, TokenExpired: s.TokenExpired}
	for _, w := range s.Windows {
		nw := &Window{Utilization: w.Utilization, ResetsAt: w.ResetsAt}
		switch w.ID {
		case WindowFiveHour:
			u.FiveHour = nw
		case WindowSevenDay:
			u.SevenDay = nw
		case WindowSevenDaySonnet:
			u.SevenDaySonnet = nw
		case WindowSevenDayOpus:
			u.SevenDayOpus = nw
		}
	}
	return u
}
