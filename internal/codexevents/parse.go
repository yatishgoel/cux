package codexevents

import (
	"encoding/json"

	"github.com/yatishgoel/cux/internal/provider"
)

// neutral maps a native method onto cux's provider-neutral kind.
//
// A method absent from here is not an error and not a drop: it becomes
// an Event with Unknown set, the native method preserved, and no
// neutral kind. A future Codex adds notifications every release, and a
// map that answered "no kind" by inventing one would be reporting
// things that did not happen.
//
// Deltas and per-item chatter are deliberately absent. They ARE
// progress evidence -- the watchdog counts every frame -- but they have
// no neutral meaning and giving them one would flood a consumer that
// asked about turns with reasoning tokens.
var neutral = map[string]provider.EventKind{
	"turn/started":               provider.TurnStarted,
	"thread/started":             provider.SessionStarted,
	"thread/closed":              provider.SessionEnded,
	"thread/tokenUsage/updated":  provider.TokenUsageUpdated,
	"account/rateLimits/updated": provider.CapacityWarning,
}

// approvals are the server REQUESTS that mean a person is being asked
// something. Requests, not notifications: the server waits for an
// answer, and until it gets one the turn is not stalled, it is blocked.
var approvals = map[string]bool{
	"item/commandExecution/requestApproval": true,
	"item/fileChange/requestApproval":       true,
	"item/permissions/requestApproval":      true,
	"item/tool/requestUserInput":            true,
	"mcpServer/elicitation/request":         true,
}

// IsApprovalRequest reports a server request that blocks on a person.
func IsApprovalRequest(method string) bool { return approvals[method] }

// wire is the union of the payload fields this package reads.
//
// One struct rather than a type per notification: every field is
// optional in the JSON sense, encoding/json leaves absent ones zero,
// and the alternative is forty structs that differ by three fields. The
// cost is that a reader must check Method to know which fields mean
// anything, which is what Parse does.
type wire struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`

	Turn *struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Error  *struct {
			Message        string          `json:"message"`
			CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
		} `json:"error"`
	} `json:"turn"`

	Status *struct {
		Type        string   `json:"type"`
		ActiveFlags []string `json:"activeFlags"`
	} `json:"status"`

	Error *struct {
		Message        string          `json:"message"`
		CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
	} `json:"error"`
	WillRetry bool `json:"willRetry"`

	TokenUsage *TokenUsage `json:"tokenUsage"`

	Item *struct {
		ID     string `json:"id"`
		Parent string `json:"parentThreadId"`
	} `json:"item"`
	ParentThreadID string `json:"parentThreadId"`
}

// Parse reads one notification.
//
// It never fails. A method nobody knows, a payload that will not parse,
// a payload of the wrong shape: each produces an Event that says so and
// keeps the method. Phase 8 established that an unknown notification
// must be delivered rather than dropped or fatal, and "will not parse"
// is the same situation with less information.
func Parse(method string, params json.RawMessage) Event {
	e := Event{Method: method}
	if k, ok := neutral[method]; ok {
		e.Kind, e.KindKnown = k, true
		e.Emission = provider.EmitObserved
	} else if !isKnownMethod(method) {
		e.Unknown = true
	}

	var w wire
	if len(params) > 0 {
		// A decode failure leaves w zero and the event still carries
		// its method. The alternative -- returning an error -- makes
		// every caller decide what to do about a notification it cannot
		// read, and the answer is always "record that it happened".
		_ = json.Unmarshal(params, &w)
	}
	e.ThreadID, e.TurnID, e.ItemID = w.ThreadID, w.TurnID, w.ItemID
	e.Parent = w.ParentThreadID
	if w.Item != nil {
		if e.ItemID == "" {
			e.ItemID = w.Item.ID
		}
		if e.Parent == "" {
			e.Parent = w.Item.Parent
		}
	}

	switch method {
	case "turn/started", "turn/completed":
		if w.Turn != nil {
			if e.TurnID == "" {
				e.TurnID = w.Turn.ID
			}
			e.Status = TurnStatus(w.Turn.Status)
			// TERMINAL COMES FROM THE STATUS, NOT THE METHOD.
			// turn/completed carries failures and interruptions, and a
			// reader that took the name for an outcome would report a
			// failed turn as a good one.
			e.Terminal = e.Status.Terminal()
			if w.Turn.Error != nil {
				e.ErrClass, e.RawErrClass = classify(w.Turn.Error.CodexErrorInfo)
			}
		}
		if method == "turn/completed" {
			e.Kind, e.KindKnown, e.Emission = kindForStatus(e.Status)
		}

	case "error":
		if w.Error != nil {
			e.ErrClass, e.RawErrClass = classify(w.Error.CodexErrorInfo)
		}
		e.WillRetry = w.WillRetry
		// An error the server will retry itself is NOT terminal and is
		// NOT a failure: upstream documents that it does not interrupt
		// the turn. Reporting it as one would have cux abandon turns
		// that go on to succeed.
		if !e.WillRetry && e.ErrClass.AffectsTurn() {
			e.Kind, e.KindKnown = provider.TurnFailed, true
			e.Emission = provider.EmitObserved
		}
		if e.ErrClass.IsQuota() && !e.WillRetry {
			e.Kind, e.KindKnown = provider.CapacityExhausted, true
		}

	case "thread/status/changed":
		if w.Status != nil {
			for _, f := range w.Status.ActiveFlags {
				switch f {
				case "waitingOnApproval", "waitingOnUserInput":
					e.AwaitingHuman = true
					e.HumanReason = f
				}
			}
			if e.AwaitingHuman {
				e.Kind, e.KindKnown = provider.AwaitingHuman, true
				e.Emission = provider.EmitObserved
			}
		}

	case "thread/tokenUsage/updated":
		e.Tokens = w.TokenUsage
	}

	if approvals[method] {
		e.AwaitingHuman = true
		e.HumanReason = method
		e.Kind, e.KindKnown = provider.ApprovalRequested, true
		e.Emission = provider.EmitObserved
	}
	return e
}

// kindForStatus reads a terminal turn's neutral kind off its status.
//
// Interrupted is NOT a failure and not a success. cux has no neutral
// kind that means "somebody stopped it", so this reports no kind rather
// than picking the nearer wrong one.
func kindForStatus(s TurnStatus) (provider.EventKind, bool, provider.Emission) {
	switch s {
	case StatusCompleted:
		return provider.TurnCompleted, true, provider.EmitObserved
	case StatusFailed:
		return provider.TurnFailed, true, provider.EmitObserved
	}
	return "", false, provider.EmitNever
}

// classify reads CodexErrorInfo, which is either a bare string for a
// unit variant or an object with one key for a variant with fields.
func classify(raw json.RawMessage) (ErrorClass, string) {
	if len(raw) == 0 {
		// Absent upstream is an Option. "Nobody classified this" is the
		// honest answer, and it is NOT ErrOther, which is a thing Codex
		// says on purpose.
		return ErrUnclassified, ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if c, ok := known[s]; ok {
			return c, ""
		}
		return ErrUnclassified, s
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ErrUnclassified, ""
	}
	for k := range obj {
		if c, ok := known[k]; ok {
			return c, ""
		}
		return ErrUnclassified, k
	}
	return ErrUnclassified, ""
}
