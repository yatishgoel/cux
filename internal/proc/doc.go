// Package proc starts and stops the agent process, and cleans up what it
// leaves behind.
//
// It sits below the supervisor and knows nothing about which agent it is
// running: Start is handed a binary and an argv, and Descendants and
// ReapStrays walk the process tree by pid. Which binary, which argv, and
// when to stop are the provider adapter's business.
//
// Its only internal dependency is ptyhost, and it must stay that way —
// the adapter that owns the launch semantics needs these primitives, so
// any import of a package above proc would close a cycle through it.
package proc
