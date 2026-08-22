package wrapper

import "github.com/inulute/cux/internal/provider"

// EventSource is how the supervisor learns what happened, without
// knowing how the provider told it.
//
// Defined here, at the consumer, and satisfied structurally — the same
// arrangement as Runtime and Sessions.
//
// # Drain, not a channel
//
// It returns everything pending at once, in a fixed order, because
// branch order in the poll loop is a PRIORITY and not a chronology. Two
// signals written milliseconds apart in the opposite order are resolved
// by position today, and three real behaviors depend on it: a rate limit
// arriving with a turn failure wins; a turn failure beats an explicit
// /switch; and a prompt arriving with a stop still leaves the turn
// correctly closed.
//
// A channel-fed loop ordered by arrival, or by payload timestamp, would
// change all three — quietly, and only under the timing that produced
// them. So the source sorts, and the supervisor walks the result.
//
// # Consume at read
//
// Whatever the source returns must already have been consumed. Acking
// afterwards would delete a second write that landed between yield and
// ack, and the writer is a hook the supervisor does not coordinate with.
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
		// First wins. The source returns priority order, so if a kind
		// somehow arrives twice the earlier one is the one that ordering
		// decided should be acted on.
		if _, dup := m[o.Kind]; !dup {
			m[o.Kind] = o
		}
	}
	return m
}

// took reports whether this kind arrived, and hands back its event. The
// event is zero when the payload would not parse — the caller decides
// what that means, which is the whole reason presence and payload are
// separate.
func (m observed) took(kind provider.EventKind) (provider.Event, bool, bool) {
	o, ok := m[kind]
	if !ok {
		return provider.Event{}, false, false
	}
	return o.Event, o.Decoded, true
}
