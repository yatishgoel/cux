package usage

import (
	"time"

	"github.com/yatishgoel/cux/internal/provider"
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
// The order here is for rendering and for reproducible test output. It
// is NOT a decision order, and the temptation to read it as one is a
// real trap: IsOverThreshold consults 5h before 7d for the hard limit
// and 7d before 5h for the soft threshold — opposite orders — so no
// single sequence can serve both. Iterating WithRole(WindowDecisive) as
// though it were the decision order silently flips the soft-branch
// reason string, which is written into swap history.
type windowSpecEntry struct {
	id       string
	label    string
	role     provider.WindowRole
	duration time.Duration
	get      func(AccountUsage) *Window
	set      func(*AccountUsage, *Window)
}

var windowSpecs = []windowSpecEntry{
	{
		WindowFiveHour, "5h", provider.WindowDecisive, 5 * time.Hour,
		func(u AccountUsage) *Window { return u.FiveHour },
		func(u *AccountUsage, w *Window) { u.FiveHour = w },
	},
	{
		WindowSevenDay, "7d", provider.WindowDecisive, 7 * 24 * time.Hour,
		func(u AccountUsage) *Window { return u.SevenDay },
		func(u *AccountUsage, w *Window) { u.SevenDay = w },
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
		func(u *AccountUsage, w *Window) { u.SevenDaySonnet = w },
	},
	{
		WindowSevenDayOpus, "7d opus", provider.WindowDeprioritising, 7 * 24 * time.Hour,
		func(u AccountUsage) *Window { return u.SevenDayOpus },
		func(u *AccountUsage, w *Window) { u.SevenDayOpus = w },
	},
}

// Snapshot converts a Claude reading into the neutral shape.
//
// Absent windows are omitted rather than zeroed. A nil window means the
// plan does not report it, which every Claude decision already treats as
// "no information" — never as zero utilisation and never as exhausted.
// Emitting it as a zero-valued window would turn "unknown" into "empty",
// which reads as room.
// Note on ordering: the named four are emitted in windowSpecs order and
// Other follows, so a provider that interleaved them sees them
// regrouped on the way back out. Display order only — nothing decides on
// position.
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
	// Windows this struct has no field for, in the order they were
	// stored. Emitted after the named four so a Claude reading — which
	// never has any — produces exactly the snapshot it always did.
	for _, w := range u.Other {
		s.Windows = append(s.Windows, provider.UsageWindow{
			ID:          w.ID,
			Label:       w.Label,
			Role:        provider.WindowRole(w.Role),
			Utilization: w.Utilization,
			ResetsAt:    w.ResetsAt,
			Duration:    w.Duration,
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
// A window Claude has no field for is preserved in Other rather than
// dropped. It used to be dropped, which mirrored the decoder — the
// endpoint has added windows over time and cux tolerates ones it does
// not model — but "tolerate" and "discard" are different, and for a
// provider whose windows are ALL unmodelled the difference is a fully
// exhausted account reporting capacity.
func FromSnapshot(s provider.UsageSnapshot) AccountUsage {
	byID := map[string]*windowSpecEntry{}
	for i := range windowSpecs {
		byID[windowSpecs[i].id] = &windowSpecs[i]
	}

	u := AccountUsage{PolledAt: s.PolledAt, TokenExpired: s.TokenExpired}
	for _, w := range s.Windows {
		spec, known := byID[w.ID]
		if known && (w.Role != spec.role || spec.get(u) != nil) {
			// A known id whose role disagrees with the spec, or a second
			// window claiming an id already filled.
			//
			// Neither may be written into the field: the first is the
			// laundering this function exists to refuse — a
			// deprioritising window read back as decisive — and the
			// second would silently overwrite the first.
			//
			// Neither may be dropped either, now that losing a window
			// fails the whole poll. Dropping made the anti-laundering
			// rule and the anti-loss guard contradict each other, and a
			// provider that tripped it would have had every poll fail
			// forever with its cache entry never updating. Kept as
			// unmodelled instead: preserved, and inert.
			known = false
		}
		if !known {
			// Not one of Claude's four. Kept rather than dropped: a
			// provider whose windows are none of these used to convert
			// to an AccountUsage with every field nil, and nil means
			// "no information", which every consumer reads as room.
			// With a stamped PolledAt that reading looked fresh, so a
			// fully exhausted account reported capacity.
			u.Other = append(u.Other, NamedWindow{
				ID:          w.ID,
				Label:       w.Label,
				Role:        int(w.Role),
				Utilization: w.Utilization,
				ResetsAt:    w.ResetsAt,
				Duration:    w.Duration,
			})
			continue
		}
		// The role match is checked above, where a mismatch is routed to
		// Other rather than dropped.
		spec.set(&u, &Window{Utilization: w.Utilization, ResetsAt: w.ResetsAt})
	}
	return u
}
