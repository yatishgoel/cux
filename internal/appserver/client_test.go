package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexproto"
)

func newClient(t *testing.T, opts Options) (*Fake, *Client) {
	t.Helper()
	f, tr := NewFake()
	c := New(tr, opts)
	t.Cleanup(func() { c.Close(); f.Close() })
	return f, c
}

// cux refuses to refresh ChatGPT auth tokens.
//
// THE central safety property of this package. On a 401 the app-server
// does not refresh anything itself: it asks whichever client is
// connected to hand back a fresh access token. So the refresh lifecycle
// belongs to whoever answers, and answering would make cux the owner of
// a rotating, single-use token -- silently, from inside a library, with
// no user decision anywhere.
//
// Phase 7 declined to claim that ownership and Phase 7.5 prevented two
// managed COPIES without establishing an authoritative WRITER. This is
// where that stays true when a runtime exists.
func TestCuxRefusesToRefreshAuthTokens(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	if err := f.AskClient("srv-1", codexproto.AuthTokensRefresh, map[string]any{
		"reason":            "unauthorized",
		"previousAccountId": "ws-1",
	}); err != nil {
		t.Fatal(err)
	}

	var reply Frame
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("cux never answered the server's refresh request")
		case <-time.After(10 * time.Millisecond):
		}
		found := false
		for _, fr := range f.Received() {
			if fr.ID != nil && string(*fr.ID) == `"srv-1"` {
				reply, found = fr, true
			}
		}
		if found {
			break
		}
		_ = c
	}

	if reply.Error == nil {
		t.Fatalf("cux ANSWERED the refresh request instead of refusing: %+v", reply)
	}
	if len(reply.Result) != 0 {
		t.Fatalf("cux returned a result to a refresh request: %s", reply.Result)
	}
	// The refusal must be legible. A reader of a log has to be able to
	// tell "cux declined to become the refresh owner" from "cux broke".
	if !strings.Contains(reply.Error.Message, "refresh lifecycle") {
		t.Errorf("the refusal does not say why: %q", reply.Error.Message)
	}
	// And no access token can possibly have been produced.
	if strings.Contains(reply.Error.Message, "accessToken") {
		t.Errorf("the refusal mentions a token: %q", reply.Error.Message)
	}
}

// A nil Owner is not permission.
//
// The failure of forgetting to say who owns the refresh lifecycle must
// be the safe one, because that is the failure somebody will actually
// make.
func TestAMissingOwnerIsTreatedAsNotOwned(t *testing.T) {
	f, _ := newClient(t, Options{}) // no Owner at all

	if err := f.AskClient("srv-1", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"srv-1"`)
	if fr.Error == nil {
		t.Fatal("a client with no declared owner answered a refresh request")
	}
}

// Even an asserted owner gets no refresh, because this package performs
// no credential operations at all.
//
// A future phase that means to own the lifecycle has to add one
// deliberately, at a call site somebody reviews -- not by flipping a
// bool that a library then acts on.
func TestAssertedOwnershipStillPerformsNoRefresh(t *testing.T) {
	f, _ := newClient(t, Options{Owner: fakeOwner{true}})

	if err := f.AskClient("srv-1", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"srv-1"`)
	if fr.Error == nil {
		t.Fatal("asserting ownership produced a token from a package that has no refresh implementation")
	}
	if !strings.Contains(fr.Error.Message, "no refresh implementation") {
		t.Errorf("error = %q, want it to say no implementation is wired", fr.Error.Message)
	}
}

// Every other server request is declined too. cux is an observer here,
// not an agent host, and a client that half-implements approval prompts
// is worse than one that declines them.
func TestOtherServerRequestsAreDeclined(t *testing.T) {
	f, _ := newClient(t, Options{Owner: NotOwned{}})
	for i, m := range []string{"execCommandApproval", "applyPatchApproval", "item/tool/call"} {
		id := string(rune('a' + i))
		if err := f.AskClient(id, m, map[string]any{}); err != nil {
			t.Fatal(err)
		}
		fr := waitForReply(t, f, `"`+id+`"`)
		if fr.Error == nil {
			t.Errorf("cux answered %s instead of declining", m)
		}
	}
}

type fakeOwner struct{ ok bool }

func (o fakeOwner) MayRefresh() bool { return o.ok }

func waitForReply(t *testing.T, f *Fake, id string) Frame {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, fr := range f.Received() {
			if fr.ID != nil && string(*fr.ID) == id {
				return fr
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no reply to %s within the deadline", id)
	return Frame{}
}

// Responses are matched by id, because they arrive out of order.
//
// Observed against the real 0.146.0 binary: requests issued 2, 3, 4, 6
// came back 6, 3, 4, 2. Matching by arrival order would hand every
// caller somebody else's answer.
func TestResponsesAreMatchedByIdNotByOrder(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	// The fake answers in reverse, after a pause, so order cannot
	// accidentally be right.
	var mu sync.Mutex
	var held []Frame
	f.HandleDefault(func(req Frame) []Frame {
		mu.Lock()
		held = append(held, req)
		n := len(held)
		mu.Unlock()
		if n < 3 {
			return nil
		}
		mu.Lock()
		batch := held
		mu.Unlock()
		var out []Frame
		for i := len(batch) - 1; i >= 0; i-- {
			out = append(out, Reply(batch[i], map[string]string{"echo": batch[i].Method})...)
		}
		return out
	})

	type res struct {
		method string
		echo   string
		err    error
	}
	results := make(chan res, 3)
	for _, m := range []string{"one", "two", "three"} {
		go func(m string) {
			var got struct {
				Echo string `json:"echo"`
			}
			err := c.Call(context.Background(), m, map[string]any{}, &got)
			results <- res{m, got.Echo, err}
		}(m)
	}
	for i := 0; i < 3; i++ {
		select {
		case r := <-results:
			if r.err != nil {
				t.Fatalf("%s: %v", r.method, r.err)
			}
			if r.echo != r.method {
				t.Errorf("caller of %q received the answer to %q", r.method, r.echo)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a caller never got its answer")
		}
	}
}

// A response to a request nobody is waiting for is dropped, not
// delivered to somebody else and not fatal.
func TestAnUnmatchedResponseIsDropped(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Handle("real", func(req Frame) []Frame {
		// A duplicate and a response to an id that was never issued.
		out := Reply(req, map[string]string{"v": "ok"})
		out = append(out, out[0])
		bogus := json.RawMessage(`"9999"`)
		out = append(out, Frame{JSONRPC: "2.0", ID: &bogus, Result: json.RawMessage(`{"v":"ghost"}`)})
		return out
	})

	var got struct {
		V string `json:"v"`
	}
	if err := c.Call(context.Background(), "real", nil, &got); err != nil {
		t.Fatal(err)
	}
	if got.V != "ok" {
		t.Errorf("v = %q, want ok", got.V)
	}
	// The connection survives the extras.
	if err := c.Call(context.Background(), "real", nil, &got); err != nil {
		t.Fatalf("the connection did not survive a duplicate response: %v", err)
	}
}

// An RPC error reaches the caller as an error, with its code.
func TestAnRPCErrorReachesTheCaller(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Handle("bad", func(req Frame) []Frame {
		return Fail(req, -32600, "Invalid request: unknown variant `bad`")
	})
	err := c.Call(context.Background(), "bad", nil, nil)
	if err == nil {
		t.Fatal("an RPC error was not reported")
	}
	var rpc *RPCError
	if !errors.As(err, &rpc) {
		t.Fatalf("err = %T, want *RPCError", err)
	}
	if rpc.Code != -32600 {
		t.Errorf("code = %d, want -32600", rpc.Code)
	}
}

// Unknown notifications are delivered, not rejected.
//
// The server sends seventy kinds today and will send more next version.
// A client that errors on one it does not recognise breaks on every
// upgrade.
func TestUnknownNotificationsAreDelivered(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	if err := f.Emit("something/nobody/has/heard/of", map[string]any{"x": 1}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-c.Notifications():
		if n.Method != "something/nobody/has/heard/of" {
			t.Errorf("method = %q", n.Method)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an unknown notification was not delivered")
	}
}

// A malformed frame does not kill the connection.
//
// One bad message from an external process must not take out a live
// session.
func TestAMalformedFrameDoesNotKillTheConnection(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Handle("ok", func(req Frame) []Frame { return Reply(req, map[string]string{"v": "fine"}) })

	if err := f.SendRaw([]byte("{not json at all")); err != nil {
		t.Fatal(err)
	}
	var got struct {
		V string `json:"v"`
	}
	if err := c.Call(context.Background(), "ok", nil, &got); err != nil {
		t.Fatalf("the connection died on a malformed frame: %v", err)
	}
	if got.V != "fine" {
		t.Errorf("v = %q", got.V)
	}
}

// A disconnect wakes every waiter rather than leaving one blocked for
// ever.
func TestADisconnectWakesPendingCallers(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Handle("hang", func(Frame) []Frame { return nil }) // never answers

	done := make(chan error, 1)
	go func() { done <- c.Call(context.Background(), "hang", nil, nil) }()
	time.Sleep(50 * time.Millisecond)
	f.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a pending call returned success after a disconnect")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a pending caller was left blocked by a disconnect")
	}
}

// A cancelled context releases its caller and does not leak the pending
// entry.
func TestACancelledCallReleasesItsCaller(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Handle("hang", func(Frame) []Frame { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Call(ctx, "hang", nil, nil) }()
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a cancelled caller was not released")
	}
	// A late response for the abandoned id must not wedge anything.
	// Bounded, because "hang" never answers by design: an unbounded
	// call here would block for ever, which is the CLIENT behaving
	// correctly and the test being wrong.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	if err := c.Call(ctx2, "hang", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second call after a cancellation returned %v, want a deadline", err)
	}
}

// A call on a closed client fails rather than blocking.
func TestCallingAClosedClientFails(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.Close()
	c.Close()
	if err := c.Call(context.Background(), "anything", nil, nil); err == nil {
		t.Fatal("a call on a closed client succeeded")
	}
}

// The notification queue is bounded, and what it dropped is reported.
//
// A server that emits faster than the consumer reads must not grow
// cux's memory without limit; a caller that missed events should be
// able to find out rather than quietly believing it saw everything.
func TestNotificationsAreBoundedAndDropsAreReported(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}, NotifyBuffer: 4})
	for i := 0; i < 200; i++ {
		if err := f.Emit("flood", map[string]int{"i": i}); err != nil {
			break
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && c.DroppedNotifications() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if c.DroppedNotifications() == 0 {
		t.Fatal("a flood of notifications reported no drops; the queue is not bounded, or drops are not counted")
	}
}
