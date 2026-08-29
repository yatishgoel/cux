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
func normaliseMethod(m string) string {
	return strings.ToLower(strings.TrimFunc(m, unicode.IsSpace))
}

// reserved names the server requests no caller may answer.
//
// account/chatgptAuthTokens/refresh is how the app-server asks a client
// to spend a rotating, single-use refresh token. Whoever answers owns
// the lifecycle. attestation/generate is here too: it is the only other
// server-to-client request that touches an upstream credential header.
var reserved = map[string]struct{}{
	normaliseMethod(codexproto.AuthTokensRefresh): {},
	normaliseMethod("attestation/generate"):       {},
}

// Reserved reports whether a method may never be handled by a caller.
func Reserved(method string) bool {
	_, ok := reserved[normaliseMethod(method)]
	return ok
}

// Class is what a client request does, and therefore where it may be
// sent.
//
// AN ALLOW-LIST, and the direction matters. The first version was a
// deny-list: two sets of dangerous methods, everything else permitted.
// That is backwards for a protocol with ninety client requests today
// and more in every release -- a method Codex adds next version would
// have been allowed from a managed home automatically, with nobody
// having looked at it.
//
// So an unlisted method is ClassUnknown, and ClassUnknown is refused
// wherever a real credential is at stake. Adding a capability is then a
// deliberate act with a classification attached, which is the only way
// a policy over a growing surface stays honest.
type Class int

const (
	// ClassUnknown is the default for anything unlisted, including
	// every method a future Codex adds. Refused where a credential is
	// at stake.
	ClassUnknown Class = iota
	// ClassReadOnly asks the server about state without changing it,
	// and answers WITHOUT a credential.
	//
	// Every entry below was probed against the real 0.146.0 binary with
	// an empty home, because the first version listed twenty and had
	// verified four -- and review found that exactly the two unverified
	// ones fail. account/rateLimits/read and account/usage/read answer
	// "codex account authentication required", which makes them
	// authenticating by this file's own definition.
	ClassReadOnly
	// ClassLocalMutation changes runtime or on-disk state without
	// talking to OpenAI: archiving a thread, renaming one, interrupting
	// a turn.
	ClassLocalMutation
	// ClassUnproven reaches a local lookup without a credential, and
	// what it does with a REAL session is unestablished.
	//
	// Its own class rather than a note on ClassLocalMutation, because
	// review pointed out the trap: archive and rename genuinely are
	// local and look harmless, so a later phase relaxing that class on
	// managed homes is plausible -- and resume and fork would ride
	// along on a name that says they are equally proven. They are not.
	// Against a real server with an empty home they answer "no rollout
	// found for thread id", which is a local lookup failing; that says
	// nothing about instantiating a session that exists.
	ClassUnproven
	// ClassAuthenticating makes Codex act on the account's behalf. This
	// is what spends a token and what provokes the 401 that triggers a
	// refresh request.
	ClassAuthenticating
	// ClassCredentialMutation logs an account in or out. Refused
	// EVERYWHERE, fixture included: cux has no reason to do it, ever.
	ClassCredentialMutation
)

func (c Class) String() string {
	switch c {
	case ClassReadOnly:
		return "read-only"
	case ClassLocalMutation:
		return "local-mutation"
	case ClassUnproven:
		return "not established to be credential-free"
	case ClassAuthenticating:
		return "authenticating"
	case ClassCredentialMutation:
		return "credential-mutation"
	}
	return "unknown"
}

// classified is every method cux has looked at, with what it does.
//
// A method missing from here is ClassUnknown by construction. That is
// the safety property: nothing is permitted because nobody got round to
// classifying it.
var classified = map[string]Class{
	// Read-only. Each verified against the real 0.146.0 binary or
	// declared read-only by the protocol's own description.
	normaliseMethod(codexproto.Initialize):      ClassReadOnly,
	normaliseMethod(codexproto.Initialized):     ClassReadOnly,
	normaliseMethod(codexproto.ThreadList):      ClassReadOnly,
	normaliseMethod(codexproto.ThreadLoaded):    ClassReadOnly,
	normaliseMethod(codexproto.ThreadRead):      ClassReadOnly,
	normaliseMethod(codexproto.ModelList):       ClassReadOnly,
	normaliseMethod(codexproto.AccountRead):     ClassReadOnly,
	normaliseMethod("config/read"):              ClassReadOnly,
	normaliseMethod("configRequirements/read"):  ClassReadOnly,
	normaliseMethod("experimentalFeature/list"): ClassReadOnly,
	normaliseMethod("mcpServerStatus/list"):     ClassReadOnly,
	normaliseMethod("permissionProfile/list"):   ClassReadOnly,
	normaliseMethod("skills/list"):              ClassReadOnly,
	normaliseMethod("hooks/list"):               ClassReadOnly,
	normaliseMethod("app/list"):                 ClassReadOnly,
	normaliseMethod("plugin/list"):              ClassReadOnly,
	normaliseMethod("thread/goal/get"):          ClassReadOnly,

	// Local runtime mutation, with runtime evidence rather than a
	// reading of the schema.
	//
	// Against a real 0.146.0 server with an EMPTY home, thread/resume
	// and thread/fork both fail with "no rollout found for thread id",
	// and turn/interrupt with "thread not found" -- local lookup
	// failures, with no mention of authentication, a login, or a 401.
	// So these reach a local lookup without a credential.
	//
	// They are STILL refused on a managed home. That evidence covers a
	// thread that does not exist; it says nothing about what
	// instantiating a REAL session does, which cannot be tested without
	// a real thread, which needs a turn. "Local up to thread lookup" is
	// what was established, and it is not "does not touch the
	// credential".
	normaliseMethod(codexproto.ThreadResume): ClassUnproven,
	normaliseMethod(codexproto.ThreadFork):   ClassUnproven,

	normaliseMethod(codexproto.ThreadUnsub):   ClassLocalMutation,
	normaliseMethod(codexproto.TurnInterrupt): ClassLocalMutation,
	normaliseMethod("thread/archive"):         ClassLocalMutation,
	normaliseMethod("thread/unarchive"):       ClassLocalMutation,
	normaliseMethod("thread/name/set"):        ClassLocalMutation,
	normaliseMethod("thread/metadata/update"): ClassLocalMutation,
	normaliseMethod("thread/goal/set"):        ClassLocalMutation,
	normaliseMethod("thread/goal/clear"):      ClassLocalMutation,

	// Authenticating: Codex acts on the account's behalf.
	//
	// The two account reads are here on RUNTIME EVIDENCE, not on a
	// reading of their names. A real server refuses both without a
	// credential, which means sending them from a managed home presents
	// that home's access token upstream and can provoke the 401 that
	// triggers a refresh request — the definition of this class.
	normaliseMethod(codexproto.AccountRateRead): ClassAuthenticating,
	normaliseMethod("account/usage/read"):       ClassAuthenticating,
	normaliseMethod("turn/start"):               ClassAuthenticating,
	normaliseMethod(codexproto.TurnSteer):       ClassAuthenticating,
	normaliseMethod("thread/start"):             ClassAuthenticating,
	normaliseMethod("thread/compact/start"):     ClassAuthenticating,
	normaliseMethod("thread/inject_items"):      ClassAuthenticating,
	normaliseMethod("thread/shellCommand"):      ClassAuthenticating,
	normaliseMethod("thread/rollback"):          ClassAuthenticating,
	normaliseMethod("review/start"):             ClassAuthenticating,

	// Credential mutation: never, anywhere.
	normaliseMethod("account/logout"):        ClassCredentialMutation,
	normaliseMethod("account/login/start"):   ClassCredentialMutation,
	normaliseMethod("account/login/cancel"):  ClassCredentialMutation,
	normaliseMethod("mcpServer/oauth/login"): ClassCredentialMutation,
}

// Classify reports what a method does. Anything unlisted is unknown.
func Classify(method string) Class {
	if c, ok := classified[normaliseMethod(method)]; ok {
		return c
	}
	return ClassUnknown
}

// permitted decides whether this connection may send a request.
//
// One rule, stated once: a credential mutation is refused everywhere,
// a read is allowed everywhere, and everything else -- including every
// method nobody has classified -- needs a connection whose home has no
// real credential to lose.
func (c *Client) permitted(method string) error {
	// A reserved method is never SENT either.
	//
	// Neither is a client request in 0.146.0, so this is not reachable
	// today — but the reservation should hold in both directions for
	// the same reason Handle refuses it: so it survives a future server
	// that accepts one.
	if Reserved(method) {
		return fmt.Errorf("%w: %s is reserved", ErrMethodNotPermitted, method)
	}
	class := Classify(method)
	switch class {
	case ClassCredentialMutation:
		return fmt.Errorf("%w: %s logs an account in or out, which cux does not do", ErrMethodNotPermitted, method)
	case ClassReadOnly:
		return nil
	}
	if !c.mayAuthenticate {
		return fmt.Errorf("%w: %s is %s and this connection holds a credential cux does not own",
			ErrMethodNotPermitted, method, class)
	}
	return nil
}

// ServerRequestHandler answers a request the server made of the client.
type ServerRequestHandler func(method string, params json.RawMessage) (any, error)

// handlers holds the caller-registered answers to server requests.
type handlers struct {
	mu sync.RWMutex
	m  map[string]ServerRequestHandler
}

// Handle registers an answer for one server request.
//
// It REFUSES a reserved method rather than accepting and ignoring it:
// silently accepting would give a caller a false sense of a working
// integration around the one credential operation that must not
// silently work. Comparison is normalised, so a near-miss spelling
// cannot be registered either.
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
