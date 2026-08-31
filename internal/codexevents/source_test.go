package codexevents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
)

func newPair(t *testing.T) (*appserver.Fake, *appserver.Client) {
	t.Helper()
	f, tr := appserver.NewFake()
	c := appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}})
	t.Cleanup(func() { _ = c.Close() })
	return f, c
}

// A notification flood does not starve RPC responses, the refresh
// refusal, or the reader.
//
// This is the Phase 8 shape, re-tested from the other side: a consumer
// that stops reading must not stop the reader. Everything in this test
// happens WHILE nobody is draining the event source.
func TestANotificationFloodDoesNotStarveTheReader(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 8) // deliberately tiny
	t.Cleanup(src.Close)

	// Nobody reads src.Events(). Flood far past the buffer.
	for i := 0; i < 500; i++ {
		if err := f.Emit("item/reasoning/textDelta", map[string]any{
			"threadId": "th", "turnId": "tu", "n": i}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// An RPC still correlates.
	f.Handle(codexproto.ThreadLoaded, func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []string{"th"}})
	})
	var loaded struct {
		Data []string `json:"data"`
	}
	if err := c.Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &loaded); err != nil {
		t.Fatalf("an RPC was starved by a notification flood: %v", err)
	}

	// And the refresh refusal still arrives -- the one that must never
	// be silenced.
	if err := f.AskClient("r1", codexproto.AuthTokensRefresh, map[string]any{"reason": "unauthorized"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, fr := range f.Received() {
			if fr.ID != nil && string(*fr.ID) == `"r1"` && fr.Error != nil {
				// Drops were counted rather than hidden.
				if src.Drops() == 0 {
					t.Error("500 events into a buffer of 8 dropped nothing; the count is not working")
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the refresh refusal never arrived; a notification flood starved the reader")
}

// Events reach a consumer that is reading.
func TestEventsReachAReadingConsumer(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 64)
	t.Cleanup(src.Close)

	if err := f.Emit("turn/started", map[string]any{
		"threadId": "th", "turn": map[string]any{"id": "tu", "status": "inProgress"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-src.Events():
		if e.Method != "turn/started" || e.TurnID != "tu" {
			t.Fatalf("got %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event arrived")
	}
}

// Unknown notifications are delivered rather than dropped.
func TestUnknownNotificationsAreDeliveredByTheSource(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 64)
	t.Cleanup(src.Close)

	if err := f.Emit("thread/telepathy/established", map[string]any{"threadId": "th"}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-src.Events():
		if !e.Unknown || e.Method != "thread/telepathy/established" {
			t.Fatalf("got %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an unknown notification was dropped")
	}
}

// The channel closes when the connection ends, which is how a consumer
// learns the runtime is gone.
func TestTheEventChannelClosesOnDisconnect(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 64)

	if err := f.Emit("turn/started", map[string]any{"threadId": "th"}); err != nil {
		t.Fatal(err)
	}
	<-src.Events()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-src.Events():
		if open {
			// Drain whatever was queued, then it must close.
			for range src.Events() {
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event channel stayed open after the connection ended")
	}
}

// Close is idempotent and safe alongside a live stream.
func TestCloseIsIdempotent(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 4)
	for i := 0; i < 20; i++ {
		_ = f.Emit("item/started", map[string]any{"threadId": "th", "n": fmt.Sprint(i)})
	}
	src.Close()
	src.Close()
	_ = c.Close()
	// Draining after close must not panic.
	for range src.Events() {
	}
}

// A malformed payload does not stop the stream.
func TestAMalformedPayloadDoesNotStopTheStream(t *testing.T) {
	f, c := newPair(t)
	src := NewSource(c, 64)
	t.Cleanup(src.Close)

	if err := f.SendRaw([]byte(`{"jsonrpc":"2.0","method":"turn/completed","params":{"turn":` + "\n")); err != nil {
		t.Fatal(err)
	}
	if err := f.Emit("turn/started", map[string]any{
		"threadId": "th", "turn": map[string]any{"id": "tu", "status": "inProgress"}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-src.Events():
			if e.Method == "turn/started" {
				return
			}
		case <-deadline:
			t.Fatal("the stream stopped after a malformed payload")
		}
	}
}
