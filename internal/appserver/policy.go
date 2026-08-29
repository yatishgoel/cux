package appserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"unicode"

	"github.com/yatishgoel/cux/internal/codexproto"
)

// ErrReservedMethod means a caller tried to register a handler for a
// server request cux reserves to itself.
var ErrReservedMethod = fmt.Errorf("appserver: that server request is reserved and cannot be handled by a caller")

// ErrMethodNotPermitted means the connection's policy forbids sending
// this request.
var ErrMethodNotPermitted = fmt.Errorf("appserver: this connection may not send that request")

// normaliseMethod folds a method name for comparison.
//
// Exact string matching was not enough. Review registered a handler for
// "account/chatgptAuthTokens/Refresh" -- one capital letter -- and the
// registration was ACCEPTED, so a server that ever sent that spelling
// would have been answered with a real access token.
//
// Today's server sends the canonical name, so it was not live. But the
// whole claim of the reservation is that it survives a careless future
// patch, and a one-character case slip in a Handle call is exactly the
// patch that would sail through review.
func normaliseMethod(m string) string {
	return strings.ToLower(strings.TrimFunc(m, unicode.IsSpace))
}

// reserved names the server requests no caller may answer.
//
// account/chatgptAuthTokens/refresh is how the app-server asks a client
// to spend a rotating, single-use refresh token. Whoever answers owns
// the lifecycle. A generic RegisterHandler with no reservation would
// let a later phase -- or a well-meaning patch -- take that ownership
// by adding one line, with no review of the credential consequence and
// no user decision anywhere.
//
// attestation/generate is here too. It is the only other server-to-
// client request in the pinned schema that touches an upstream
// credential header (x-oai-attestation), and review pointed out the map
// had one entry where the credential-adjacent surface has two. It is
// refused today by the default decline; reserving it makes that
// deliberate rather than incidental.
var reserved = map[string]struct{}{
	normaliseMethod(codexproto.AuthTokensRefresh): {},
	normaliseMethod("attestation/generate"):       {},
}

// Reserved reports whether a method may never be handled by a caller.
func Reserved(method string) bool {
	_, ok := reserved[normaliseMethod(method)]
	return ok
}

// outboundDenied names client requests this connection will not send.
//
// The reservation above hardens the SERVER-to-client direction. Review
// pointed out that turn-sending and logout live in the other direction,
// and that direction had nothing at all: Client.Call takes a free-form
// method string, so `Call(ctx, "turn/start", ...)` from a managed home
// was a one-liner, and so was `account/logout`.
//
// Two classes, because they are forbidden for different reasons.
//
// credentialMutating is refused for EVERY home, fixture included. cux
// has no reason to log a Codex account in or out, ever; a phase that
// needs to will add it deliberately.
var credentialMutating = map[string]struct{}{
	normaliseMethod("account/logout"):        {},
	normaliseMethod("account/login/start"):   {},
	normaliseMethod("account/login/cancel"):  {},
	normaliseMethod("mcpServer/oauth/login"): {},
}

// authenticating is refused unless the connection's home may
// authenticate. These are the requests that make Codex talk to OpenAI
// on the account's behalf, which is what spends a token and what can
// provoke the 401 that triggers a refresh request.
var authenticating = map[string]struct{}{
	normaliseMethod("turn/start"):           {},
	normaliseMethod("turn/steer"):           {},
	normaliseMethod("thread/start"):         {},
	normaliseMethod("thread/resume"):        {},
	normaliseMethod("thread/fork"):          {},
	normaliseMethod("thread/compact/start"): {},
	normaliseMethod("thread/inject_items"):  {},
	normaliseMethod("thread/shellCommand"):  {},
	normaliseMethod("review/start"):         {},
}

// CredentialMutating reports whether a request logs an account in or
// out.
func CredentialMutating(method string) bool {
	_, ok := credentialMutating[normaliseMethod(method)]
	return ok
}

// Authenticating reports whether a request makes Codex act on the
// account's behalf.
func Authenticating(method string) bool {
	_, ok := authenticating[normaliseMethod(method)]
	return ok
}

// permitted decides whether this connection may send a request.
func (c *Client) permitted(method string) error {
	if CredentialMutating(method) {
		return fmt.Errorf("%w: %s logs an account in or out, which cux does not do", ErrMethodNotPermitted, method)
	}
	if Authenticating(method) && !c.mayAuthenticate {
		return fmt.Errorf("%w: %s would act on the account's behalf, and this connection is not permitted to authenticate", ErrMethodNotPermitted, method)
	}
	return nil
}

// ServerRequestHandler answers a request the server made of the client.
//
// Returning an error produces a JSON-RPC error response. Returning a
// nil result with a nil error produces an empty success -- but never
// silence: a server left waiting for a response it will never get is
// not a safe implementation, and the app-server does wait.
type ServerRequestHandler func(method string, params json.RawMessage) (any, error)

// handlers holds the caller-registered answers to server requests.
type handlers struct {
	mu sync.RWMutex
	m  map[string]ServerRequestHandler
}

// Handle registers an answer for one server request.
//
// It REFUSES a reserved method rather than accepting and ignoring it.
// Silently accepting would let a caller believe cux was answering
// refresh requests when it was not, which is a worse failure than
// refusing: it produces a false sense of a working integration around
// the one credential operation that must not silently work.
//
// Comparison is normalised, so a near-miss spelling cannot be
// registered either.
func (c *Client) Handle(method string, fn ServerRequestHandler) error {
	if Reserved(method) {
		return fmt.Errorf("%w: %s", ErrReservedMethod, method)
	}
	if fn == nil {
		return fmt.Errorf("appserver: a nil handler for %s", method)
	}
	c.handlers.mu.Lock()
	defer c.handlers.mu.Unlock()
	if c.handlers.m == nil {
		c.handlers.m = map[string]ServerRequestHandler{}
	}
	c.handlers.m[normaliseMethod(method)] = fn
	return nil
}

func (c *Client) handlerFor(method string) (ServerRequestHandler, bool) {
	c.handlers.mu.RLock()
	defer c.handlers.mu.RUnlock()
	fn, ok := c.handlers.m[normaliseMethod(method)]
	return fn, ok
}
