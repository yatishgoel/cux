// Package codexevents turns Codex app-server notifications into typed
// runtime events, without pretending they are Claude's.
//
// Everything here follows docs/codex-events-0.146.md, which records the
// native semantics BEFORE any conversion. Two of them decide the shape
// of this package:
//
//   - `turn/completed` is the TERMINAL notification, not the success
//     one. It carries a status of completed, interrupted or failed, so
//     a failed turn arrives under that name. Nothing here may read the
//     method as an outcome.
//   - the `error` notification does not necessarily end a turn.
//     `willRetry` marks one the app-server retries itself, which makes
//     it progress evidence rather than a terminal condition.
package codexevents

import (
	"github.com/yatishgoel/cux/internal/provider"
)

// TurnStatus is the protocol's own turn outcome, not cux's reading of
// one. The four values are TurnStatus in protocol/v2/turn.rs.
type TurnStatus string

const (
	// StatusUnknown is the zero value: a status this build has never
	// seen, or one that was absent. Never treated as an outcome.
	StatusUnknown     TurnStatus = ""
	StatusInProgress  TurnStatus = "inProgress"
	StatusCompleted   TurnStatus = "completed"
	StatusInterrupted TurnStatus = "interrupted"
	StatusFailed      TurnStatus = "failed"
)

// Terminal reports whether this status ends a turn.
//
// A status cux does not recognise is NOT terminal. The alternative --
// treating an unknown status as an ending -- would have a future Codex
// status silently close turns that are still running.
func (s TurnStatus) Terminal() bool {
	return s == StatusCompleted || s == StatusInterrupted || s == StatusFailed
}

// Succeeded reports the one status that means the turn did what it was
// asked. Stated as its own method so no caller writes `!= failed`,
// which is true of an interrupted turn and of a status nobody has seen.
func (s TurnStatus) Succeeded() bool { return s == StatusCompleted }

// ErrorClass is the structured error taxonomy, taken from Codex's own
// CodexErrorInfo rather than from parsing a message.
//
// The message field exists and is deliberately not consulted: it is
// user-visible prose that changes between releases, and matching on it
// is the mechanism that once had cux restart healthy Claude sessions
// over "concurrent subagent limit reached".
type ErrorClass string

const (
	// ErrUnclassified is the zero value AND the honest answer when
	// codexErrorInfo is absent -- it is an Option upstream. Never a
	// default that means something.
	ErrUnclassified ErrorClass = ""

	ErrContextWindowExceeded ErrorClass = "context_window_exceeded"
	ErrSessionBudgetExceeded ErrorClass = "session_budget_exceeded"
	ErrUsageLimitExceeded    ErrorClass = "usage_limit_exceeded"
	ErrServerOverloaded      ErrorClass = "server_overloaded"
	ErrCyberPolicy           ErrorClass = "cyber_policy"
	ErrHTTPConnectionFailed  ErrorClass = "http_connection_failed"
	ErrStreamConnectFailed   ErrorClass = "response_stream_connection_failed"
	ErrInternalServerError   ErrorClass = "internal_server_error"
	ErrUnauthorized          ErrorClass = "unauthorized"
	ErrBadRequest            ErrorClass = "bad_request"
	ErrSandboxError          ErrorClass = "sandbox_error"
	ErrStreamDisconnected    ErrorClass = "response_stream_disconnected"
	ErrTooManyFailedAttempts ErrorClass = "response_too_many_failed_attempts"
	ErrTurnNotSteerable      ErrorClass = "active_turn_not_steerable"
	ErrThreadRollbackFailed  ErrorClass = "thread_rollback_failed"
	ErrOther                 ErrorClass = "other"
)

// known is every class this build recognises.
//
// A map rather than a switch so an unrecognised value is preserved
// VERBATIM in the event's Raw field instead of collapsing to
// ErrOther -- "cux does not know this class" and "Codex said other"
// are different sentences, and only one of them is a fact about Codex.
var known = map[string]ErrorClass{
	string(ErrContextWindowExceeded): ErrContextWindowExceeded,
	string(ErrSessionBudgetExceeded): ErrSessionBudgetExceeded,
	string(ErrUsageLimitExceeded):    ErrUsageLimitExceeded,
	string(ErrServerOverloaded):      ErrServerOverloaded,
	string(ErrCyberPolicy):           ErrCyberPolicy,
	string(ErrHTTPConnectionFailed):  ErrHTTPConnectionFailed,
	string(ErrStreamConnectFailed):   ErrStreamConnectFailed,
	string(ErrInternalServerError):   ErrInternalServerError,
	string(ErrUnauthorized):          ErrUnauthorized,
	string(ErrBadRequest):            ErrBadRequest,
	string(ErrSandboxError):          ErrSandboxError,
	string(ErrStreamDisconnected):    ErrStreamDisconnected,
	string(ErrTooManyFailedAttempts): ErrTooManyFailedAttempts,
	string(ErrTurnNotSteerable):      ErrTurnNotSteerable,
	string(ErrThreadRollbackFailed):  ErrThreadRollbackFailed,
	string(ErrOther):                 ErrOther,
}

// IsQuota reports a class that means the ACCOUNT ran out, as opposed to
// the network failing or the credential being wrong.
//
// Three separate variants upstream and three separate answers here,
// because they drive different recovery: a quota exhaustion is a reason
// to consider another account, a network failure is a reason to wait,
// and unauthorized is neither.
func (c ErrorClass) IsQuota() bool {
	return c == ErrUsageLimitExceeded || c == ErrSessionBudgetExceeded
}

// IsTransport reports a class that means the connection or the service
// failed, as opposed to the account or the request.
func (c ErrorClass) IsTransport() bool {
	switch c {
	case ErrHTTPConnectionFailed, ErrStreamConnectFailed, ErrStreamDisconnected,
		ErrTooManyFailedAttempts, ErrServerOverloaded, ErrInternalServerError:
		return true
	}
	return false
}

// IsAuth reports the class that means the credential was refused.
func (c ErrorClass) IsAuth() bool { return c == ErrUnauthorized }

// AffectsTurn mirrors upstream's CodexErrorInfo::affects_turn_status.
//
// Two classes do NOT fail a turn even though they are errors, and
// upstream says which: thread_rollback_failed and
// active_turn_not_steerable. Mirrored rather than re-derived, and an
// unrecognised class is treated as affecting the turn -- the
// conservative direction, since the alternative silently ignores a
// future error that does end turns.
func (c ErrorClass) AffectsTurn() bool {
	return c != ErrThreadRollbackFailed && c != ErrTurnNotSteerable
}

// Event is one notification, understood.
//
// It keeps the native method and identifiers alongside the neutral
// reading, because the neutral reading is lossy on purpose and a
// consumer that needs the difference must be able to get at it.
type Event struct {
	// Method is the native wire name, always. Set even when nothing
	// else could be understood.
	Method string

	// Kind is the provider-neutral reading, and Emission says how cux
	// came by it. KindKnown is false when this build has no neutral
	// kind for the method -- which is not an error and not a drop.
	Kind      provider.EventKind
	KindKnown bool
	Emission  provider.Emission

	// ThreadID, TurnID and ItemID are the native identifiers, kept
	// verbatim. Empty means the notification did not carry one.
	ThreadID string
	TurnID   string
	ItemID   string

	// Status is the turn status when the notification carries one.
	Status TurnStatus

	// Terminal says this event ENDS the turn it names. Computed from
	// the payload, never from the method name -- turn/completed carries
	// failures and interruptions too.
	Terminal bool

	// AwaitingHuman and HumanReason come from the thread's own active
	// flags, not from inferring anything out of silence.
	AwaitingHuman bool
	HumanReason   string

	// ErrClass and WillRetry describe an error notification.
	// WillRetry true means the app-server retries this itself, so the
	// turn is still running and this is progress evidence.
	ErrClass  ErrorClass
	WillRetry bool

	// RawErrClass is what the wire said when this build does not
	// recognise the class. Preserved rather than collapsed to "other",
	// because "cux does not know this" and "Codex said other" are
	// different sentences.
	RawErrClass string

	// Tokens is per-TURN token usage, when reported. Not account quota:
	// the usage monitor stays authoritative for that, and conflating
	// them would have a turn's tokens read as headroom.
	Tokens *TokenUsage

	// Parent is a subagent's parent thread, when the payload names one.
	Parent string

	// Unknown marks a method this build has never seen. Delivered, not
	// dropped and not fatal.
	Unknown bool
}

// TokenUsage is one turn's token consumption.
//
// The field names are the wire's, and the NESTING is too: the
// notification carries {total, last, modelContextWindow}, each of
// total and last being a full breakdown. The first version of this
// struct read the breakdown fields at the top level and so parsed
// every reading as zero -- and it passed its fixture test, because the
// fixture was written from the same wrong assumption. The first real
// turn is what found it, which is exactly what a Level 4 run is for.
type TokenUsage struct {
	// Total is the thread's cumulative usage.
	Total TokenBreakdown `json:"total"`
	// Last is the most recent upstream completion's usage.
	Last TokenBreakdown `json:"last"`
	// ContextWindow is the model's window, when reported.
	ContextWindow *int64 `json:"modelContextWindow"`
}

// TokenBreakdown is one usage reading.
type TokenBreakdown struct {
	TotalTokens     int64 `json:"totalTokens"`
	Input           int64 `json:"inputTokens"`
	CachedInput     int64 `json:"cachedInputTokens"`
	CacheWriteInput int64 `json:"cacheWriteInputTokens"`
	Output          int64 `json:"outputTokens"`
	ReasoningOutput int64 `json:"reasoningOutputTokens"`
}

// TurnStartResponse is what turn/start returns.
//
// `TurnStartResponse{turn: Turn}` in the schema, so the id is at
// `turn.id`. Named and exported so there is ONE decoding path: the
// Level-4 harness had its own inline struct reading `turnId`, got an
// empty string, matched no terminal event and waited out an
// eight-minute deadline while the turn completed perfectly.
//
// A shape used in two places gets misread in one of them.
type TurnStartResponse struct {
	Turn TurnRef `json:"turn"`
}

// TurnRef is the subset of the protocol's Turn that cux reads.
//
// Deliberately partial: cux wants the identity and the outcome, not
// the items, which are the conversation. Unknown fields are ignored by
// encoding/json, so a future Turn gains fields without breaking this.
type TurnRef struct {
	ID          string     `json:"id"`
	Status      TurnStatus `json:"status"`
	StartedAt   *int64     `json:"startedAt"`
	CompletedAt *int64     `json:"completedAt"`
	DurationMs  *int64     `json:"durationMs"`
}
