package claude

import (
	"github.com/inulute/cux/internal/provider"
	"github.com/inulute/cux/internal/signals"
)

// drainOrder is the order the supervisor must see events in.
//
// It is a priority, not a chronology, and it is the order the poll loop
// has always evaluated its branches in. Two signals written milliseconds
// apart in the opposite order are resolved by this list:
//
//   - a rate limit arriving with a turn failure wins, because a capacity
//     cap needs a different account and a retry would go straight back
//     into the wall;
//   - a turn failure beats an explicit /switch, because the turn is
//     already dead and the retry preserves the session the switch would
//     restart;
//   - a prompt arriving with a stop leaves the turn correctly closed,
//     because the stop is read after the prompt that opened it.
//
// Sorting by arrival or by payload timestamp changes all three, quietly,
// and only under the timing that produced them.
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
