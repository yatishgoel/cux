package codexlive

import (
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/provider"
)

// TurnRequested records that cux sent turn/start.
//
// ORIGINATED, not observed: nothing from Codex has confirmed anything
// yet, and the request may still be refused. The phase says "starting"
// rather than "running" for exactly that reason.
func (s *State) TurnRequested(threadID, turnID string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	th := s.thread(threadID, at)
	t := s.turn(turnID, threadID, at)
	if t.Phase == PhaseUnknown {
		t.Phase = PhaseStarting
	}
	th.CurrentTurn = turnID
	th.UpdatedAt = at
}

// Apply folds one event into the state and reports what it changed.
//
// Returns false when the event named a turn already in a terminal
// phase. That is not an error -- notification ordering within a thread
// is not characterised, so a late arrival is expected -- but a terminal
// phase is final, and a `turn/started` arriving after a `turn/completed`
// must not reopen a finished turn.
func (s *State) Apply(e codexevents.Event, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	// EVERY frame is liveness evidence, including unknown ones and ones
	// with no thread. This is the transport's pulse and it is separate
	// from per-turn progress on purpose.
	s.lastFrameAt = at

	if e.ThreadID == "" {
		return true
	}
	th := s.thread(e.ThreadID, at)
	th.UpdatedAt = at
	if e.Parent != "" && e.Parent != e.ThreadID {
		s.link(e.Parent, e.ThreadID, at)
	}

	switch e.Method {
	case "thread/closed", "thread/deleted":
		th.Closed = true
		// A closed thread does NOT terminate its turns here. 8G
		// established that thread lifetime and turn lifetime are
		// different things; inventing a turn outcome from a thread
		// event is the fabrication this package refuses.
		return true
	}

	turnID := e.TurnID
	if turnID == "" {
		// A thread-level event with no turn id applies to whatever turn
		// the thread is running, if any. AwaitingHuman is the case that
		// matters: thread/status/changed carries no turn id.
		turnID = th.CurrentTurn
	}
	if turnID == "" {
		return true
	}
	t := s.turn(turnID, e.ThreadID, at)
	if t.Phase.Terminal() {
		return false
	}
	th.CurrentTurn = turnID

	switch {
	case e.Method == "turn/started":
		t.Phase = PhaseRunning
		if t.StartedAt.IsZero() {
			t.StartedAt = at
		}
		t.LastProgressAt = at

	case e.Terminal:
		switch e.Status {
		case codexevents.StatusCompleted:
			t.Phase = PhaseCompleted
		case codexevents.StatusInterrupted:
			t.Phase = PhaseInterrupted
		case codexevents.StatusFailed:
			t.Phase = PhaseFailed
			t.ErrClass, t.RawErrClass = e.ErrClass, e.RawErrClass
		}
		t.EndedAt = at
		t.LastProgressAt = at
		th.CurrentTurn = ""

	case e.AwaitingHuman:
		t.Phase = PhaseAwaitingHuman
		t.HumanReason = e.HumanReason
		// Entering a human wait IS progress: something happened. What
		// must not count as progress is the silence that follows.
		t.LastProgressAt = at

	case e.Method == "error" && !e.WillRetry && e.ErrClass.AffectsTurn():
		t.Phase = PhaseFailed
		t.ErrClass, t.RawErrClass = e.ErrClass, e.RawErrClass
		t.EndedAt = at
		t.LastProgressAt = at
		th.CurrentTurn = ""

	default:
		// Everything else is progress: a delta, a plan update, a
		// retryable error, an unknown method. A turn that was waiting
		// on a human and is now producing events is working again.
		if t.Phase == PhaseAwaitingHuman {
			t.Phase = PhaseRunning
			t.HumanReason = ""
		}
		if t.Phase == PhaseUnknown {
			// Events for a turn cux never saw start. Recorded as
			// running rather than invented as starting: something is
			// clearly happening.
			t.Phase = PhaseRunning
		}
		t.LastProgressAt = at
	}

	if e.Tokens != nil {
		t.Tokens = *e.Tokens
	}
	return true
}

// Dropped records that the delivery queue could not take an event.
func (s *State) Dropped(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drops += n
}

// Drops reports how many events were lost.
func (s *State) Drops() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.drops
}

// LastFrameAt is when any frame last arrived.
func (s *State) LastFrameAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastFrameAt
}

// Turn returns a copy of one turn's state.
func (s *State) Turn(id string) (TurnState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.turns[id]
	if !ok {
		return TurnState{}, false
	}
	return *t, true
}

// Thread returns a copy of one thread's state.
func (s *State) Thread(id string) (ThreadState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	th, ok := s.threads[id]
	if !ok {
		return ThreadState{}, false
	}
	out := *th
	out.Children = append([]string(nil), th.Children...)
	return out, true
}

// Threads returns a copy of every thread.
func (s *State) Threads() []ThreadState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ThreadState, 0, len(s.threads))
	for _, th := range s.threads {
		c := *th
		c.Children = append([]string(nil), th.Children...)
		out = append(out, c)
	}
	return out
}

// thread and turn find or create. Callers hold the lock.
func (s *State) thread(id string, at time.Time) *ThreadState {
	th, ok := s.threads[id]
	if !ok {
		th = &ThreadState{
			Ref:       provider.SessionRef{Provider: s.provider, ID: id},
			UpdatedAt: at,
		}
		s.threads[id] = th
	}
	return th
}

func (s *State) turn(id, threadID string, at time.Time) *TurnState {
	t, ok := s.turns[id]
	if !ok {
		t = &TurnState{ID: id, ThreadID: threadID, StartedAt: at, LastProgressAt: at}
		s.turns[id] = t
	}
	return t
}

func (s *State) link(parent, child string, at time.Time) {
	p := s.thread(parent, at)
	for _, c := range p.Children {
		if c == child {
			return
		}
	}
	p.Children = append(p.Children, child)
	s.thread(child, at).Parent = parent
}
