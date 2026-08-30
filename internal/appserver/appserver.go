// Package appserver is cux's client for the Codex app-server.
//
// It owns transport, request correlation, notification delivery and
// connection lifetime. It does not own credentials, and the one thing
// it is most careful about is refusing to.
//
// # Why this client must not answer one particular request
//
// On a 401 the Codex app-server does not refresh anything itself. It
// sends the CLIENT a request -- account/chatgptAuthTokens/refresh --
// asking for a fresh access token, with previousAccountId as a hint
// "for clients that manage multiple accounts/workspaces". So the
// refresh lifecycle belongs to whoever answers.
//
// Nothing negotiates it. InitializeCapabilities offers experimentalApi,
// mcpServerOpenaiFormElicitation, optOutNotificationMethods and
// requestAttestation, and no auth opt-in at all, so the server may ask
// any connected client. Declining is the only lever a client has.
//
// Phase 7 declined to claim cux owns a Codex refresh lifecycle, and
// Phase 7.5 prevented two managed COPIES without establishing an
// authoritative WRITER. Answering this request would establish one --
// silently, from inside a library, with no user decision anywhere. So
// the client refuses it by name unless a caller has explicitly said cux
// owns that account's refresh lifecycle, and no production caller says
// so today.
//
// That gate is better than "do not launch Codex" because it survives
// somebody launching Codex.
//
// # Two framings
//
// stdio is newline-delimited JSON. The unix socket is WebSocket -- a
// plain NDJSON line written there gets the connection closed. Both are
// implemented because Codex offers both and they are not
// interchangeable.
//
// # Nothing here leaks upward
//
// No provider-neutral type learns a Codex RPC name. The adapter above
// translates; this package speaks Codex.
package appserver

import (
	"encoding/json"
	"errors"
	"fmt"
)

// maxFrame bounds a single protocol frame.
//
// The app-server is an external process boundary, and a client that
// will read an unbounded frame can be made to exhaust memory by one
// that misbehaves or is compromised. codex.maxAuthFile sets the
// precedent for bounding reads of adjacent inputs in this repo.
// maxHandlers bounds concurrent server-request handlers.
//
// One goroutine per server request with no limit means a server that
// floods them spawns without end. Beyond the bound, a request is
// refused rather than queued: an answer the server can act on beats a
// goroutine it will wait behind.
const maxHandlers = 32

const maxFrame = 8 << 20

// ErrRefreshRefused is what cux answers when the app-server asks it to
// refresh ChatGPT auth tokens.
//
// Not an internal error -- a deliberate, reportable refusal, so a
// reader of a log can tell "cux declined to become the refresh owner"
// from "cux broke".
var ErrRefreshRefused = errors.New("appserver: cux does not own this account's refresh lifecycle and will not refresh its tokens")

// ErrClosed means the connection is gone.
var ErrClosed = errors.New("appserver: the connection is closed")

// ErrFrameTooLarge means the server sent more than cux will read.
var ErrFrameTooLarge = fmt.Errorf("appserver: a protocol frame exceeded %d bytes", maxFrame)

// MaxFrame is the frame bound, exported so a transport in another
// package enforces the same limit rather than inventing its own.
func MaxFrame() int { return maxFrame }

// ErrFrameTooLargeErr is ErrFrameTooLarge, for transports outside this
// package.
func ErrFrameTooLargeErr() error { return ErrFrameTooLarge }

// RefreshOwnership is a caller's answer to one question: may this
// connection spend the account's refresh token?
//
// An interface rather than a bool so the answer cannot be set by a
// literal at a call site nobody reviews. The only implementation in
// production refuses.
type RefreshOwnership interface {
	// MayRefresh reports whether cux owns this account's refresh
	// lifecycle. Returning true makes cux the refresh owner.
	MayRefresh() bool
}

// NotOwned is the production answer, and the only one that exists
// outside tests.
type NotOwned struct{}

// MayRefresh always reports false.
//
// Phase 7's custody model has four facts, and RefreshOwned is false in
// all production code. This type is that fact, expressed where the
// protocol can act on it.
func (NotOwned) MayRefresh() bool { return false }

// Frame is one JSON-RPC message in either direction.
type Frame struct {
	JSONRPC string           `json:"jsonrpc,omitempty"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *RPCError        `json:"error,omitempty"`
}

// RPCError is a JSON-RPC error object.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("appserver: rpc error %d: %s", e.Code, e.Message)
}

// Transport is a framed, bidirectional message stream.
//
// An interface because Codex has two framings that are not
// interchangeable, and because a fixture server is how almost all of
// Phase 8 gets tested without spending a credential.
type Transport interface {
	// Send writes one frame.
	Send(b []byte) error
	// Recv reads one frame. It returns io.EOF when the peer is gone.
	Recv() ([]byte, error)
	// Close releases the transport. Safe to call more than once.
	Close() error
}

// Notification is a server-to-client message with no reply.
type Notification struct {
	Method string
	Params json.RawMessage
}
