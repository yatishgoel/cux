package task

import (
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/registry"
)

// The one place provider-specific liveness becomes neutral owner health.
//
// §6: no new heartbeat daemon. The registry already carries what a
// coordinator needs -- Claude's wrapper and Codex's supervisor each
// publish into it, and Live is already provider-neutral. This maps it
// and nothing more.
//
// Everything provider-shaped stops at this function. Nothing downstream
// learns that Codex has an app-server or that Claude has signal files.

// RealityFromRegistry reads what is running on THIS machine.
//
// # Why Complete is true
//
// The registry is machine-local and exhaustive for this machine: every
// live cux-supervised session writes a file, and List prunes the ones
// whose process is gone. So for sessions on this machine the answer
// really is complete.
//
// That is also its limit, and the reason OwnerUnknown exists. A claim
// made on another machine names a session this registry never saw, and
// reporting that as OwnerLost would be a confident guess about a
// laptop that is simply elsewhere. Callers that may be looking at
// another machine's claims should set Complete false themselves.
func RealityFromRegistry(entries []registry.Entry) Reality {
	r := Reality{
		Sessions: make(map[provider.SessionRef]LiveSession, len(entries)),
		Complete: true,
		Now:      time.Now().UTC(),
	}
	for _, e := range entries {
		ref := sessionRefOf(e)
		if ref.ID == "" {
			// A wrapper that has not learned its session id yet is
			// running, but nothing can be said about WHICH session --
			// and inventing a key for it would let an unrelated task
			// match a session that is not its owner.
			continue
		}
		live := LiveSession{Session: ref}
		if e.Live != nil {
			live.AwaitingHuman = e.Live.AwaitingHuman
			live.LastProgress = e.Live.LastProgressAt
			// A watchdog classification, carried across as one bit.
			// Phase 10 acts on none of it and neither does this: it is
			// evidence for a human, not grounds for eviction.
			live.Unhealthy = e.Live.Health != "" && e.Live.Health != "healthy"
		}
		if live.LastProgress.IsZero() {
			live.LastProgress = e.UpdatedAt
		}
		r.Sessions[ref] = live
	}
	return r
}

// sessionRefOf builds the neutral identity from a registry entry.
//
// Both halves or nothing: a bare id is not an identity, because two
// providers mint ids independently and nothing stops the strings
// colliding. registry.Entry has carried the provider since before a
// second one existed, for exactly this.
func sessionRefOf(e registry.Entry) provider.SessionRef {
	id := e.SessionID
	if id == "" && e.Live != nil {
		id = e.Live.Session
	}
	if id == "" || !e.Provider.Known() {
		return provider.SessionRef{}
	}
	return provider.SessionRef{Provider: e.Provider, ID: id}
}

// UnassignedSessions returns live sessions that own no task.
//
// §40: a running session without a task is a real and ordinary state,
// and it must be SHOWN rather than attached to the nearest task. cux
// has no way to know what an ad-hoc session is doing, and guessing
// would put a task's name on work that has nothing to do with it.
func UnassignedSessions(tasks []Task, r Reality) []LiveSession {
	owned := map[provider.SessionRef]bool{}
	for _, t := range tasks {
		if t.State.Owned() && t.Owner.Held() {
			owned[t.Owner.Session] = true
		}
	}
	var out []LiveSession
	for ref, live := range r.Sessions {
		if !owned[ref] {
			out = append(out, live)
		}
	}
	return out
}
