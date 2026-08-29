package appserver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// NDJSON is the stdio framing: one JSON object per line.
//
// Codex's app-server uses this for --listen stdio:// and, notably, NOT
// for the unix socket, which speaks WebSocket and closes the connection
// on a plain NDJSON line. The two are not interchangeable.
type NDJSON struct {
	r  *bufio.Reader
	w  io.Writer
	c  io.Closer
	mu sync.Mutex

	closeOnce sync.Once
	closeErr  error
}

// NewNDJSON wraps a reader/writer pair.
//
// The writer's Close matters more than it looks: the app-server exits
// when its stdin reaches EOF, which is how a cux-owned server is asked
// to stop, and it is also how three of the first discovery probes
// returned nothing at all before the cause was found.
func NewNDJSON(r io.Reader, w io.Writer, c io.Closer) *NDJSON {
	return &NDJSON{
		// Bounded, so a peer that never sends a newline cannot make the
		// reader grow without limit.
		r: bufio.NewReaderSize(r, 64<<10),
		w: w,
		c: c,
	}
}

// Send writes one frame, newline-terminated.
func (n *NDJSON) Send(b []byte) error {
	if len(b) > maxFrame {
		return ErrFrameTooLarge
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, err := n.w.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("appserver: write: %w", err)
	}
	return nil
}

// Recv reads one frame.
//
// A line longer than maxFrame is refused rather than assembled: the
// app-server is an external process boundary, and a client that will
// buffer an unbounded line can be made to exhaust memory by one that
// misbehaves.
func (n *NDJSON) Recv() ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := n.r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
		if len(buf) > maxFrame {
			return nil, ErrFrameTooLarge
		}
		if !isPrefix {
			break
		}
	}
	if len(buf) == 0 {
		// Blank lines are not frames. Recurse rather than return an
		// empty frame the caller would fail to parse.
		return n.Recv()
	}
	return buf, nil
}

// Close releases the transport, once.
func (n *NDJSON) Close() error {
	n.closeOnce.Do(func() {
		if n.c != nil {
			n.closeErr = n.c.Close()
		}
	})
	return n.closeErr
}

// Pipe is an in-memory transport pair, for tests and for the fixture
// server.
//
// It exists so almost all of Phase 8 can be built and tested without a
// real binary, a real socket, or a credential.
type Pipe struct {
	in  chan []byte
	out chan []byte
	// Both ends share one shutdown, because closing either end of a
	// connection ends it. The once is shared too: a per-Pipe once would
	// let the second Close panic on an already-closed channel, which is
	// exactly what the first version did.
	sd *shutdown
}

type shutdown struct {
	ch   chan struct{}
	once sync.Once
}

func (s *shutdown) close() { s.once.Do(func() { close(s.ch) }) }

// NewPipePair returns two transports wired to each other.
func NewPipePair() (client, server *Pipe) {
	a := make(chan []byte, 32)
	b := make(chan []byte, 32)
	sd := &shutdown{ch: make(chan struct{})}
	return &Pipe{in: a, out: b, sd: sd}, &Pipe{in: b, out: a, sd: sd}
}

// Send delivers a frame to the peer.
func (p *Pipe) Send(b []byte) error {
	cp := make([]byte, len(b))
	copy(cp, b)
	select {
	case <-p.sd.ch:
		return ErrClosed
	case p.out <- cp:
		return nil
	}
}

// Recv waits for a frame from the peer.
func (p *Pipe) Recv() ([]byte, error) {
	select {
	case <-p.sd.ch:
		return nil, io.EOF
	case b, ok := <-p.in:
		if !ok {
			return nil, io.EOF
		}
		return b, nil
	}
}

// Close tears down both directions, once.
func (p *Pipe) Close() error {
	p.sd.close()
	return nil
}

// SendFrame is a convenience for a fixture server writing structured
// frames.
func (p *Pipe) SendFrame(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return p.Send(b)
}
