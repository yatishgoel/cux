// Package proc starts the agent process and cleans up what it leaves
// behind.
//
// It sits below the supervisor. Start is handed a binary and an argv and
// does not care whose they are; Descendants and ReapStrays walk the
// process tree by pid. Which binary, which argv, and when to stop are
// the provider adapter's business — the graceful-stop ladder that drives
// Child.Signal and Child.Kill still lives in the supervisor and moves to
// the adapter in #61.
//
// One thing here is not provider-neutral: ReapStrays tells the user the
// strays were left behind by "the previous claude". That text predates
// this package and is user-facing, so it was reproduced verbatim rather
// than reworded. See PROC-002.
//
// Descendants and ReapStrays are for an adapter that forked the tree it
// is reaping. They take a pid and kill everything under it, with no way
// to express "only what I started" — so a runtime that attaches to a
// process it did not create (a shared server, say) must not reach for
// them: it would kill every other client on the machine. That they are
// right here and obvious to copy is the hazard.
//
// Its only internal dependency is ptyhost, and ARCH-004 keeps it that
// way. Not because any other import would cycle today — most would
// compile — but because wrapper imports proc, the Claude adapter will
// too, and a package two other layers depend on should not acquire
// dependencies by accident.
package proc
