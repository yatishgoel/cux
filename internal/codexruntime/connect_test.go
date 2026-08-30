package codexruntime

import (
	"context"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
)

// A Peer connection may not authenticate, and does not own a refresh.
//
// Runs everywhere, including where there is no Codex binary, because
// the policy is what must never drift: 8G established that a second
// client sees and can act on what the first one is doing, and the
// server on the other end of a socket cux did not create may be the
// shared `codex app-server daemon`, which serves the NATIVE home and
// holds the real refresh token.
func TestAPeerConnectionMayNotAuthenticate(t *testing.T) {
	opts := peerOptions()
	if opts.MayAuthenticate {
		t.Error("a connection to a server cux did not start may authenticate")
	}
	if _, ok := opts.Owner.(appserver.NotOwned); !ok {
		t.Errorf("a Peer's refresh ownership is %T, want NotOwned", opts.Owner)
	}
}

// The policy actually refuses the requests it says it refuses.
//
// peerOptions is a struct literal, and a test that only reads its
// fields would pass if the client stopped consulting them. This builds
// the client the way Connect does and asks it.
func TestAPeerClientRefusesToActOnAnAccountsBehalf(t *testing.T) {
	f, tr := appserver.NewFake()
	c := appserver.New(tr, peerOptions())
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, m := range []string{"turn/start", codexproto.TurnSteer, codexproto.AccountRateRead, "account/logout"} {
		if err := c.Call(ctx, m, map[string]any{}, nil); err == nil {
			t.Errorf("a Peer sent %s", m)
		}
	}
	// And a read still works, so the connection is usable rather than
	// merely broken.
	f.HandleDefault(func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []string{}})
	})
	if err := c.Call(ctx, codexproto.ThreadLoaded, map[string]any{}, nil); err != nil {
		t.Errorf("a Peer cannot read: %v", err)
	}
}
