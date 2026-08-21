package provider

import "time"

// Neutral usage vocabulary.
//
// cux's usage model names four Claude windows — five_hour, seven_day,
// seven_day_sonnet, seven_day_opus — in struct fields, JSON tags, and
// display strings. Codex reports windows positionally, with labels the
// client derives from a duration at a five-percent tolerance, so a shared
// enum of window names would encode a lie.
//
// Generalising is cheaper than it looks in one respect and far more
// dangerous than it looks in another.
//
// Cheap: nothing in cux does arithmetic on the durations. Every decision
// compares Utilization and ResetsAt; the names are only labels. The
// windows are already just names.
//
// Dangerous: the windows do not have equal standing, and the difference
// is not visible from their names.
//
// # Roles, not a flat map
//
// A named map with one max() over it looks like the obvious neutral
// shape and silently changes swap behavior. Claude's two model windows
// deliberately do NOT drive threshold decisions — a user's thresholds
// express intent about the account-wide windows, and a model window a
// plan does not report stays absent, which reads as room. They are
// consulted in exactly one place, and there in three different ways:
// drain and balanced treat a capped model window as a reason to prefer
// something else, while rebalance treats it as disqualifying.
//
// So a window's standing is a property of the window, and there are
// three kinds of it. Collapsing them breaks at minimum: an account with
// ten percent real usage reporting a hard limit; both manual-switch
// guards being bypassed, because they are skipped at a hard limit; a
// pool with plenty of capacity rendering as exhausted; and drain losing
// the fallback pass that keeps an all-model-capped pool usable.
type WindowRole int

const (
	// WindowIgnored is the zero value: cux has no rule for this window.
	// It is never consulted for anything.
	//
	// Zero-value-is-ignored is the safe default and deliberate. A
	// provider that reports a window cux has never seen — Anthropic has
	// added several over time and may add more — must not have it
	// silently promoted into a decision.
	WindowIgnored WindowRole = iota

	// WindowDecisive may trigger a threshold decision: this account is
	// running out, move off it.
	WindowDecisive

	// WindowDeprioritising may only lower a destination's preference,
	// and only when it is fully consumed. It may never make an account
	// look exhausted, and it may never fire a swap on its own.
	WindowDeprioritising
)

func (r WindowRole) String() string {
	switch r {
	case WindowDecisive:
		return "decisive"
	case WindowDeprioritising:
		return "deprioritising"
	default:
		return "ignored"
	}
}

// UsageWindow is one rate-limit window as a provider reports it.
type UsageWindow struct {
	// ID is the provider's own identifier for the window, carried
	// verbatim. Claude names its windows; Codex numbers them. cux does
	// not translate either into the other's vocabulary.
	ID string

	// Label is what a human should be shown. Never parsed.
	Label string

	// Role is what this window is allowed to decide. See WindowRole.
	Role WindowRole

	// Utilization is percent consumed, 0-100.
	Utilization float64

	// ResetsAt is when the window rolls over, or nil if the provider did
	// not say. Nil is "unknown", never "now" and never "never".
	ResetsAt *time.Time

	// Duration is how long the window spans, or zero if unknown.
	//
	// Recorded but not decided on. Claude's windows are named and their
	// durations implied; Codex's are positional and their labels derived
	// from a duration. Keying any decision on a duration would import
	// one provider's model into the other.
	Duration time.Duration
}

// UsageSnapshot is one account's usage as of one poll.
type UsageSnapshot struct {
	// Account is who this reading is for. A snapshot with no account is
	// not attributable and cannot be cached or compared.
	Account AccountRef

	// Windows are whatever the provider reported, in the provider's own
	// order. A window cux has no rule for is present with the ignored
	// role rather than dropped, so a reading can be shown to a user in
	// full even when cux will not act on part of it.
	Windows []UsageWindow

	// PolledAt is when this reading was taken. A zero value means the
	// age is unknown — which is not the same as old, and must not be
	// treated as stale.
	PolledAt time.Time

	// TokenExpired records that the provider rejected the credential
	// rather than reporting usage. The windows are then absent, not
	// zero.
	TokenExpired bool
}

// Window returns the window with the given id.
func (s UsageSnapshot) Window(id string) (UsageWindow, bool) {
	for _, w := range s.Windows {
		if w.ID == id {
			return w, true
		}
	}
	return UsageWindow{}, false
}

// WithRole returns the windows carrying the given role, in provider
// order.
//
// Callers must ask for the role they are entitled to act on rather than
// iterating Windows, which is what makes the distinction enforceable
// instead of advisory.
func (s UsageSnapshot) WithRole(role WindowRole) []UsageWindow {
	var out []UsageWindow
	for _, w := range s.Windows {
		if w.Role == role {
			out = append(out, w)
		}
	}
	return out
}
