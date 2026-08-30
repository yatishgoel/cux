package codexruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
)

// twoClients starts a real app-server over a unix socket and connects a
// second client to it.
//
// The home is an empty temp directory, which is what makes every test
// below safe to run: there is no credential to spend and no account to
// bill. thread/start is the only mutating call any of them makes, and
// 8E established by probe that it succeeds without a credential.
func twoClients(t *testing.T, opt ...string) (*Runtime, *Peer, context.Context) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	exe := realBinary(t)
	home := t.TempDir()

	root, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	sock, err := SocketPath(root, "mc")
	if err != nil {
		t.Skipf("a temp root does not fit the socket budget here: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Unix, SocketPath: sock, RuntimeRoot: root, ClientName: "cux-A",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = rt.Stop() })

	b, err := Connect(ctx, sock, "cux-B")
	if err != nil {
		t.Fatalf("a second client could not connect: %v", err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return rt, b, ctx
}

// startThread has A create a thread and returns its id.
func startThread(t *testing.T, rt *Runtime, ctx context.Context) string {
	t.Helper()
	var res struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := rt.Client().Call(ctx, "thread/start", map[string]any{}, &res); err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	if res.Thread.ID == "" {
		t.Fatal("thread/start reported no thread id")
	}
	return res.Thread.ID
}

// One app-server on one socket answers more than one client.
//
// This is the topology question #18 asked, and the answer is not the
// one its framing assumed: connections are not exclusive. Each client
// performs its own initialize and the server serves both.
func TestASecondClientCanConnectToOneAppServer(t *testing.T) {
	rt, b, ctx := twoClients(t)

	if b.ClaimedHome() == "" {
		t.Error("the second client's initialize reported no home")
	}
	if b.ClaimedHome() != rt.CodexHome() {
		t.Errorf("the two clients are served different homes: %q and %q", b.ClaimedHome(), rt.CodexHome())
	}
	// Both connections work, independently.
	var loaded struct {
		Data []string `json:"data"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Errorf("B thread/loaded/list: %v", err)
	}
	if err := rt.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Errorf("A thread/loaded/list: %v", err)
	}
}

// A second client sees a thread the first one created, and can read it.
//
// Without subscribing to anything: B never resumed or subscribed, and
// thread/loaded/list returns A's thread id, which thread/read then
// expands. Threads belong to the server, not to the connection that
// created them.
func TestASecondClientSeesAThreadTheFirstOneCreated(t *testing.T) {
	rt, b, ctx := twoClients(t)
	id := startThread(t, rt, ctx)

	var loaded struct {
		Data []string `json:"data"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Fatalf("B thread/loaded/list: %v", err)
	}
	var found bool
	for _, got := range loaded.Data {
		if got == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("B does not see A's thread %s in %v", id, loaded.Data)
	}

	var read struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadRead, map[string]any{"threadId": id}, &read); err != nil {
		t.Fatalf("B thread/read of A's thread: %v", err)
	}
	if read.Thread.ID != id {
		t.Errorf("B read thread %q, wanted %q", read.Thread.ID, id)
	}
	if read.Thread.Status.Type == "" {
		t.Error("B could not read the status of A's thread")
	}
}

// thread/list and thread/loaded/list are different questions.
//
// A freshly started thread appears in loaded/list and NOT in list, and
// thread/resume on it fails with "no rollout found". So list enumerates
// what is on DISK and loaded/list enumerates what the server holds in
// memory. Anything cux builds on "the sessions" has to say which of the
// two it means -- they disagree for every thread that has had no turn.
func TestThreadListAndLoadedListAnswerDifferentQuestions(t *testing.T) {
	rt, b, ctx := twoClients(t)
	id := startThread(t, rt, ctx)

	var loaded struct {
		Data []string `json:"data"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Fatalf("thread/loaded/list: %v", err)
	}
	if len(loaded.Data) == 0 {
		t.Fatal("the loaded list does not hold a thread that was just started")
	}

	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadList, map[string]any{}, &list); err != nil {
		t.Fatalf("thread/list: %v", err)
	}
	if len(list.Data) != 0 {
		t.Errorf("thread/list returned %d for a home whose only thread has had no turn", len(list.Data))
	}

	// And the reason: there is no rollout on disk to resume.
	err := b.Client().Call(ctx, codexproto.ThreadResume, map[string]any{"threadId": id}, nil)
	if err == nil {
		t.Error("resume of a turnless thread succeeded; the disk/memory split above is not what is happening")
	}
}

// A thread outlives the connection that created it.
//
// A disconnects; B still sees the thread. The server owns thread
// lifetime, so a client going away is not a reason for cux to think a
// session ended -- and, in the other direction, cux disconnecting does
// not clean anything up.
func TestAThreadOutlivesTheClientThatCreatedIt(t *testing.T) {
	rt, b, ctx := twoClients(t)
	id := startThread(t, rt, ctx)

	if err := rt.Client().Close(); err != nil {
		t.Fatalf("closing A: %v", err)
	}
	// Give the server a moment to notice the closed connection.
	time.Sleep(500 * time.Millisecond)

	var loaded struct {
		Data []string `json:"data"`
	}
	if err := b.Client().Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Fatalf("B after A disconnected: %v", err)
	}
	for _, got := range loaded.Data {
		if got == id {
			return
		}
	}
	t.Fatalf("A's thread vanished when A disconnected: %v", loaded.Data)
}

// rawClient is a second connection built for probing the SERVER's
// semantics rather than cux's policy.
//
// It exists because Peer deliberately may not authenticate, so a Peer
// cannot ask a question whose answer requires sending a mutation --
// and some of what 8G had to establish is exactly that. Legitimate
// only against a fixture home, which is the only home in these tests.
func rawClient(t *testing.T, ctx context.Context, sock, name string, params map[string]any) *appserver.Client {
	t.Helper()
	tr, err := dialUnixWebsocket(ctx, sock, 0)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	c := appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}, MayAuthenticate: true})
	t.Cleanup(func() { _ = c.Close() })
	if params == nil {
		params = map[string]any{}
	}
	params["clientInfo"] = map[string]string{"name": name, "version": "phase8"}
	if err := c.Call(ctx, codexproto.Initialize, params, nil); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if err := c.Notify(codexproto.Initialized, map[string]any{}); err != nil {
		t.Fatalf("initialized: %v", err)
	}
	return c
}

// Subscription follows the creator, and notifications do not.
//
// The connection that started a thread IS subscribed to it; a second
// connection that can see the same thread is notSubscribed -- and
// receives thread/started for it anyway (the test below). So delivery
// and subscription are separate mechanisms: "cux is not subscribed" is
// not a reason to expect silence, and "cux is receiving events" is not
// evidence of a subscription.
func TestSubscriptionFollowsTheCreatorAndNotificationsDoNot(t *testing.T) {
	rt, _, ctx := twoClients(t)
	id := startThread(t, rt, ctx)

	var mine struct {
		Status string `json:"status"`
	}
	if err := rt.Client().Call(ctx, "thread/unsubscribe", map[string]any{"threadId": id}, &mine); err != nil {
		t.Fatalf("A thread/unsubscribe on its own thread: %v", err)
	}
	if mine.Status != "unsubscribed" {
		t.Errorf("the creating connection's unsubscribe status = %q, want unsubscribed", mine.Status)
	}

	other := rawClient(t, ctx, rt.cfg.SocketPath, "cux-observer", nil)
	var theirs struct {
		Status string `json:"status"`
	}
	if err := other.Call(ctx, "thread/unsubscribe", map[string]any{"threadId": id}, &theirs); err != nil {
		t.Fatalf("observer thread/unsubscribe: %v", err)
	}
	if theirs.Status != "notSubscribed" {
		t.Errorf("a connection that only observed the thread reports %q, want notSubscribed", theirs.Status)
	}
}

// A Peer may not change subscription state.
//
// Not because unsubscribe is dangerous -- it is per-connection
// bookkeeping -- but because a Peer never subscribes, so it never needs
// to, and the connection cux cannot vouch for is the last one that
// should be mutating anything on a server serving a home cux cannot
// identify. The cost of the conservative choice here is zero.
func TestAPeerMayNotChangeSubscriptionState(t *testing.T) {
	rt, b, ctx := twoClients(t)
	id := startThread(t, rt, ctx)

	err := b.Client().Call(ctx, "thread/unsubscribe", map[string]any{"threadId": id}, nil)
	if !errors.Is(err, appserver.ErrMethodNotPermitted) {
		t.Errorf("a Peer was allowed to mutate subscription state: %v", err)
	}
}

// optOutNotificationMethods is per-connection, and it works.
//
// The same server, the same action by A: a plain second client receives
// thread/started, and one that opted out does not. So notification
// filtering is negotiated per connection at initialize, not configured
// on the server -- which is the mechanism cux would use to decline
// events it does not handle.
//
// Asserted as a PAIR in one test on purpose. Either half alone proves
// nothing: "B received it" could be any delivery rule, and "B did not"
// could be a server that never sent it.
func TestNotificationOptOutIsPerConnection(t *testing.T) {
	rt, _, ctx := twoClients(t)
	sock := rt.cfg.SocketPath

	got := func(optOut []string) bool {
		t.Helper()
		var params map[string]any
		if optOut != nil {
			params = map[string]any{"capabilities": map[string]any{"optOutNotificationMethods": optOut}}
		}
		c := rawClient(t, ctx, sock, "cux-opt", params)

		var mu sync.Mutex
		var seen bool
		go func() {
			for n := range c.Notifications() {
				if n.Method == "thread/started" {
					mu.Lock()
					seen = true
					mu.Unlock()
				}
			}
		}()
		startThread(t, rt, ctx)
		time.Sleep(750 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return seen
	}

	if !got(nil) {
		t.Error("a plain second client did not receive thread/started for a thread it did not create")
	}
	if got([]string{"thread/started"}) {
		t.Error("a client that opted out of thread/started received it anyway")
	}
}
