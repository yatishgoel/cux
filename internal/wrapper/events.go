package wrapper

import "github.com/yatishgoel/cux/internal/provider"

// EventSource is how the supervisor learns what happened, without
// knowing how the provider told it.
//
// Defined here, at the consumer, and satisfied structurally — the same
// arrangement as Runtime and Sessions.
//
// # Priority is cux's, not the source's
//
// Two events landing in the same tick are resolved by the order of the
// branches in step, and three real behaviors depend on it: a rate limit
// arriving with a turn failure wins, because a retry would go straight
// back into the wall; a turn failure beats an explicit /switch, because
// the turn is already dead and the retry preserves the session the
// switch would restart; and a prompt arriving with a stop leaves the
// turn correctly closed.
//
// That is cux's swap policy and it is the same for every provider, so it
// lives in step and a source cannot change it. Returning the slice in
// any order produces identical decisions. An earlier version of this
// comment said the opposite — that the source decided priority — which
// would have had a second implementer writing an ordering table that
// does nothing, and believing a deliberate reordering had taken effect.
//
// # What the order IS for
//
// Collapsing duplicates. index keeps the first observation of each kind,
// so if a source ever delivers two of a kind in one drain, the one the
// source put first is the one acted on. Claude cannot produce that — one
// file per kind per pid, and a second hook write overwrites the first —
// so the rule is currently unreachable, and it is stated rather than
// relied on.
//
// # What a source must guarantee
//
//   - Drain returns everything pending in one call. The supervisor asks
//     roughly ten times a second and will not come back for a remainder.
//   - Buffering between calls is the source's problem. A transport that
//     pushes must hold events until asked; there is no backpressure here
//     and no partial return, because everything returned has already
//     been consumed.
//   - Within one kind, chronological. The supervisor discards all but
//     the first today, and the fix for that later depends on the
//     ordering being meaningful.
//
// # Read-only, and one kind is cux's own
//
// SwitchRequested is EmitOriginated: cux telling its own supervisor that
// a human asked for a switch. It arrives through this seam but is not
// produced by the provider, and its WRITE side did not move here —
// slashcmd writes the signal file directly. So this interface is a mixed
// channel with a write path for none of it. Tracked as #78, because
// whichever way that resolves changes this interface.
//
// # Consume at read
//
// Whatever the source returns must already have been consumed. Acking
// afterwards would delete a second write that landed between yield and
// ack, and for Claude the writer is a hook the supervisor does not
// coordinate with.
//
// # An absent kind is not a no-op
//
// The sharpest thing to know before writing a second source. The
// supervisor seeds its activity clock at launch and only ever moves it
// forward on PromptSubmitted and TurnCompleted — so a provider that
// never emits them does not merely lose idle migration, it looks idle
// starting auto_swap_idle_after_seconds after launch and gets stopped
// and relaunched while the human is typing. Absence of an event is read
// as absence of a human.
//
// Likewise: no TurnCompleted means hadTurns never becomes true, so every
// relaunch discards the conversation; no CapacityExhausted means
// auto-switch on rate limit never fires; no TurnFailed means
// retry_on_api_error silently does nothing. Tracked as #77.
type EventSource interface {
	// Drain consumes everything pending for this supervisor and returns
	// it in the provider's fixed priority order, highest first.
	Drain(wrapperPID int) []provider.Observation
}

// observed is a small index over one tick's drain: the supervisor asks
// for a kind rather than scanning, so each branch reads as it did when
// it was reading a named file.
type observed map[provider.EventKind]provider.Observation

func index(obs []provider.Observation) observed {
	m := make(observed, len(obs))
	for _, o := range obs {
		// First wins, which no source can currently exercise: Claude's
		// six signals map to six distinct kinds, so a duplicate is not
		// reachable today. Kept, and stated as unreachable rather than
		// dressed up as a resolution, because a batching source could
		// produce one — and if it ever does, the supervisor acts on
		// whichever the source's own ordering put first rather than on
		// whichever happened to be last in a map.
		if _, dup := m[o.Kind]; !dup {
			m[o.Kind] = o
		}
	}
	return m
}

// saw reports whether this kind arrived, and hands back its event. The
// event is zero when the payload would not parse — the caller decides
// what that means, which is the whole reason presence and payload are
// separate.
//
// Non-consuming, deliberately and load-bearingly: TurnCompleted is read
// twice per tick, once at the top for what the stop taught and once for
// the branch that acts on it. Making this delete as its name might
// suggest would silently kill the entire stop branch — no usage refresh,
// no threshold evaluation, no rebalance — so it is named for what it
// does.
func (m observed) saw(kind provider.EventKind) (provider.Event, bool, bool) {
	o, ok := m[kind]
	if !ok {
		return provider.Event{}, false, false
	}
	return o.Event, o.Decoded, true
}
