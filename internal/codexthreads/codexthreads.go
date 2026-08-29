// Package codexthreads reads Codex threads through the app-server.
//
// # Through the protocol, not through the database
//
// Codex keeps its sessions in state_5.sqlite, and reading that file
// directly would be quicker to write and wrong to depend on: it is an
// internal schema with a version number in its name, it says nothing
// about which threads are LOADED, and a reader holding it open contends
// with the WAL of a process that owns it. thread/list and
// thread/read are the supported view, and both answer without a
// credential -- verified against the real 0.146.0 binary against an
// empty home.
//
// # Fields cux does not invent
//
// Every field here exists in the protocol. Codex reports a status of
// notLoaded / idle / active / systemError, a source kind that
// distinguishes a sub-agent from a CLI session, a sessionId shared by
// threads in one session tree, and a cwd. cux does not add a "project",
// does not derive a parent from a name, and does not guess a status
// Codex did not give.
//
// # What is deliberately not carried
//
// Thread.preview is "usually the first user message". That is model
// conversation content, and this package drops it: cux is building a
// session index, not a transcript store, and content that arrives by
// accident is content that ends up in a log.
package codexthreads

import (
	"context"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
	"github.com/yatishgoel/cux/internal/provider"
)

// Status is a thread's runtime status, exactly as Codex reports it.
type Status string

// The four values in the 0.146.0 protocol.
const (
	StatusNotLoaded   Status = "notLoaded"
	StatusIdle        Status = "idle"
	StatusActive      Status = "active"
	StatusSystemError Status = "systemError"
	// StatusUnknown is for a value a later Codex introduces. Carried
	// through rather than mapped onto one of the above: cux inventing
	// "idle" for a status it does not recognise is how a caller is told
	// a thread is quiet when nobody knows.
	StatusUnknown Status = ""
)

// SourceKind says where a thread came from.
//
// The sub-agent kinds are kept apart rather than folded into one
// "agent", because Codex distinguishes them and a later phase asking
// "what are all my Codex workers doing" needs the distinction that
// already exists.
type SourceKind string

const (
	SourceCLI                 SourceKind = "cli"
	SourceVSCode              SourceKind = "vscode"
	SourceExec                SourceKind = "exec"
	SourceAppServer           SourceKind = "appServer"
	SourceSubAgent            SourceKind = "subAgent"
	SourceSubAgentReview      SourceKind = "subAgentReview"
	SourceSubAgentCompact     SourceKind = "subAgentCompact"
	SourceSubAgentThreadSpawn SourceKind = "subAgentThreadSpawn"
	SourceSubAgentOther       SourceKind = "subAgentOther"
	SourceUnknownKind         SourceKind = "unknown"
)

// IsSubAgent reports whether this thread was spawned by another.
func (k SourceKind) IsSubAgent() bool {
	switch k {
	case SourceSubAgent, SourceSubAgentReview, SourceSubAgentCompact,
		SourceSubAgentThreadSpawn, SourceSubAgentOther:
		return true
	}
	return false
}

// Thread is one Codex thread as cux carries it.
type Thread struct {
	// Ref is the provider-qualified identity. A bare id is what lets two
	// providers' sessions collide.
	Ref provider.SessionRef
	// SessionID groups threads belonging to one session tree, which is
	// how Codex expresses the fork/sub-agent relationship. Carried
	// verbatim; cux does not compute a parent from it.
	SessionID string
	// Status is Codex's, unmapped.
	Status Status
	// Source is where the thread came from.
	Source SourceKind
	// Cwd is the working directory Codex captured. It is NOT a "project
	// root": Claude's transcript-directory logic does not apply here,
	// and inventing a project from a cwd would be cux making up a field
	// Codex does not have.
	Cwd string
	// CreatedAt and UpdatedAt are Codex's unix seconds.
	CreatedAt time.Time
	UpdatedAt time.Time
	// CLIVersion is the Codex that created the thread.
	CLIVersion string
	// ModelProvider is Codex's own string, e.g. "openai".
	ModelProvider string
	// Ephemeral threads are not materialised on disk by Codex.
	Ephemeral bool
	// AgentRole and AgentNickname are set only for sub-agent threads.
	AgentRole     string
	AgentNickname string
	// Loaded reports whether the thread is currently in the server's
	// memory. Only thread/loaded/list can answer it, so it is false
	// unless that was consulted.
	Loaded bool
}

// wireThread is the protocol shape. Kept separate from Thread so a
// field Codex adds does not silently become part of cux's model, and so
// preview -- the first user message -- has somewhere to land and be
// dropped.
type wireThread struct {
	ID            string `json:"id"`
	SessionID     string `json:"sessionId"`
	Cwd           string `json:"cwd"`
	CreatedAt     int64  `json:"createdAt"`
	UpdatedAt     int64  `json:"updatedAt"`
	CLIVersion    string `json:"cliVersion"`
	ModelProvider string `json:"modelProvider"`
	Ephemeral     bool   `json:"ephemeral"`
	AgentRole     string `json:"agentRole"`
	AgentNickname string `json:"agentNickname"`
	Source        string `json:"source"`
	Status        struct {
		Type string `json:"type"`
	} `json:"status"`
	// Preview is read and NOT copied into Thread. Naming it here is
	// deliberate: a reader of this struct can see that cux knows the
	// field exists and chose not to carry it.
	Preview string `json:"preview"`
}

func (w wireThread) toThread() Thread {
	return Thread{
		Ref: provider.SessionRef{
			Provider: provider.Codex,
			ID:       w.ID,
		},
		SessionID:     w.SessionID,
		Status:        toStatus(w.Status.Type),
		Source:        SourceKind(w.Source),
		Cwd:           w.Cwd,
		CreatedAt:     unixOrZero(w.CreatedAt),
		UpdatedAt:     unixOrZero(w.UpdatedAt),
		CLIVersion:    w.CLIVersion,
		ModelProvider: w.ModelProvider,
		Ephemeral:     w.Ephemeral,
		AgentRole:     w.AgentRole,
		AgentNickname: w.AgentNickname,
	}
}

func unixOrZero(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

// toStatus maps Codex's status, and refuses to guess.
func toStatus(s string) Status {
	switch Status(s) {
	case StatusNotLoaded, StatusIdle, StatusActive, StatusSystemError:
		return Status(s)
	}
	return StatusUnknown
}

// ListOptions narrows a listing. Every field is optional, matching the
// protocol.
type ListOptions struct {
	// Cwd filters to threads whose captured cwd matches.
	Cwd []string
	// Archived returns archived threads instead of live ones.
	Archived bool
	// Cursor continues a previous page.
	Cursor string
}

// Page is one page of threads.
type Page struct {
	Threads    []Thread
	NextCursor string
}

// List enumerates threads through the app-server.
func List(ctx context.Context, c *appserver.Client, opts ListOptions) (Page, error) {
	params := map[string]any{}
	if len(opts.Cwd) > 0 {
		params["cwd"] = opts.Cwd
	}
	if opts.Archived {
		params["archived"] = true
	}
	if opts.Cursor != "" {
		params["cursor"] = opts.Cursor
	}
	var res struct {
		Data       []wireThread `json:"data"`
		NextCursor *string      `json:"nextCursor"`
	}
	if err := c.Call(ctx, codexproto.ThreadList, params, &res); err != nil {
		return Page{}, fmt.Errorf("codexthreads: list: %w", err)
	}
	out := Page{Threads: make([]Thread, 0, len(res.Data))}
	for _, w := range res.Data {
		if w.ID == "" {
			// A thread with no id cannot be referred to, and a
			// SessionRef with an empty id is the bare-string problem
			// with extra steps.
			continue
		}
		out.Threads = append(out.Threads, w.toThread())
	}
	if res.NextCursor != nil {
		out.NextCursor = *res.NextCursor
	}
	return out, nil
}

// Loaded returns the ids of threads currently in the server's memory.
//
// Ids only: that is what the protocol returns for this method, and cux
// does not fabricate Thread values from them.
func Loaded(ctx context.Context, c *appserver.Client) ([]provider.SessionRef, error) {
	var res struct {
		Data []string `json:"data"`
	}
	if err := c.Call(ctx, codexproto.ThreadLoaded, map[string]any{}, &res); err != nil {
		return nil, fmt.Errorf("codexthreads: loaded: %w", err)
	}
	out := make([]provider.SessionRef, 0, len(res.Data))
	for _, id := range res.Data {
		if id == "" {
			continue
		}
		out = append(out, provider.SessionRef{Provider: provider.Codex, ID: id})
	}
	return out, nil
}

// Read returns one thread's metadata.
//
// includeTurns is deliberately NOT exposed. Turns are the conversation,
// and this package indexes sessions rather than storing transcripts.
func Read(ctx context.Context, c *appserver.Client, ref provider.SessionRef) (Thread, error) {
	if ref.Provider != provider.Codex {
		return Thread{}, fmt.Errorf("codexthreads: %s is not a Codex session", ref.Provider)
	}
	if ref.ID == "" {
		return Thread{}, fmt.Errorf("codexthreads: a session reference with no id")
	}
	var res struct {
		Thread wireThread `json:"thread"`
	}
	if err := c.Call(ctx, codexproto.ThreadRead, map[string]any{
		"threadId": ref.ID,
	}, &res); err != nil {
		return Thread{}, fmt.Errorf("codexthreads: read %s: %w", ref.ID, err)
	}
	if res.Thread.ID == "" {
		return Thread{}, fmt.Errorf("codexthreads: the server returned a thread with no id")
	}
	return res.Thread.toThread(), nil
}

// ListWithLoaded lists threads and marks which are in memory.
//
// Two calls, because the protocol has two: thread/list returns Thread
// objects and thread/loaded/list returns bare ids. Merging them here
// rather than in a caller keeps the "is it live" question answerable
// without every caller knowing that.
func ListWithLoaded(ctx context.Context, c *appserver.Client, opts ListOptions) (Page, error) {
	page, err := List(ctx, c, opts)
	if err != nil {
		return Page{}, err
	}
	loaded, err := Loaded(ctx, c)
	if err != nil {
		// The listing is still worth returning; the liveness is what
		// could not be established, and saying so beats failing both.
		return page, fmt.Errorf("codexthreads: threads listed but liveness unknown: %w", err)
	}
	live := make(map[string]struct{}, len(loaded))
	for _, r := range loaded {
		live[r.ID] = struct{}{}
	}
	for i := range page.Threads {
		if _, ok := live[page.Threads[i].Ref.ID]; ok {
			page.Threads[i].Loaded = true
		}
	}
	return page, nil
}
