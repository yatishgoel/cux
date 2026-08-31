package appserver

import (
	"context"
	"errors"
	"fmt"
)

// The one path to a model turn.
//
// # Why this is not a method string
//
// Call takes a free-form method, and Phase 8's review demonstrated what
// that means: `Call(ctx, "turn/start", ...)` was a one-liner. The gate
// there refuses the class outright, so the obvious bypass now fails.
//
// But a gate that refuses a NAME can be defeated by a name, and the
// only durable answer is not to have one. RuntimeOp is a closed set of
// operations; there is no argument a caller can pass to reach a model
// turn by spelling it. A future method joins this set by somebody
// adding a constant, in this file, on purpose.

// ErrNoRuntimeAuthority means this connection may not make the model
// work, whatever it was asked to do.
var ErrNoRuntimeAuthority = errors.New("appserver: this connection is not authorised to spend an account's quota")

// RuntimeOp is an operation that makes the model work.
//
// A closed enum. Its String is the wire method, so the method name
// exists exactly once and only for operations somebody enumerated.
type RuntimeOp int

const (
	// OpNone is the zero value and is not an operation. A caller that
	// forgot to set the field asks for nothing, which is the failure
	// the zero value should produce.
	OpNone RuntimeOp = iota
	// OpTurnStart begins a turn.
	OpTurnStart
	// OpTurnSteer continues the active turn with more input.
	OpTurnSteer
)

func (o RuntimeOp) method() (string, bool) {
	switch o {
	case OpTurnStart:
		return "turn/start", true
	case OpTurnSteer:
		return "turn/steer", true
	}
	return "", false
}

// RuntimeAuthority is proof that a connection may spend one specific
// account's quota.
//
// Constructed by codexruntime AFTER it has verified that the runtime is
// bound to an active slot whose home matches and whose store record
// says so. It is passed into New rather than set later, so a client
// either has it from the start or never does -- there is no moment at
// which an unauthorised client becomes authorised.
//
// The fields are recorded to be CHECKED, not to be trusted: every
// authenticated operation asserts that the account it is about is the
// account this connection was built for. That is what stops a caller
// with a legitimate client from directing a turn at somebody else.
type RuntimeAuthority struct {
	// Slot is the managed slot this connection may act for.
	Slot int
	// AccountID and WorkspaceID are the canonical identity.
	AccountID   string
	WorkspaceID string
	// Home is the canonical CODEX_HOME the runtime is serving.
	Home string
}

// Valid reports whether an authority names something.
func (a RuntimeAuthority) Valid() bool {
	return a.Slot > 0 && a.AccountID != "" && a.Home != ""
}

// RuntimeRequest is one authenticated runtime operation.
type RuntimeRequest struct {
	// Op says what to do. There is no method string.
	Op RuntimeOp

	// Params is the operation's payload.
	Params any

	// ForAccount is the account the CALLER believes it is acting for.
	//
	// Required, and checked against the connection's own authority.
	// Without it a caller holding a legitimate client for account A
	// could send a turn it believed was for account B, and the only
	// thing that would notice is the bill.
	ForAccount string

	// ForSlot is the slot the caller believes it is acting for.
	ForSlot int
}

// CallRuntime performs one authenticated runtime operation.
//
// Everything it refuses, it refuses BEFORE marshalling, so a refused
// operation never reaches the wire. That ordering is the property the
// tests assert: an error after the frame has gone is not a refusal.
func (c *Client) CallRuntime(ctx context.Context, req RuntimeRequest, result any) error {
	if c == nil {
		return ErrClosed
	}
	if !c.authority.Valid() {
		return fmt.Errorf("%w: it holds no runtime authority", ErrNoRuntimeAuthority)
	}
	if !c.mayAuthenticate {
		// Belt and braces: an authority should never exist on a
		// connection that may not authenticate, and codexruntime will
		// not build one. Checked anyway, because "should never" is not
		// a guarantee and this is the operation that costs money.
		return fmt.Errorf("%w: it may not authenticate at all", ErrNoRuntimeAuthority)
	}
	method, ok := req.Op.method()
	if !ok {
		return fmt.Errorf("%w: %d is not a runtime operation", ErrMethodNotPermitted, req.Op)
	}
	if req.ForAccount == "" || req.ForSlot <= 0 {
		return fmt.Errorf("%w: the request does not say which account and slot it is for",
			ErrNoRuntimeAuthority)
	}
	if req.ForAccount != c.authority.AccountID || req.ForSlot != c.authority.Slot {
		return fmt.Errorf("%w: this connection acts for slot %d and the request is for slot %d",
			ErrNoRuntimeAuthority, c.authority.Slot, req.ForSlot)
	}
	// Classification still applies. A runtime operation that somebody
	// reclassified out of ClassAuthenticatedRuntime should stop being
	// reachable here too, rather than quietly keeping a private door.
	if Classify(method) != ClassAuthenticatedRuntime {
		return fmt.Errorf("%w: %s is not classified as an authenticated model turn", ErrMethodNotPermitted, method)
	}
	if Reserved(method) {
		return fmt.Errorf("%w: %s is reserved", ErrMethodNotPermitted, method)
	}
	return c.call(ctx, method, req.Params, result)
}

// Authority reports what this connection may act for. Zero when none.
func (c *Client) Authority() RuntimeAuthority { return c.authority }
