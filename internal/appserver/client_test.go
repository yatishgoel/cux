package appserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// wireClient is for tests about the TRANSPORT rather than the policy:
// correlation, framing, disconnects, malformed input.
//
// MayAuthenticate is set because those tests use invented method names
// like "one" and "hang", which the classification correctly treats as
// unknown and refuses on a credential-holding connection. Making that
// explicit here beats loosening the policy so fixtures keep working —
// the policy refusing an unclassified method is the property, not an
// inconvenience.
func wireClient(t *testing.T) (*Fake, *Client) {
	t.Helper()
	return newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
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
	if !strings.Contains(fr.Error.Message, "reserved") {
		t.Errorf("error = %q, want it to say the method is reserved", fr.Error.Message)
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
	f, c := wireClient(t)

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
	f, c := wireClient(t)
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
	f, c := wireClient(t)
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
	f, c := wireClient(t)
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
	f, c := wireClient(t)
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
	f, c := wireClient(t)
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
	f, c := wireClient(t)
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
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true, NotifyBuffer: 4})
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

// A caller cannot register a handler for the refresh request.
//
// The sabotage the Phase 8 brief names by hand: "allow registration of
// a refresh handler → test MUST fail".
//
// Refusing at registration matters more than it looks. A generic
// RegisterHandler with no reservation would let a later phase — or a
// well-meaning patch — take ownership of a rotating single-use refresh
// token by adding one line, with no review of the credential
// consequence and no user decision anywhere.
//
// And it REFUSES rather than accepting and ignoring: silently accepting
// would let a caller believe cux was answering refresh requests when it
// was not, which is a false sense of a working integration around the
// one operation that must not silently work.
func TestARefreshHandlerCannotBeRegistered(t *testing.T) {
	_, c := newClient(t, Options{Owner: NotOwned{}})

	err := c.Handle(codexproto.AuthTokensRefresh, func(string, json.RawMessage) (any, error) {
		return map[string]string{"accessToken": "should never happen"}, nil
	})
	if err == nil {
		t.Fatal("a handler for the refresh request was accepted")
	}
	if !errors.Is(err, ErrReservedMethod) {
		t.Errorf("err = %v, want ErrReservedMethod", err)
	}
	if !Reserved(codexproto.AuthTokensRefresh) {
		t.Error("the refresh method is not reserved")
	}
}

// And even if a handler somehow existed, the reservation is checked
// before any lookup.
//
// Two layers over one rule, because the rule is worth two: registration
// can be bypassed by a future route — a map written directly, a merge
// that reorders things — and this one still refuses.
func TestTheReservationIsCheckedBeforeAnyHandlerLookup(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	// Reach past the registration refusal, the way a careless future
	// change would.
	c.handlers.mu.Lock()
	c.handlers.m = map[string]ServerRequestHandler{
		codexproto.AuthTokensRefresh: func(string, json.RawMessage) (any, error) {
			return map[string]string{"accessToken": "leaked", "chatgptAccountId": "w"}, nil
		},
	}
	c.handlers.mu.Unlock()

	if err := f.AskClient("srv-9", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"srv-9"`)
	if fr.Error == nil {
		t.Fatal("a directly installed handler answered the refresh request")
	}
	if strings.Contains(string(fr.Result), "leaked") {
		t.Fatal("a token reached the server")
	}
}

// A registered handler for a NON-reserved request is answered, so the
// reservation is a targeted refusal rather than a broken registry.
func TestANonReservedHandlerIsAnswered(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	if err := c.Handle("item/tool/requestUserInput", func(m string, p json.RawMessage) (any, error) {
		return map[string]string{"answered": m}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.AskClient("srv-2", "item/tool/requestUserInput", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"srv-2"`)
	if fr.Error != nil {
		t.Fatalf("a registered handler was not used: %v", fr.Error)
	}
	if !strings.Contains(string(fr.Result), "item/tool/requestUserInput") {
		t.Errorf("result = %s", fr.Result)
	}
}

// A handler that fails produces an error response, never silence.
//
// The app-server waits for a response, and a server blocked for ever on
// a client that said nothing is not a safe implementation of anything.
func TestAFailingHandlerStillAnswers(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	if err := c.Handle("item/tool/call", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("cannot do that")
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.AskClient("srv-3", "item/tool/call", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"srv-3"`)
	if fr.Error == nil {
		t.Fatal("a failing handler produced no response at all")
	}
	if !strings.Contains(fr.Error.Message, "cannot do that") {
		t.Errorf("message = %q", fr.Error.Message)
	}
}

// A near-miss spelling of a reserved method cannot be registered.
//
// Exact string matching was not enough. Review registered a handler for
// "account/chatgptAuthTokens/Refresh" — one capital letter — and it was
// ACCEPTED, so a server that ever sent that spelling would have been
// answered with a real access token.
//
// Today's server sends the canonical name, so it was not live. But the
// whole claim of the reservation is that it survives a careless future
// patch, and a one-character case slip is exactly the patch that would
// sail through review.
func TestNearMissSpellingsOfAReservedMethodAreAlsoRefused(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	for i, spelling := range []string{
		"account/chatgptAuthTokens/Refresh",
		"ACCOUNT/CHATGPTAUTHTOKENS/REFRESH",
		"  account/chatgptAuthTokens/refresh  ",
		"account/chatgptAuthTokens/refresh\n",
	} {
		if !Reserved(spelling) {
			t.Errorf("%q is not treated as reserved", spelling)
		}
		if err := c.Handle(spelling, func(string, json.RawMessage) (any, error) {
			return map[string]string{"accessToken": "leaked"}, nil
		}); !errors.Is(err, ErrReservedMethod) {
			t.Errorf("Handle(%q) = %v, want ErrReservedMethod", spelling, err)
		}
		// And the server asking with that spelling is refused.
		id := "near" + string(rune('a'+i))
		if err := f.AskClient(id, spelling, map[string]any{"reason": "unauthorized"}); err != nil {
			t.Fatal(err)
		}
		fr := waitForReply(t, f, `"`+id+`"`)
		if fr.Error == nil || strings.Contains(string(fr.Result), "leaked") {
			t.Errorf("%q was answered: %+v", spelling, fr)
		}
	}
}

// A handler that blocks must not stop the refusal.
//
// Handlers used to run inline on the single reader goroutine, so one
// that waited stopped the reader — and a refresh request queued behind
// it was never read and never refused. Review demonstrated exactly
// that: the silence this package promises never to produce.
func TestABlockingHandlerDoesNotStarveTheRefusal(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	if err := c.Handle("item/tool/requestUserInput", func(string, json.RawMessage) (any, error) {
		<-release
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.AskClient("blocking", "item/tool/requestUserInput", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	// The refresh request arrives BEHIND the blocked handler.
	if err := f.AskClient("refresh", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"refresh"`)
	if fr.Error == nil {
		t.Fatal("the refresh request was answered rather than refused")
	}
}

// A panicking handler still answers, and does not take the process.
func TestAPanickingHandlerStillAnswers(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})
	if err := c.Handle("item/tool/call", func(string, json.RawMessage) (any, error) {
		panic("caller code went wrong")
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.AskClient("boom", "item/tool/call", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"boom"`)
	if fr.Error == nil {
		t.Fatal("a panicking handler produced no response")
	}
	if !strings.Contains(fr.Error.Message, "panicked") {
		t.Errorf("message = %q", fr.Error.Message)
	}
}

// A zero-value client refuses rather than crashing.
//
// The refusal path dereferenced owner before answering, so a Client not
// built by New — which review constructed — turned the safest path in
// the package into a nil-pointer panic.
func TestAZeroValueClientRefusesWithoutPanicking(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("a zero-value client panicked on the refusal path: %v", r)
		}
	}()
	c := &Client{}
	id := json.RawMessage(`"x"`)
	// No transport, so the send fails — the point is that it does not
	// panic before getting there.
	c.serverRequest(&Frame{ID: &id, Method: codexproto.AuthTokensRefresh})
}

// The outbound gate: what a connection may and may not send.
func TestTheOutboundGateRefusesAuthenticatingAndCredentialRequests(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mayAuthenticate bool
		method          string
		wantRefused     bool
	}{
		{"a turn from a non-authenticating connection", false, "turn/start", true},
		{"a resume from a non-authenticating connection", false, "thread/resume", true},
		{"a steer from a non-authenticating connection", false, "turn/steer", true},
		// Phase 10: a turn is refused even on a connection that may
		// authenticate. Authenticating READS are allowed there; a turn
		// spends quota and is reachable only through the typed runtime
		// capability, never by method name.
		{"a turn is refused even when authenticating", true, "turn/start", true},
		{"a steer is refused even when authenticating", true, "turn/steer", true},
		{"an authenticating read is still allowed", true, codexproto.AccountRateRead, false},
		{"logout, even when authenticating", true, "account/logout", true},
		{"login, even when authenticating", true, "account/login/start", true},
		{"a read is always allowed", false, "thread/loaded/list", false},
		{"case does not evade the gate", false, "TURN/START", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: tc.mayAuthenticate})
			f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err := c.Call(ctx, tc.method, map[string]any{}, nil)
			refused := errors.Is(err, ErrMethodNotPermitted)
			if refused != tc.wantRefused {
				t.Errorf("Call(%s) refused=%v (err=%v), want refused=%v", tc.method, refused, err, tc.wantRefused)
			}
			// A refused request never reaches the wire.
			if tc.wantRefused {
				time.Sleep(100 * time.Millisecond)
				for _, fr := range f.Received() {
					if strings.EqualFold(fr.Method, tc.method) {
						t.Errorf("%s was transmitted despite being refused", tc.method)
					}
				}
			}
		})
	}
}

// A method nobody classified is refused where a credential is at stake.
//
// This is the allow-list's whole reason for existing. The first version
// was a DENY-list — two sets of dangerous methods, everything else
// permitted — which is backwards for a protocol with ninety client
// requests today and more in every release: a method Codex adds next
// version would have been allowed from a managed home automatically,
// with nobody having looked at it.
func TestAnUnclassifiedFutureMethodIsRefusedWhereACredentialIsAtStake(t *testing.T) {
	future := "thread/someCapabilityInventedNextYear"
	if Classify(future) != ClassUnknown {
		t.Fatalf("%s is already classified; pick a name that is not", future)
	}

	// A connection holding a credential cux does not own: refused.
	f, c := newClient(t, Options{Owner: NotOwned{}})
	f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Call(ctx, future, map[string]any{}, nil); !errors.Is(err, ErrMethodNotPermitted) {
		t.Errorf("an unknown method was permitted: %v", err)
	}
	// And it never reached the wire. Given a moment first: the fixture
	// records on its own goroutine, so an immediate check is a race
	// that lets a transmitted frame go unseen.
	time.Sleep(200 * time.Millisecond)
	for _, fr := range f.Received() {
		if fr.Method == future {
			t.Error("an unknown method was transmitted before being refused")
		}
	}
}

// The classification covers what cux actually sends, and says what each
// thing is.
func TestTheClassificationIsExplicitAboutWhatEachMethodDoes(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   Class
	}{
		{codexproto.ThreadList, ClassReadOnly},
		{codexproto.ThreadRead, ClassReadOnly},
		{codexproto.ThreadLoaded, ClassReadOnly},
		{codexproto.Initialize, ClassReadOnly},
		// Their own class, not local-mutation: archive and rename
		// genuinely are local and look harmless, so a later phase
		// relaxing that class on managed homes is plausible — and
		// resume and fork would ride along on a name that says they
		// are equally proven. They are not.
		{codexproto.ThreadResume, ClassUnproven},
		{codexproto.ThreadFork, ClassUnproven},
		{codexproto.TurnInterrupt, ClassLocalMutation},
		{"thread/archive", ClassLocalMutation},
		// Runtime evidence, not a reading of the name: a real server
		// refuses both without a credential.
		{codexproto.AccountRateRead, ClassAuthenticating},
		{"account/usage/read", ClassAuthenticating},
		{"turn/start", ClassAuthenticatedRuntime},
		{codexproto.TurnSteer, ClassAuthenticatedRuntime},
		{"account/logout", ClassCredentialMutation},
		{"account/login/start", ClassCredentialMutation},
		{"nothing/at/all", ClassUnknown},
		// Case does not change what a thing is.
		{"TURN/START", ClassAuthenticatedRuntime},
		{"  account/logout  ", ClassCredentialMutation},
	} {
		if got := Classify(tc.method); got != tc.want {
			t.Errorf("Classify(%q) = %v, want %v", tc.method, got, tc.want)
		}
	}
}

// Credential mutation is refused on EVERY connection, including one
// that may otherwise authenticate.
func TestCredentialMutationIsRefusedEvenWhenAuthenticationIsPermitted(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
	f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	for _, m := range []string{"account/logout", "account/login/start", "account/login/cancel", "mcpServer/oauth/login"} {
		if err := c.Call(ctx, m, map[string]any{}, nil); !errors.Is(err, ErrMethodNotPermitted) {
			t.Errorf("%s was permitted on an authenticating connection: %v", m, err)
		}
		time.Sleep(100 * time.Millisecond)
		for _, fr := range f.Received() {
			if strings.EqualFold(fr.Method, m) {
				t.Errorf("%s reached the wire", m)
			}
		}
	}
}

// A reserved method is refused in the OUTBOUND direction too.
//
// Neither reserved method is a client request in 0.146.0, so this is
// not reachable today — but the reservation should hold in both
// directions for the same reason Handle refuses it: so it survives a
// future server that accepts one.
func TestAReservedMethodIsNeverSentEither(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
	f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	for _, m := range []string{codexproto.AuthTokensRefresh, "attestation/generate", "ACCOUNT/CHATGPTAUTHTOKENS/REFRESH"} {
		if err := c.Call(ctx, m, map[string]any{}, nil); !errors.Is(err, ErrMethodNotPermitted) {
			t.Errorf("Call(%s) = %v, want ErrMethodNotPermitted", m, err)
		}
	}
	time.Sleep(150 * time.Millisecond)
	for _, fr := range f.Received() {
		if Reserved(fr.Method) {
			t.Errorf("a reserved method reached the wire: %s", fr.Method)
		}
	}
}

// Concurrent server-request handlers are bounded, and the bound is
// answered rather than queued.
//
// One goroutine per server request with no limit means a server that
// floods them spawns without end. Beyond the bound a request gets an
// error — an answer the server can act on beats a goroutine it will
// wait behind.
func TestServerRequestHandlersAreBounded(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}})

	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	if err := c.Handle("item/tool/call", func(string, json.RawMessage) (any, error) {
		<-release
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}

	// An unbounded client blocks its reader on the send, stops draining
	// the socket, and then blocks the fixture's writer below too. The
	// timer is what turns that deadlock into a verdict.
	timer := time.AfterFunc(2*time.Second, unblock)
	defer timer.Stop()

	// Far more than the bound, all of which block in the handler.
	for i := 0; i < maxHandlers*3; i++ {
		if err := f.AskClient(fmt.Sprintf("h%d", i), "item/tool/call", map[string]any{}); err != nil {
			break
		}
	}

	// Some were refused rather than queued, and the refusal says why.
	// The wait is bounded and then the handlers are released, because
	// an unbounded client blocks its reader on the send: the test must
	// end in a verdict, not in a deadlock.
	refused := func() int {
		var n int
		for _, fr := range f.Received() {
			if fr.Error != nil && strings.Contains(fr.Error.Message, "too many server requests") {
				n++
			}
		}
		return n
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && refused() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	n := refused()
	unblock()
	if n == 0 {
		t.Fatal("a flood of server requests was queued without bound")
	}

	// And the refusal gate is still reachable behind the flood.
	if err := f.AskClient("refresh", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"refresh"`)
	if fr.Error == nil {
		t.Fatal("the refresh refusal was starved by a handler flood")
	}
}

// A caller who never said who owns the refresh lifecycle has not
// thereby granted permission.
//
// New replaces a nil Owner with NotOwned. Without that the field stays
// a nil interface and the refusal path — the safest path in the package
// — becomes a nil dereference. Sabotage found this claim had no test:
// every other test in this file passes an Owner, so forgetting one was
// exactly the case nobody exercised.
func TestAMissingRefreshOwnerIsTreatedAsNotOwned(t *testing.T) {
	f, c := newClient(t, Options{}) // no Owner at all

	if c.owner == nil {
		t.Fatal("a client built without an Owner kept a nil one; the refusal path is a nil dereference")
	}
	if c.owner.MayRefresh() {
		t.Fatal("a client built without an Owner may refresh")
	}

	// And it behaves that way rather than merely reporting it.
	if err := f.AskClient("r1", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	fr := waitForReply(t, f, `"r1"`)
	if fr.Error == nil {
		t.Fatal("a client with no stated owner answered a refresh request")
	}
	if fr.Result != nil {
		t.Errorf("the refusal carried a result: %s", fr.Result)
	}
}

// A turn is unreachable by method name, from any connection.
//
// The §18 boundary, asserted on the FRAMES rather than the error: a
// refusal that arrives after the write is not a refusal. Every
// connection shape is tried, including the one that may authenticate
// and the one holding a valid authority -- because a caller that
// bypasses the typed capability must not get a turn merely because the
// connection was entitled to one.
func TestATurnIsUnreachableByMethodName(t *testing.T) {
	auth := RuntimeAuthority{Slot: 1, AccountID: "acct", Home: "/slot"}
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"a plain connection", Options{Owner: NotOwned{}}},
		{"one that may authenticate", Options{Owner: NotOwned{}, MayAuthenticate: true}},
		{"one holding a valid runtime authority", Options{Owner: NotOwned{}, MayAuthenticate: true, Authority: auth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newClient(t, tc.opts)
			f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			for _, m := range []string{"turn/start", "turn/steer", "TURN/START", " turn/start "} {
				if err := c.Call(ctx, m, map[string]any{}, nil); !errors.Is(err, ErrMethodNotPermitted) {
					t.Errorf("Call(%q) = %v, want ErrMethodNotPermitted", m, err)
				}
			}
			time.Sleep(150 * time.Millisecond)
			for _, fr := range f.Received() {
				if strings.Contains(strings.ToLower(fr.Method), "turn/start") ||
					strings.Contains(strings.ToLower(fr.Method), "turn/steer") {
					t.Errorf("a turn reached the wire as %q", fr.Method)
				}
			}
		})
	}
}

// The typed capability refuses a connection with no authority, and
// refuses one whose authority is for a different account.
func TestTheTypedCapabilityChecksTheAuthority(t *testing.T) {
	auth := RuntimeAuthority{Slot: 1, AccountID: "acct-1", Home: "/slot-1"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// No authority at all.
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
	f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
	err := c.CallRuntime(ctx, RuntimeRequest{Op: OpTurnStart, ForAccount: "acct-1", ForSlot: 1}, nil)
	if !errors.Is(err, ErrNoRuntimeAuthority) {
		t.Errorf("a connection with no authority = %v", err)
	}
	// The REASON matters, not just the refusal. Without asserting it,
	// removing the has-an-authority check passes on the mismatch check
	// below it -- the guard survives sabotage while looking covered.
	if !strings.Contains(err.Error(), "holds no runtime authority") {
		t.Errorf("the refusal does not say the connection has no authority: %v", err)
	}

	// An authority, but the request is for somebody else.
	f2, c2 := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true, Authority: auth})
	f2.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"ok": "1"}) })
	for _, req := range []RuntimeRequest{
		{Op: OpTurnStart, ForAccount: "acct-2", ForSlot: 1},
		{Op: OpTurnStart, ForAccount: "acct-1", ForSlot: 2},
		{Op: OpTurnStart}, // says nothing
		{Op: OpNone, ForAccount: "acct-1", ForSlot: 1},        // the zero op
		{Op: RuntimeOp(99), ForAccount: "acct-1", ForSlot: 1}, // invented
	} {
		if err := c2.CallRuntime(ctx, req, nil); err == nil {
			t.Errorf("CallRuntime(%+v) was accepted", req)
		}
	}
	time.Sleep(150 * time.Millisecond)
	for _, fr := range f2.Received() {
		if strings.Contains(fr.Method, "turn/") {
			t.Errorf("a refused runtime request reached the wire as %q", fr.Method)
		}
	}
}

// The typed capability works when everything agrees.
//
// The other half of the pair: "it refuses" alone would also be true of
// a capability that never works.
func TestTheTypedCapabilitySendsWhenEverythingAgrees(t *testing.T) {
	auth := RuntimeAuthority{Slot: 1, AccountID: "acct-1", Home: "/slot-1"}
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true, Authority: auth})
	f.Handle("turn/start", func(req Frame) []Frame {
		return Reply(req, map[string]any{"turnId": "tu-1"})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var res struct {
		TurnID string `json:"turnId"`
	}
	if err := c.CallRuntime(ctx, RuntimeRequest{
		Op: OpTurnStart, ForAccount: "acct-1", ForSlot: 1,
		Params: map[string]any{"threadId": "th-1"},
	}, &res); err != nil {
		t.Fatalf("CallRuntime: %v", err)
	}
	if res.TurnID != "tu-1" {
		t.Errorf("turn id = %q", res.TurnID)
	}
}
