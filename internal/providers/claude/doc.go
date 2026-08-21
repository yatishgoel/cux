// Package claude is the Claude Code adapter: the one place that knows
// how Claude is launched, stopped, and named.
//
// It implements seams defined at their consumers — the interfaces live
// with the code that calls them, and this package satisfies them
// structurally. That direction is the whole point: nothing here imports
// an orchestrator, so a supervisor can construct an adapter without the
// adapter depending on the supervisor. ARCH-003 keeps it that way.
//
// What belongs here is what is true about Claude. What does not belong
// here is cux's own protocol — CUX_WRAPPED and CUX_WRAPPER_PID are read
// by cux's hooks, cux's /switch, and cux's re-entry guard, and a second
// provider must not have to reimplement them to make cux work.
package claude
