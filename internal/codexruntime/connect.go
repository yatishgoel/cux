package codexruntime

import (
	"context"
	"fmt"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
)

// Peer is a connection to an app-server cux did not start.
//
// It exists because 8G established that a second client CAN connect to
// a running app-server and see what the first one is doing: one server
// on one socket answers many connections, and a thread one connection
// creates is visible to the others. That makes a second connection
// useful -- and it makes the door to it dangerous, because the server
// on the other end may be the shared `codex app-server daemon`, which
// serves the NATIVE home and holds the real refresh token.
//
// So a Peer can never authenticate. Not by policy applied afterwards:
// its client is built that way and there is no constructor that is not
// this one.
type Peer struct {
	client *appserver.Client
	home   string
}

// Connect opens a second client on an app-server socket.
//
// The home it reports is RECORDED, not trusted: cux did not start this
// process, so the value is the peer's claim about itself. Nothing in
// this package treats it as identity -- Phase 8C established that
// socket existence is not proof of ownership and that connecting to a
// socket proves nothing about who is on the other end.
func Connect(ctx context.Context, path, clientName string) (*Peer, error) {
	tr, err := dialUnixWebsocket(ctx, path, 0)
	if err != nil {
		return nil, err
	}
	c := appserver.New(tr, peerOptions())
	var res struct {
		CodexHome string `json:"codexHome"`
	}
	if err := c.Call(ctx, codexproto.Initialize, map[string]any{
		"clientInfo": map[string]string{"name": clientName, "version": "phase8"},
	}, &res); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("codexruntime: initialize on %s: %w", path, err)
	}
	if err := c.Notify(codexproto.Initialized, map[string]any{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("codexruntime: initialized on %s: %w", path, err)
	}
	return &Peer{client: c, home: res.CodexHome}, nil
}

// peerOptions is the policy every Peer connection carries.
//
// A named function, not a literal inside Connect, so a test that runs
// where there is no Codex binary can still assert it -- the policy is
// the part that must never drift, and it is the part a fixture can
// check. Both fields are stated rather than left to the zero value
// because this is the one place in cux that deliberately talks to a
// server it did not start: a reader should not have to know the
// defaults to see that it is safe.
func peerOptions() appserver.Options {
	return appserver.Options{
		Owner:           appserver.NotOwned{},
		MayAuthenticate: false,
	}
}

// Client is the connection. It may not authenticate.
func (p *Peer) Client() *appserver.Client { return p.client }

// ClaimedHome is the home the peer said it serves.
//
// Named for what it is. The runtime cux starts compares the reported
// home against the one it asked for and refuses a mismatch; there is
// nothing to compare here, so the value is a claim and the name says so.
func (p *Peer) ClaimedHome() string { return p.home }

// Close ends the connection. It does not stop the server: cux did not
// start it, so it is not cux's to end.
func (p *Peer) Close() error { return p.client.Close() }
