package appserver

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The app-server is an external process boundary, so its output is
// hostile input until proven otherwise.
//
// None of these may panic, wedge the connection, or grow memory without
// limit. The connection must still work afterwards, because one bad
// frame from a process cux does not control must not end a live
// session.
func TestNoMalformedFrameCanBreakTheConnection(t *testing.T) {
	big := make([]byte, maxFrame+1024)
	for i := range big {
		big[i] = 'a'
	}

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"not JSON", []byte("{{{")},
		{"empty object", []byte("{}")},
		{"a bare array", []byte("[1,2,3]")},
		{"a bare string", []byte(`"hello"`)},
		{"null", []byte("null")},
		{"an id of the wrong type", []byte(`{"jsonrpc":"2.0","id":{"x":1},"result":{}}`)},
		// Ids far outside the client's own sequence, which starts at 1:
		// "1" here would be legitimately matched to the test's own call
		// and is not a malformed-frame case at all.
		{"a result that is not an object", []byte(`{"jsonrpc":"2.0","id":"90001","result":42}`)},
		{"an error with no message", []byte(`{"jsonrpc":"2.0","id":"90002","error":{"code":-1}}`)},
		{"a notification with no params", []byte(`{"jsonrpc":"2.0","method":"x"}`)},
		{"a method of the wrong type", []byte(`{"jsonrpc":"2.0","method":42}`)},
		{"deeply nested params", []byte(`{"jsonrpc":"2.0","method":"deep","params":` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + `}`)},
		{"an oversized frame", append([]byte(`{"jsonrpc":"2.0","method":"x","params":"`), append(big, []byte(`"}`)...)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
			f.Handle("alive", func(req Frame) []Frame { return Reply(req, map[string]string{"v": "yes"}) })

			if err := f.SendRaw(tc.raw); err != nil {
				t.Skipf("the fixture could not send it: %v", err)
			}

			// An oversized frame ENDS the connection, deliberately: a
			// stream that has already delivered more than cux will read
			// is not one to keep parsing. Asserted rather than skipped,
			// because "nothing panicked" is a claim any behaviour
			// satisfies — including reading it.
			if len(tc.raw) > maxFrame {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := c.Call(ctx, "alive", nil, nil); err == nil {
					t.Fatal("an oversized frame was accepted and the connection carried on")
				}
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var got struct {
				V string `json:"v"`
			}
			if err := c.Call(ctx, "alive", nil, &got); err != nil {
				t.Fatalf("the connection did not survive %s: %v", tc.name, err)
			}
			if got.V != "yes" {
				t.Errorf("v = %q", got.V)
			}
		})
	}
}

// Many callers, many notifications, a disconnect underneath.
//
// The properties: no panic, no caller left blocked, and no goroutine
// left behind once everything is closed.
func TestConcurrentCallsAndNotificationsSurviveADisconnect(t *testing.T) {
	before := runtime.NumGoroutine()

	f, tr := NewFake()
	c := New(tr, Options{Owner: NotOwned{}, MayAuthenticate: true, NotifyBuffer: 8})

	f.HandleDefault(func(req Frame) []Frame { return Reply(req, map[string]string{"m": req.Method}) })

	var wg sync.WaitGroup
	stop := make(chan struct{})
	// Callers.
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_ = c.Call(ctx, "spin", nil, nil)
				cancel()
			}
		}()
	}
	// A notification consumer, deliberately slower than the producer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range c.Notifications() {
			time.Sleep(time.Millisecond)
		}
	}()
	// A notification producer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if f.Emit("noise", map[string]int{"n": 1}) != nil {
				return
			}
		}
	}()

	time.Sleep(300 * time.Millisecond)
	f.Close() // disconnect underneath everything
	close(stop)

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("something was left blocked by a disconnect")
	}
	_ = c.Close()

	// Goroutines settle. Compared with slack because the runtime keeps
	// its own, and asserted at all because a client that leaks one per
	// connection leaks one per managed slot per poll.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before+2 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("goroutines grew from %d to %d and did not settle", before, runtime.NumGoroutine())
}

// Closing twice, and closing while a call is in flight, are both fine.
func TestCloseIsIdempotentAndSafeUnderLoad(t *testing.T) {
	f, tr := NewFake()
	c := New(tr, Options{Owner: NotOwned{}, MayAuthenticate: true})
	f.Handle("hang", func(Frame) []Frame { return nil })

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Call(ctx, "hang", nil, nil)
	}()
	time.Sleep(30 * time.Millisecond)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = c.Close() }()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent Close calls deadlocked")
	}
	f.Close()
}

// The client sends exactly what the protocol expects, and nothing it
// does not.
func TestTheInitializeHandshakeIsWellFormed(t *testing.T) {
	f, c := newClient(t, Options{Owner: NotOwned{}, MayAuthenticate: true})
	f.Handle("initialize", func(req Frame) []Frame {
		return Reply(req, map[string]string{"codexHome": "/tmp/x"})
	})

	var got struct {
		CodexHome string `json:"codexHome"`
	}
	if err := c.Call(context.Background(), "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "cux", "version": "test"},
	}, &got); err != nil {
		t.Fatal(err)
	}
	if got.CodexHome != "/tmp/x" {
		t.Errorf("codexHome = %q", got.CodexHome)
	}

	var sent Frame
	for _, fr := range f.Received() {
		if fr.Method == "initialize" {
			sent = fr
		}
	}
	if sent.JSONRPC != "2.0" {
		t.Errorf("jsonrpc = %q, want 2.0", sent.JSONRPC)
	}
	if sent.ID == nil {
		t.Error("the request carried no id, so no response could be correlated")
	}
	var params map[string]any
	if err := json.Unmarshal(sent.Params, &params); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["clientInfo"]; !ok {
		t.Error("clientInfo was dropped")
	}
}
