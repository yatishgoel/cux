package appserver

import (
	"encoding/json"
	"sync"
)

// Fake is a deterministic app-server for tests.
//
// Phase 8 is mostly protocol work, and protocol work tested only
// against a real binary is protocol work tested rarely, slowly, and
// never for the failure modes that matter -- malformed frames,
// out-of-order responses, duplicate ids, a server that hangs, a server
// that vanishes mid-request. Those are the cases a fixture can produce
// on demand and a real server almost never will.
//
// It is deliberately scriptable rather than clever: a test says what
// the server does, in order, and reads back what the client sent.
type Fake struct {
	t *Pipe

	mu       sync.Mutex
	received []Frame
	handlers map[string]func(Frame) []Frame
	fallback func(Frame) []Frame

	wg     sync.WaitGroup
	closed bool
}

// NewFake returns a fake server and the transport a client should use.
func NewFake() (*Fake, Transport) {
	clientSide, serverSide := NewPipePair()
	f := &Fake{t: serverSide, handlers: map[string]func(Frame) []Frame{}}
	f.wg.Add(1)
	go f.serve()
	return f, clientSide
}

// Handle registers a reply for one method.
//
// The handler returns the frames to send, so a test can model a normal
// reply, an error, a reply plus notifications, several replies, or none
// at all -- which is how a hanging server is expressed.
func (f *Fake) Handle(method string, fn func(Frame) []Frame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[method] = fn
}

// HandleDefault registers a reply for every method without one.
func (f *Fake) HandleDefault(fn func(Frame) []Frame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fallback = fn
}

// Reply is the common case: one successful response.
func Reply(req Frame, result any) []Frame {
	b, err := json.Marshal(result)
	if err != nil {
		return []Frame{{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: -32603, Message: err.Error()}}}
	}
	return []Frame{{JSONRPC: "2.0", ID: req.ID, Result: b}}
}

// Fail is the other common case: one error response.
func Fail(req Frame, code int, msg string) []Frame {
	return []Frame{{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{Code: code, Message: msg}}}
}

// Emit sends a notification, unprompted, the way the real server sends
// remoteControl/status/changed on connect.
func (f *Fake) Emit(method string, params any) error {
	b, _ := json.Marshal(params)
	return f.t.SendFrame(Frame{JSONRPC: "2.0", Method: method, Params: b})
}

// AskClient sends a request FROM the server, which is how the auth
// refusal gate gets exercised.
func (f *Fake) AskClient(id string, method string, params any) error {
	b, _ := json.Marshal(params)
	raw := json.RawMessage(`"` + id + `"`)
	return f.t.SendFrame(Frame{JSONRPC: "2.0", ID: &raw, Method: method, Params: b})
}

// SendRaw writes bytes verbatim, so a test can send something that is
// not valid JSON at all.
func (f *Fake) SendRaw(b []byte) error { return f.t.Send(b) }

// Received returns every frame the client sent, in order.
func (f *Fake) Received() []Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Frame, len(f.received))
	copy(out, f.received)
	return out
}

// Close stops the fake.
func (f *Fake) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	f.mu.Unlock()
	_ = f.t.Close()
	f.wg.Wait()
}

func (f *Fake) serve() {
	defer f.wg.Done()
	for {
		b, err := f.t.Recv()
		if err != nil {
			return
		}
		var fr Frame
		if json.Unmarshal(b, &fr) != nil {
			continue
		}
		f.mu.Lock()
		f.received = append(f.received, fr)
		h, ok := f.handlers[fr.Method]
		if !ok {
			h = f.fallback
		}
		f.mu.Unlock()
		if h == nil || fr.ID == nil {
			continue
		}
		for _, out := range h(fr) {
			if err := f.t.SendFrame(out); err != nil {
				return
			}
		}
	}
}
