package wrapper

import (
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Sessions is how the supervisor names, finds, and continues a
// conversation without knowing how the provider spells any of it.
//
// Defined here, at the consumer, and satisfied structurally so the
// adapter never imports the supervisor — the same arrangement as
// Runtime, for the same reason.
//
// # Why refs and not ids
//
// Every method that returns a session returns a provider.SessionRef, not
// a string. A bare id is globally meaningless: a Claude session and a
// Codex thread can both be "abc", and cux keeps state keyed by session
// in the registry and in swap history. The moment two providers are live
// in one workspace, a bare id is a collision waiting to be written to
// disk, and #37 is the issue that inherits it. Refs make the provider
// travel with the id so that mistake is not expressible.
//
// The one place a bare string still enters is Ref, which stamps a
// provider onto an id the hook transport reported. That transport is
// Claude's and is itself untyped; #64 replaces it.
//
// # What is deliberately not here
//
// Whether to resume at all. That reads cux's auto_resume config and the
// turn state the supervisor accumulated, and is policy — see
// resumableSession, which asks this seam only what argv means.
type Sessions interface {
	// Ref stamps this provider onto a session id reported out of band.
	// An empty id yields a zero ref, which every other method refuses.
	Ref(id string) provider.SessionRef

	// NamesSession reports whether argv selects a session to continue,
	// whether or not it names a usable one — a bare `--resume` at the
	// end of argv names nothing and still answers true, because the
	// user's intent was to continue something.
	NamesSession(argv []string) bool

	// NamedSession returns the session argv names, exactly as written,
	// and separately whether that value is usable as an id.
	//
	// Both halves are returned because the supervisor consumes both, and
	// has since before this seam existed: one path takes the value
	// unvalidated, the other rejects anything that looks like a flag.
	// Collapsing them would change behavior pinned by RESUME-004.
	NamedSession(argv []string) (ref provider.SessionRef, usable bool)

	// ResumeArgv rebuilds argv so the next launch continues ref,
	// preserving the user's original flags and dropping whatever they
	// passed to select a session. message, when non-empty, is delivered
	// as the first prompt of the resumed session.
	//
	// It fails rather than guesses when ref belongs to another provider:
	// building a continuation for a session this adapter does not own is
	// how a Codex thread id ends up as a Claude --resume argument.
	//
	// Worth being precise about what that catches today, because the
	// guard reads stronger than it is: every ref the supervisor holds
	// came from this same seam, and Ref stamps its own provider onto
	// whatever id it is given, so no production path can currently
	// produce a foreign ref. The check is a boundary assertion for refs
	// built elsewhere — and for when Ref goes away. The real hazard is
	// upstream of it: Claude's hook transport reports a bare id that Ref
	// labels without evidence. #64 replaces that transport, and until it
	// does, the labelling is the weak link, not this.
	ResumeArgv(argv []string, ref provider.SessionRef, message string) ([]string, error)

	// Discover returns the session the agent most likely just used in
	// cwd, for when nothing reported one. Best-effort by nature: it
	// answers from whatever the provider left on disk.
	Discover(cwd string) (provider.SessionRef, bool)

	// AwaitTranscript blocks until ref's conversation record has settled
	// or timeout elapses, reporting whether it settled. The supervisor
	// calls it before relaunching so a resume does not race the write of
	// the turn it is resuming from.
	AwaitTranscript(cwd string, ref provider.SessionRef, timeout time.Duration) bool
}
