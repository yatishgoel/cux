package appserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// Client is one connection to an app-server.
type Client struct {
	t     Transport
	owner RefreshOwnership

	// notify receives server notifications. Bounded: a server that
	// emits faster than the consumer reads must not grow cux's memory
	// without limit, so the oldest are dropped and the count reported
	// rather than queued for ever.
	notify   chan Notification
	dropped  atomicCounter
	handlers handlers

	// mayAuthenticate gates the CLIENT-to-server direction. The
	// reserved map hardens server-to-client; review pointed out that
	// turn-sending and logout live in the other direction, and that
	// direction had nothing at all.
	mayAuthenticate bool

	// authority, when set, is proof this connection may spend one
	// specific account's quota. Set at construction and never after:
	// there is no moment at which an unauthorised client becomes
	// authorised.
	authority RuntimeAuthority

	mu      sync.Mutex
	nextID  int64
	pending map[string]chan *Frame
	closed  bool
	closeCh chan struct{}
	sendMu  sync.Mutex

	// handlerSlots bounds concurrent server-request handlers.
	handlerSlots chan struct{}

	wg sync.WaitGroup
}

type atomicCounter struct {
	mu sync.Mutex
	n  int
}

func (c *atomicCounter) inc() { c.mu.Lock(); c.n++; c.mu.Unlock() }
func (c *atomicCounter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Options configure a client.
type Options struct {
	// Owner answers whether cux may spend this account's refresh
	// token. Required: a nil Owner is treated as NotOwned rather than
	// as permission, because the failure of forgetting to set it must
	// be the safe one.
	Owner RefreshOwnership
	// NotifyBuffer bounds the notification queue. Zero means a small
	// default.
	NotifyBuffer int
	// MayAuthenticate permits requests that make Codex act on the
	// account's behalf. False by default, which is what makes
	// forgetting it safe.
	MayAuthenticate bool

	// Authority, when set, additionally permits authenticated RUNTIME
	// operations -- the ones that spend quota -- for exactly the
	// account it names. Zero by default, and a zero authority permits
	// nothing.
	//
	// Only codexruntime sets it, and only after verifying the runtime
	// is bound to an active slot whose home matches.
	Authority RuntimeAuthority
}

// New starts a client over a transport and runs its reader.
func New(t Transport, opts Options) *Client {
	owner := opts.Owner
	if owner == nil {
		// Fail closed. A caller that forgot to say who owns the refresh
		// lifecycle has not thereby granted permission.
		owner = NotOwned{}
	}
	buf := opts.NotifyBuffer
	if buf <= 0 {
		buf = 64
	}
	c := &Client{
		t:               t,
		owner:           owner,
		mayAuthenticate: opts.MayAuthenticate,
		authority:       opts.Authority,
		notify:          make(chan Notification, buf),
		pending:         map[string]chan *Frame{},
		closeCh:         make(chan struct{}),
		handlerSlots:    make(chan struct{}, maxHandlers),
	}
	c.wg.Add(1)
	go c.read()
	return c
}

// MayAuthenticate reports whether this connection may send requests
// that act on the account's behalf.
//
// Exported so a caller adopting a client can check that its permissions
// match the home it claims to serve, rather than recording a kind it
// cannot enforce.
func (c *Client) MayAuthenticate() bool { return c.mayAuthenticate }

// Notifications is the stream of server notifications.
//
// Unknown methods are delivered rather than rejected: the server sends
// seventy kinds today and will send more next version, and a client
// that errors on an unknown notification breaks on every upgrade.
func (c *Client) Notifications() <-chan Notification { return c.notify }

// DroppedNotifications reports how many were discarded because the
// consumer fell behind. Reported rather than silently absorbed: a
// caller that has missed events should be able to find out.
func (c *Client) DroppedNotifications() int { return c.dropped.get() }

// Call issues a request and waits for its response.
//
// Correlation is by id, because responses arrive OUT OF ORDER --
// observed against the real 0.146.0 binary returning ids 6, 3, 4, 2 for
// requests issued 2, 3, 4, 6.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	// The outbound gate, before anything is marshalled or sent.
	//
	// Call takes a free-form method string, so without this
	// `Call(ctx, "turn/start", ...)` from a managed home was a
	// one-liner, and so was `account/logout`. Review found exactly that
	// and demonstrated both.
	if err := c.permitted(method); err != nil {
		return err
	}
	return c.call(ctx, method, params, result)
}

// call sends a request whose permission has ALREADY been decided.
//
// Unexported and deliberately so: it is the shared transport half of
// Call and CallRuntime, and the two differ only in how they earn the
// right to reach it. Nothing outside this package can reach it at all,
// which is what makes "there is no free-form path to a turn" a
// property of the package rather than a convention.
func (c *Client) call(ctx context.Context, method string, params any, result any) error {
	raw, err := marshalParams(params)
	if err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.nextID++
	id := fmt.Sprintf("%d", c.nextID)
	ch := make(chan *Frame, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	idRaw := json.RawMessage(`"` + id + `"`)
	if err := c.send(Frame{JSONRPC: "2.0", ID: &idRaw, Method: method, Params: raw}); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		// The waiter goes away; the pending entry is removed by the
		// defer, so a late response is discarded rather than delivered
		// to nobody and leaked.
		return ctx.Err()
	case <-c.closeCh:
		return ErrClosed
	case f := <-ch:
		if f.Error != nil {
			return f.Error
		}
		if result == nil || len(f.Result) == 0 {
			return nil
		}
		return json.Unmarshal(f.Result, result)
	}
}

// Notify sends a client notification, which has no reply.
func (c *Client) Notify(method string, params any) error {
	if err := c.permitted(method); err != nil {
		return err
	}
	raw, err := marshalParams(params)
	if err != nil {
		return err
	}
	return c.send(Frame{JSONRPC: "2.0", Method: method, Params: raw})
}

func marshalParams(params any) (json.RawMessage, error) {
	if params == nil {
		return nil, nil
	}
	b, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("appserver: marshal params: %w", err)
	}
	return b, nil
}

func (c *Client) send(f Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("appserver: marshal frame: %w", err)
	}
	// One writer at a time: two goroutines interleaving bytes on one
	// stream produces frames neither of them sent.
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	// A nil transport is a closed client, not a panic. A Client not
	// built by New has one, and review reached the refusal path on
	// exactly such a client — turning the safest path in the package
	// into a nil dereference.
	if closed || c.t == nil {
		return ErrClosed
	}
	return c.t.Send(b)
}

// read is the single reader. Everything the server says arrives here.
func (c *Client) read() {
	defer c.wg.Done()
	// Only the SENDER closes the notification channel, and the reader is
	// the only sender. Closing it from Close() raced a send in flight —
	// "send on closed channel", caught by running the suite repeatedly
	// and confirmed by -race. Deferred after shutdown so waiters are
	// released first.
	defer close(c.notify)
	defer c.shutdown()

	for {
		b, err := c.t.Recv()
		if err != nil {
			return
		}
		if len(b) > maxFrame {
			// Refuse rather than parse. An oversized frame is either a
			// bug or an attempt to exhaust memory, and neither is worth
			// unmarshalling.
			return
		}
		var f Frame
		if err := json.Unmarshal(b, &f); err != nil {
			// Malformed input from an external process is not fatal to
			// the connection: skip the frame and keep reading, so one
			// bad message does not take out a live session.
			continue
		}
		c.dispatch(&f)
	}
}

func (c *Client) dispatch(f *Frame) {
	switch {
	case f.ID != nil && f.Method != "":
		// A request FROM the server. This is where the gate lives.
		c.serverRequest(f)
	case f.ID != nil:
		c.response(f)
	case f.Method != "":
		c.notification(f)
	}
}

// serverRequest answers a request the server made of cux.
//
// account/chatgptAuthTokens/refresh is the one that matters. Answering
// it makes cux the owner of a rotating, single-use refresh token --
// silently, from inside a library, with no user decision anywhere. So
// it is refused unless a caller has explicitly said cux owns that
// lifecycle, and no production caller says so.
//
// Everything else the server may ask is refused too, with a plain
// method-not-found: cux is an observer here, not an agent host, and a
// client that half-implements approval prompts is worse than one that
// declines them.
func (c *Client) serverRequest(f *Frame) {
	// The reservation is checked FIRST, before any handler lookup and
	// before anything is dereferenced.
	//
	// Checking it here rather than only at registration means a handler
	// installed by some future route — reflection, a map written
	// directly, a merge that reorders the checks — still cannot answer.
	// And refusing before consulting owner matters because a
	// zero-value Client has a nil owner: review reached the refusal
	// path on one and got a nil dereference, which turns the safest
	// path in the package into a crash.
	if Reserved(f.Method) {
		msg := ErrRefreshRefused.Error()
		if c.owner != nil && c.owner.MayRefresh() {
			msg = "appserver: refresh ownership is asserted, but " + f.Method +
				" is reserved and no refresh implementation is wired"
		}
		c.refuse(f, msg)
		return
	}
	fn, ok := c.handlerFor(f.Method)
	if !ok {
		// Nothing registered. Decline explicitly rather than staying
		// silent: the app-server waits for a response, and a server
		// blocked for ever on a client that said nothing is not a safe
		// implementation of anything.
		c.refuse(f, "appserver: cux does not implement "+f.Method)
		return
	}
	// OFF the reader goroutine, but BOUNDED.
	//
	// Handlers used to run inline, which meant a handler that blocked
	// stopped the reader — so a refresh request queued behind it was
	// never read and never refused: the exact silence this package
	// promises never to produce.
	//
	// Bounded because the first fix was not: one goroutine per server
	// request with no limit means a server that floods them spawns
	// without end. Tracked in the WaitGroup too, so Close means the
	// client is actually finished rather than only its reader.
	select {
	case c.handlerSlots <- struct{}{}:
	default:
		c.refuse(f, "appserver: too many server requests in flight")
		return
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() { <-c.handlerSlots }()
		c.runHandler(f, fn)
	}()
}

// runHandler answers one server request on its own goroutine.
func (c *Client) runHandler(f *Frame, fn ServerRequestHandler) {
	// A panic in caller code must not take the process with it, and
	// must still leave the server with an answer.
	defer func() {
		if r := recover(); r != nil {
			c.refuse(f, fmt.Sprintf("appserver: the handler for %s panicked", f.Method))
		}
	}()
	result, err := fn(f.Method, f.Params)
	if err != nil {
		c.refuse(f, err.Error())
		return
	}
	b, mErr := json.Marshal(result)
	if mErr != nil {
		c.refuse(f, mErr.Error())
		return
	}
	_ = c.send(Frame{JSONRPC: "2.0", ID: f.ID, Result: b})
}

// refuse answers a server request with a JSON-RPC error.
func (c *Client) refuse(f *Frame, msg string) {
	_ = c.send(Frame{
		JSONRPC: "2.0", ID: f.ID,
		Error: &RPCError{Code: -32601, Message: msg},
	})
}

func (c *Client) response(f *Frame) {
	var id string
	if err := json.Unmarshal(*f.ID, &id); err != nil {
		var n json.Number
		if json.Unmarshal(*f.ID, &n) == nil {
			id = n.String()
		} else {
			return
		}
	}
	c.mu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	if !ok {
		// A response to a request nobody is waiting for: a duplicate, or
		// one whose caller gave up. Dropping it is correct; blocking or
		// erroring on it is not.
		return
	}
	ch <- f
}

func (c *Client) notification(f *Frame) {
	select {
	case c.notify <- Notification{Method: f.Method, Params: f.Params}:
	default:
		// The consumer is behind. Dropping the newest keeps the queue
		// bounded; the count is reported so a caller can tell it missed
		// something rather than quietly believing it saw everything.
		c.dropped.inc()
	}
}

// Close ends the connection and wakes every waiter.
func (c *Client) Close() error {
	// Closing the transport is what stops the reader: Recv fails, the
	// loop exits, and its defers release the waiters and close the
	// notification channel. Waiting for it is what makes Close mean the
	// client is actually finished.
	err := c.t.Close()
	c.shutdown()
	c.wg.Wait()
	return err
}

// shutdown is idempotent and is what guarantees no waiter blocks for
// ever after a disconnect.
func (c *Client) shutdown() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = map[string]chan *Frame{}
	c.mu.Unlock()

	// Waiters select on closeCh, so closing it releases every one of
	// them. Nothing is sent on their channels: a caller must not be
	// handed a fabricated response just to unblock it.
	_ = pending
	close(c.closeCh)
}
