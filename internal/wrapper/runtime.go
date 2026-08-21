package wrapper

import (
	"io"

	"github.com/inulute/cux/internal/ptyhost"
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
	// argv is what to run the agent with. env is the environment the
	// supervisor computed — it carries cux's own CUX_WRAPPED and
	// CUX_WRAPPER_PID contract, which every provider's child needs
	// because cux's hooks and /switch read them; an adapter may add
	// provider-specific variables on top. host is the PTY the attempt
	// runs on, or nil when cux is passing its own stdio through.
	Start(argv, env []string, host *ptyhost.Host) (Session, error)
}

// Session is one running attempt.
type Session interface {
	// Wait blocks until the attempt has finished and returns the exit
	// code to propagate. A non-zero exit is not an error — agents exit
	// non-zero for ordinary reasons the supervisor handles. A non-nil
	// error means the wait itself failed and the supervisor gives up.
	Wait() (int, error)

	// Stop asks the attempt to end, narrating to w if it has to escalate.
	// It may be called concurrently with Wait, and the supervisor
	// guarantees it is called at most once per attempt.
	Stop(w io.Writer)

	// Close releases what the attempt bound outside itself. It does not
	// stop anything; the supervisor calls it after the attempt has
	// finished.
	Close()
}
