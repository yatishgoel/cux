package wrapper

import (
	"io"

	"github.com/yatishgoel/cux/internal/ptyhost"
)

// Runtime starts one attempt of a provider's agent.
//
// Defined here, at the consumer, because the supervisor is its only
// caller — and because an adapter must be able to satisfy it without
// importing this package. Every type in these signatures is stdlib or a
// leaf, so providers/claude implements it structurally and nothing in
// the adapter depends on the supervisor that constructs it.
//
// The seam is an attempt, not a process.
//
// "One provider is one PTY child" is Claude's shape, not a universal
// one. It is currently enforced in four independent places, with a
// single Wait acting as the supervisor loop's clock. A provider that
// runs an app-server plus a client has no single wait whose return means
// "the attempt ended", so the seam is deliberately: start an attempt,
// tell me when it has finished, let me ask it to stop. Nothing here says
// "process", exposes a pid, or hands back anything that can be signalled
// directly.
//
// Making the supervisor loop itself tolerate a non-process runtime is a
// behavior change and belongs with the provider that needs it; this
// interface only declines to make it harder.
type Runtime interface {
	// Start begins one attempt.
	//
	// argv is what the supervisor wants this attempt to do, encoded in
	// Claude Code's argument grammar — `--resume <id>` for continuation,
	// a trailing positional for a seed message, the user's original
	// flags rebuilt by relaunchFlags. That grammar is above this seam
	// today, which means an adapter for a client that takes no argv
	// would have to reverse-parse intent back out of it. #62 replaces
	// argv with structured intent when it moves session identity behind
	// its own seam; until then, read this parameter as "the supervisor's
	// request, spelled in Claude's CLI".
	//
	// env is the environment the supervisor computed. It carries cux's
	// own CUX_WRAPPED and CUX_WRAPPER_PID, which cux's hooks and
	// /switch read; an adapter may add provider-specific variables on
	// top. Their presence is not an invitation: see the note on the
	// signal transport below.
	//
	// host is the PTY the attempt runs on, or nil when cux is passing
	// its own stdio through. An implementation that has nowhere to put a
	// PTY should fail rather than ignore a non-nil host, so that attach
	// is refused visibly instead of silently doing nothing.
	Start(argv, env []string, host *ptyhost.Host) (Session, error)
}

// Session is one running attempt.
//
// # Lifecycle
//
// Wait is called exactly once, from the supervisor's goroutine. Stop is
// called at most once per attempt, from the poll goroutine, and may run
// concurrently with Wait. Close is called once, after Wait has returned.
//
// Two overlaps are real and an implementation must tolerate them, so
// they are stated rather than left to be discovered:
//
//   - Close may run while Stop is still executing. The supervisor waits
//     for Wait and for its own poll goroutine, not for Stop.
//   - The next attempt's Start may begin while the previous attempt's
//     Stop is still executing.
//
// For Claude both are harmless — Stop touches only the old pid and Close
// only clears a resize target — and for Claude the second overlap is the
// point: strays are reaped while the replacement is starting, which is
// what keeps them from fighting it for stdin (issue #3). An adapter
// whose Close tears down a connection its own Stop is still using would
// break on both, which is why serialising them is tracked separately
// (#73) rather than assumed here.
type Session interface {
	// Wait blocks until the attempt has finished and returns the exit
	// code to propagate. A non-zero exit is not an error — agents exit
	// non-zero for ordinary reasons the supervisor handles. A non-nil
	// error means the wait itself failed and the supervisor gives up.
	Wait() (int, error)

	// Stop ends the attempt, narrating to w if it has to escalate.
	//
	// It must end it. Wait returning is the supervisor's only way out of
	// an attempt — there is no timeout anywhere in the loop — so an
	// implementation whose Stop leaves the attempt running hangs cux
	// forever, holding a swap it will never perform, on an account it
	// already knows is exhausted.
	//
	// This is exactly the line the capability model draws between
	// InterruptProcess and InterruptTurn. A turn-scoped interrupt that
	// leaves the session alive does NOT satisfy this method; a provider
	// that has only that must end the attempt some other way, or say it
	// cannot.
	Stop(w io.Writer)

	// Close releases what the attempt bound outside itself. It does not
	// stop anything.
	Close()
}

// A note on what is NOT behind this seam.
//
// The supervisor's poll loop reads cux's filesystem signals directly,
// which only exist because Claude Code runs cux's hooks. A provider
// without hooks gets a loop that observes nothing: no session id, no
// rate-limit swap, no turn accounting.
//
// The tempting workaround — having an adapter write cux's signal files
// so the loop reacts — would mean reimplementing Claude's hook protocol
// inside another provider's adapter, and is the wrong answer. Migrating
// the loop onto neutral events is #64. Until then this seam covers
// starting and stopping an attempt, and nothing about observing one.
