package claude

import (
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/signals"
)

// drainOrder is the order these signals are read in.
//
// It matches the order of the branches in the supervisor's step, which
// is where priority actually lives — two events in one tick are resolved
// by branch position, not by where they sit in this slice, and a source
// returning them in any order produces identical decisions.
//
// So this list is not policy. It is kept aligned with step's branches
// because a reader comparing the two should not have to hold a
// permutation in their head, and because the one thing slice order does
// decide — which of two same-kind observations survives index's
// first-wins collapse — should be the earlier one.
var drainOrder = []signals.Name{
	signals.SessionStarted,
	signals.RateLimited,
	signals.TurnFailed,
	signals.SwitchRequested,
	signals.PromptSubmitted,
	signals.Stopped,
}

// Events is Claude's event source: cux's own hooks, writing files.
//
// The transport is not Claude's to choose — it is cux's, and it exists
// because Claude Code runs cux's hooks. What is Claude's here is that
// these six signals are the only things it can report, and the order
// they must be resolved in.
type Events struct{}

// NewEvents returns the Claude event source.
func NewEvents() *Events { return &Events{} }

// Drain reads and consumes every pending signal for this supervisor,
// returning them in priority order.
//
// Consumed at read, before returning. Acking afterwards would delete a
// second write that landed between yield and ack, and the writer is a
// hook this process does not coordinate with.
func (e *Events) Drain(wrapperPID int) []provider.Observation {
	var out []provider.Observation
	for _, name := range drainOrder {
		body, ok, _ := signals.Read(wrapperPID, name)
		if !ok {
			continue
		}
		_ = signals.Consume(wrapperPID, name)
		// No context: the supervisor supplies session and account when
		// it has them, and at the moment it reads these files it is
		// learning the session rather than asserting one. The two
		// payloads that carry a session put it on the event themselves.
		obs, ok := signals.ToObservation(name, body, signals.EventContext{})
		if !ok {
			continue
		}
		out = append(out, obs)
	}
	return out
}
