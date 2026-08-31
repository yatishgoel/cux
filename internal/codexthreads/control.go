package codexthreads

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
	"github.com/yatishgoel/cux/internal/provider"
)

// Resumed is what a resume or fork gives back: the thread, and the
// configuration the server says it is running under.
//
// The configuration is carried because Codex returns it and a caller
// deciding whether to act on a thread needs it -- but it is Codex's
// vocabulary, kept in a Codex type, not smuggled into a neutral one.
type Resumed struct {
	Thread Thread
	// Model and ModelProvider are what the thread will use.
	Model         string
	ModelProvider string
	// Cwd is the working directory the server resolved.
	Cwd string
	// ApprovalPolicy and Sandbox are Codex's own settings, carried
	// verbatim as strings: cux does not model Codex's approval system
	// and inventing an enum for it would be inventing meaning.
	ApprovalPolicy string
	Sandbox        string
}

// Resume asks the runtime to load a thread. It does NOT start a turn.
//
// The distinction is the whole of this function. In Codex's own words,
// thread/resume "loads the thread from disk by thread_id and resumes
// it", and "if thread_id identifies a running thread, app-server
// rejoins that thread". Nothing in the request or the response begins
// generation: turn/start is a separate method, classified separately,
// and refused on any connection holding a credential cux does not own.
//
// So "resume" here means: this thread becomes the runtime's business
// again, and cux gets back its identity and settings. It does not mean
// "resume and continue".
func Resume(ctx context.Context, c *appserver.Client, ref provider.SessionRef) (Resumed, error) {
	if err := checkRef(ref); err != nil {
		return Resumed{}, err
	}
	var res wireResumed
	if err := c.Call(ctx, codexproto.ThreadResume, map[string]any{
		"threadId": ref.ID,
	}, &res); err != nil {
		return Resumed{}, fmt.Errorf("codexthreads: resume %s: %w", ref.ID, err)
	}
	return res.toResumed("resume")
}

// Fork copies a thread into a new one and returns the child.
//
// Codex describes it as "load the thread from disk by thread_id and
// fork it into a new thread" -- a copy, not a continuation. The child
// is a first-class thread with its own id, and cux returns it
// provider-qualified like any other.
//
// The parent is carried in the result rather than inferred: Codex's
// sessionId groups a session tree, and the fork response gives the
// child's, so a caller can relate them without cux computing a
// relationship the protocol did not state.
func Fork(ctx context.Context, c *appserver.Client, parent provider.SessionRef) (Resumed, provider.SessionRef, error) {
	if err := checkRef(parent); err != nil {
		return Resumed{}, provider.SessionRef{}, err
	}
	var res wireResumed
	if err := c.Call(ctx, codexproto.ThreadFork, map[string]any{
		"threadId": parent.ID,
	}, &res); err != nil {
		return Resumed{}, provider.SessionRef{}, fmt.Errorf("codexthreads: fork %s: %w", parent.ID, err)
	}
	child, err := res.toResumed("fork")
	if err != nil {
		return Resumed{}, provider.SessionRef{}, err
	}
	if child.Thread.Ref.ID == parent.ID {
		// A fork that returned the parent is not a fork, and treating it
		// as one would give a caller two names for one thread.
		return Resumed{}, provider.SessionRef{}, fmt.Errorf("codexthreads: fork returned the parent's own id")
	}
	return child, parent, nil
}

// Interrupt ends the active turn on a thread.
//
// Codex's primitive, not Claude's. Claude interrupts a PROCESS -- a
// signal to a child that stops whatever it was doing. Codex ends a
// TURN, identified by thread and turn, while the runtime carries on.
// Collapsing the two would lose the part that matters: which unit of
// work stopped.
//
// Both identifiers are required by the protocol, and cux does not
// invent a turn id: a caller that does not know which turn is running
// does not know what it is stopping.
func Interrupt(ctx context.Context, c *appserver.Client, ref provider.SessionRef, turnID string) error {
	if err := checkRef(ref); err != nil {
		return err
	}
	if turnID == "" {
		return fmt.Errorf("codexthreads: interrupt needs the turn id; cux does not guess which turn is running")
	}
	if err := c.Call(ctx, codexproto.TurnInterrupt, map[string]any{
		"threadId": ref.ID,
		"turnId":   turnID,
	}, nil); err != nil {
		return fmt.Errorf("codexthreads: interrupt %s: %w", ref.ID, err)
	}
	return nil
}

// Steer adds input to a turn that is already running.
//
// Also not Claude's. Claude injects keystrokes into a terminal, which
// has no notion of which turn is being typed into. Codex requires
// expectedTurnId as a PRECONDITION -- "the request fails when it does
// not match the currently active turn" -- so steering something that
// has already moved on is refused by the server rather than delivered
// to the wrong place.
//
// That precondition is the reason these are separate capabilities and
// not one "send text".
//
// Note the classification: steer is ClassAuthenticating, because adding
// input to a live turn is Codex acting on the account's behalf. It is
// therefore refused on a connection holding a credential cux does not
// own, and this function is reachable in Phase 8 only against a fixture.
// Actor is the account a caller believes it is acting for.
//
// Required by every operation that spends quota, and checked against
// the connection's own authority. It exists so the CALLER states its
// belief: without it, a caller holding a legitimate client for one
// account could send a turn it thought was for another, and the only
// thing that would notice is the bill.
type Actor struct {
	AccountID string
	Slot      int
}

func Steer(ctx context.Context, c *appserver.Client, actor Actor, ref provider.SessionRef, expectedTurnID string, input []UserInput) (string, error) {
	if err := checkRef(ref); err != nil {
		return "", err
	}
	if expectedTurnID == "" {
		return "", fmt.Errorf("codexthreads: steer needs the expected turn id; it is the precondition that stops input reaching the wrong turn")
	}
	if len(input) == 0 {
		return "", fmt.Errorf("codexthreads: steer needs input")
	}
	var res struct {
		TurnID string `json:"turnId"`
	}
	// Through the typed capability, never by method name. Steering an
	// active turn continues it, so it spends the account's quota
	// exactly as starting one does.
	if err := c.CallRuntime(ctx, appserver.RuntimeRequest{
		Op:         appserver.OpTurnSteer,
		ForAccount: actor.AccountID,
		ForSlot:    actor.Slot,
		Params: map[string]any{
			"threadId":       ref.ID,
			"expectedTurnId": expectedTurnID,
			"input":          input,
		},
	}, &res); err != nil {
		return "", fmt.Errorf("codexthreads: steer %s: %w", ref.ID, err)
	}
	if res.TurnID == "" {
		return "", fmt.Errorf("codexthreads: the server accepted a steer but named no turn")
	}
	return res.TurnID, nil
}

// UserInput is one piece of steer input, in Codex's shape.
type UserInput struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// Text builds a text input item.
func Text(s string) UserInput { return UserInput{Type: "text", Text: s} }

type wireResumed struct {
	Thread         wireThread      `json:"thread"`
	Model          string          `json:"model"`
	ModelProvider  string          `json:"modelProvider"`
	Cwd            string          `json:"cwd"`
	ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	Sandbox        json.RawMessage `json:"sandbox"`
}

func (w wireResumed) toResumed(op string) (Resumed, error) {
	if w.Thread.ID == "" {
		return Resumed{}, fmt.Errorf("codexthreads: the server answered a %s with no thread id", op)
	}
	return Resumed{
		Thread:         w.Thread.toThread(),
		Model:          w.Model,
		ModelProvider:  w.ModelProvider,
		Cwd:            w.Cwd,
		ApprovalPolicy: rawString(w.ApprovalPolicy),
		Sandbox:        rawString(w.Sandbox),
	}, nil
}

// rawString renders Codex's own enum or object as text.
//
// Verbatim rather than parsed: cux does not model Codex's approval or
// sandbox systems, and inventing an enum for them would be inventing
// meaning cux cannot maintain across versions.
func rawString(r json.RawMessage) string {
	if len(r) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(r, &s) == nil {
		return s
	}
	return string(r)
}

func checkRef(ref provider.SessionRef) error {
	if ref.Provider != provider.Codex {
		return fmt.Errorf("codexthreads: %s is not a Codex session", ref.Provider)
	}
	if ref.ID == "" {
		return fmt.Errorf("codexthreads: a session reference with no id")
	}
	return nil
}
