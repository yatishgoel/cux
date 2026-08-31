package codexevents

import (
	"sync"

	"github.com/yatishgoel/cux/internal/appserver"
)

// Source consumes an app-server's notifications.
//
// # The reader loop is sacred
//
// Phase 8 found that inline server-request handlers could starve the
// reader: a handler that blocked stopped the reader, so a refresh
// request queued behind it was never read and never refused. The event
// path must not recreate that shape, and it is the obvious way to
// recreate it -- a consumer that stops reading is a consumer that stops
// the reader.
//
// So delivery is BOUNDED and LOSSY. A full queue drops the event and
// counts it; it never blocks the goroutine that owns the socket. Losing
// an event costs a gap in cux's picture. Blocking the reader costs RPC
// correlation, the refresh refusal, and the watchdog's own evidence --
// everything, including the ability to notice that anything is wrong.
//
// Drops are counted and reported, never silent: a consumer reasoning
// from an incomplete stream should be able to say that it is.
type Source struct {
	events chan Event

	mu     sync.Mutex
	drops  int
	closed bool

	done chan struct{}
	wg   sync.WaitGroup
}

// DefaultBuffer is how many events may queue.
//
// Large enough that a consumer doing ordinary work between reads does
// not lose anything -- one turn's reasoning deltas are hundreds of
// events -- and small enough that a consumer which has stopped reading
// entirely does not grow without bound.
const DefaultBuffer = 1024

// NewSource starts consuming c's notifications.
//
// It also consumes them when nobody is listening, because the client's
// notification channel is itself bounded: a Source that stopped reading
// would push the problem one layer down into the package whose reader
// must never block.
func NewSource(c *appserver.Client, buffer int) *Source {
	if buffer <= 0 {
		buffer = DefaultBuffer
	}
	s := &Source{events: make(chan Event, buffer), done: make(chan struct{})}
	s.wg.Add(1)
	go s.consume(c)
	return s
}

func (s *Source) consume(c *appserver.Client) {
	defer s.wg.Done()
	// Closing the outbound channel is the reader's job and the reader's
	// alone -- Phase 8 fixed a send-on-closed-channel race by making
	// exactly one goroutine responsible. Same rule here.
	defer func() {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		close(s.events)
	}()

	for n := range c.Notifications() {
		e := Parse(n.Method, n.Params)
		select {
		case s.events <- e:
		default:
			// The queue is full. Drop THIS event rather than wait:
			// waiting here is waiting on the reader.
			s.mu.Lock()
			s.drops++
			s.mu.Unlock()
		}
		select {
		case <-s.done:
			return
		default:
		}
	}
}

// Events is the delivery channel. It closes when the connection ends,
// which is how a consumer learns the runtime is gone.
func (s *Source) Events() <-chan Event { return s.events }

// Drops reports how many events the queue could not take.
func (s *Source) Drops() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.drops
}

// Close stops consuming. Idempotent.
//
// It does NOT close the events channel: the consuming goroutine owns
// that, and closing it here is the race Phase 8 already paid for.
func (s *Source) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	select {
	case <-s.done:
	default:
		close(s.done)
	}
}
