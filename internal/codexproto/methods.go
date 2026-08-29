// Package codexproto pins the Codex app-server method surface cux
// depends on, and checks it against the binary's own schema.
//
// Codex can describe its whole protocol offline:
//
//	codex app-server generate-json-schema --out DIR
//
// so there is no reason for cux to guess at method names, and no reason
// for a version bump to break cux silently. The generated inventory is
// checked in at testdata/codex-protocol/methods-0.146.0.json and a test
// asserts every method cux names is in it.
//
// Names only, not payload shapes. cux uses a small subset, and checking
// in half a megabyte of schema would make the diff unreadable at exactly
// the moment a version bump made it worth reading.
package codexproto

// Client requests cux issues. Every one is checked against the pinned
// inventory by TestEveryMethodCuxNamesExistsInTheProtocol.
const (
	Initialize      = "initialize"
	ThreadList      = "thread/list"
	ThreadLoaded    = "thread/loaded/list"
	ThreadRead      = "thread/read"
	ThreadResume    = "thread/resume"
	ThreadFork      = "thread/fork"
	ThreadUnsub     = "thread/unsubscribe"
	TurnInterrupt   = "turn/interrupt"
	TurnSteer       = "turn/steer"
	AccountRead     = "account/read"
	AccountRateRead = "account/rateLimits/read"
	ModelList       = "model/list"
)

// Initialized is the one notification a client sends.
const Initialized = "initialized"

// AuthTokensRefresh is a SERVER-TO-CLIENT request, and the reason this
// constant exists at all is so cux can refuse it by name.
//
// On a 401 the app-server does not refresh anything itself: it asks
// whichever client is connected to hand back a fresh access token, with
// previousAccountId as a hint for clients that manage several accounts.
// So the refresh lifecycle belongs to whoever answers.
//
// cux answering this would make cux the refresh owner — the exact thing
// Phase 7 declined to claim and Phase 7.5 did not establish. A client
// that never implements it never spends a single-use refresh token, and
// that is a property a test can hold to, unlike "do not launch Codex".
const AuthTokensRefresh = "account/chatgptAuthTokens/refresh"

// ServerNotifications cux understands. Anything else is ignored rather
// than treated as an error: the server sends 70 kinds and will send more
// next version, and a client that fails on an unknown notification
// breaks on every upgrade.
const (
	NotifyThreadStarted    = "thread/started"
	NotifyThreadClosed     = "thread/closed"
	NotifyThreadStatus     = "thread/status/changed"
	NotifyTurnStarted      = "turn/started"
	NotifyTurnCompleted    = "turn/completed"
	NotifyError            = "error"
	NotifyRemoteControl    = "remoteControl/status/changed"
	NotifyRateLimitsUpdate = "account/rateLimits/updated"
)
