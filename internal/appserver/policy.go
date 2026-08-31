package appserver

import (
	"encoding/json"
	"fmt"
	"sort"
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
	// ClassAuthenticatedRuntime spends the account's quota by making
	// the model work. It is the only class that costs the user money.
	//
	// Its own class above ClassAuthenticating because the gate is
	// different in kind, not degree. An authenticating READ needs a
	// credential cux may use; a turn needs a credential cux may use AND
	// a runtime bound to the exact slot that owns it AND a caller going
	// through the typed capability. Call refuses this class outright --
	// there is no free-form method string that reaches a model turn.
	ClassAuthenticatedRuntime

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
	case ClassAuthenticatedRuntime:
		return "an authenticated model turn"
	case ClassCredentialMutation:
		return "credential-mutation"
	}
	return "unknown"
}

// classified is every method cux has looked at, with what it does.
//
// Keys are the CANONICAL spelling, the one that goes on the wire.
// Lookup normalises through byNormalised below; keeping the canonical
// name is what lets a test send these to a real server. Keyed by the
// normalised form instead, MethodsInClass handed a probe
// "configrequirements/read" and the server answered "unknown variant"
// -- a whole class silently unprobed, which is the failure this table
// already made once.
//
// A method missing from here is ClassUnknown by construction. That is
// the safety property: nothing is permitted because nobody got round to
// classifying it.
var classified = map[string]Class{
	// Read-only. Each verified against the real 0.146.0 binary or
	// declared read-only by the protocol's own description.
	codexproto.Initialize:      ClassReadOnly,
	codexproto.Initialized:     ClassReadOnly,
	codexproto.ThreadList:      ClassReadOnly,
	codexproto.ThreadLoaded:    ClassReadOnly,
	codexproto.ThreadRead:      ClassReadOnly,
	codexproto.ModelList:       ClassReadOnly,
	codexproto.AccountRead:     ClassReadOnly,
	"config/read":              ClassReadOnly,
	"configRequirements/read":  ClassReadOnly,
	"experimentalFeature/list": ClassReadOnly,
	"mcpServerStatus/list":     ClassReadOnly,
	"permissionProfile/list":   ClassReadOnly,
	"skills/list":              ClassReadOnly,
	"hooks/list":               ClassReadOnly,
	"app/list":                 ClassReadOnly,
	"plugin/list":              ClassReadOnly,
	"thread/goal/get":          ClassReadOnly,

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
	codexproto.ThreadResume: ClassUnproven,
	codexproto.ThreadFork:   ClassUnproven,

	// thread/start SUCCEEDS against a real server with an empty home.
	// It was filed authenticating until the probe over the whole class
	// contradicted it, which is the second entry that class-wide
	// probing has corrected. Creating a thread evidently needs no
	// credential; what it does when there IS one is unestablished, and
	// establishing it means sending a turn. Unproven, and refused on a
	// managed home exactly as before.
	"thread/start": ClassUnproven,

	codexproto.ThreadUnsub:   ClassLocalMutation,
	codexproto.TurnInterrupt: ClassLocalMutation,
	"thread/archive":         ClassLocalMutation,
	"thread/unarchive":       ClassLocalMutation,
	"thread/name/set":        ClassLocalMutation,
	"thread/metadata/update": ClassLocalMutation,
	"thread/goal/set":        ClassLocalMutation,
	"thread/goal/clear":      ClassLocalMutation,

	// Authenticating: Codex acts on the account's behalf.
	//
	// Two of these are PROVEN so, and the distinction matters. A real
	// server with an empty home refuses account/rateLimits/read and
	// account/usage/read outright -- "codex account authentication
	// required" -- so sending either from a managed home presents that
	// home's access token upstream and can provoke the 401 that
	// triggers a refresh request, which is the definition of this
	// class.
	//
	// The rest are classified by DESIGN INTENT, not by probe: every one
	// of them fails an empty home on a missing threadId, before the
	// server gets far enough to say anything about a credential.
	// Proving them would need a real thread and a real turn, which is
	// the one thing this phase may not do. They are here because
	// sending a model turn is what they are for, and the conservative
	// error for a turn-sending method is to call it authenticating.
	codexproto.AccountRateRead: ClassAuthenticating,
	"account/usage/read":       ClassAuthenticating,
	// The two that make the model work, and the only two that spend
	// quota. turn/steer is here with turn/start because steering an
	// active turn continues it: the difference between them is where
	// the text goes, not whether the account pays.
	"turn/start":           ClassAuthenticatedRuntime,
	codexproto.TurnSteer:   ClassAuthenticatedRuntime,
	"thread/compact/start": ClassAuthenticating,
	"thread/inject_items":  ClassAuthenticating,
	"thread/shellCommand":  ClassAuthenticating,
	"thread/rollback":      ClassAuthenticating,
	"review/start":         ClassAuthenticating,

	// Credential mutation: never, anywhere.
	"account/logout":        ClassCredentialMutation,
	"account/login/start":   ClassCredentialMutation,
	"account/login/cancel":  ClassCredentialMutation,
	"mcpServer/oauth/login": ClassCredentialMutation,
}

// byNormalised is the lookup index over classified.
//
// Built once, and it PANICS on a collision: two canonical names that
// normalise to the same string are two entries that could disagree
// about what one wire method does, decided by map iteration order.
var byNormalised = normalisedIndex(classified)

// normalisedIndex is a named function rather than an inline literal so
// a test can hand it a colliding table and watch it refuse.
func normalisedIndex(src map[string]Class) map[string]Class {
	m := make(map[string]Class, len(src))
	for name, class := range src {
		n := normaliseMethod(name)
		if prev, dup := m[n]; dup && prev != class {
			panic("appserver: " + name + " normalises to an entry with a different class")
		}
		m[n] = class
	}
	return m
}

// Classify reports what a method does. Anything unlisted is unknown.
func Classify(method string) Class {
	if c, ok := byNormalised[normaliseMethod(method)]; ok {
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
	case ClassAuthenticatedRuntime:
		// Refused on EVERY connection, including one that may
		// otherwise authenticate, and refused HERE -- at the free-form
		// method string.
		//
		// This is the §18 boundary. A caller that bypasses the typed
		// capability and writes Call(ctx, "turn/start", ...) does not
		// get a turn; it gets this. The typed path does not route
		// through Call at all, so there is no argument a caller can
		// pass to reach a model turn by name.
		return fmt.Errorf("%w: %s spends the account's quota and is reachable only through the typed runtime capability, never by method name",
			ErrMethodNotPermitted, method)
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

// MethodsInClass is every method classified as class, in canonical
// spelling, sorted.
//
// It exists so a test can probe a whole class against a real server
// rather than a hand-copied sample of it: the sample is what went wrong
// the first time.
func MethodsInClass(class Class) []string {
	var out []string
	for m, c := range classified {
		if c == class {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}
