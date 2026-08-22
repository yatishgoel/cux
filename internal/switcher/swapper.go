package switcher

import (
	"errors"
	"sync"

	"github.com/inulute/cux/internal/store"
)

// Swapper is the credential half of a swap: the surfaces themselves.
//
// Defined here, at the consumer, and satisfied structurally so the
// adapter never imports this package.
//
// # What is behind it, and what is not
//
// Behind it: reading the target's stored credentials and identity,
// refreshing the outgoing account's backups, and writing both live
// surfaces — every file, keychain item and JSON block that is one
// provider's idea of a login.
//
// Not behind it, and deliberately:
//
//   - The lock. The transaction holds cux's global lock across all of
//     this and calls the UNLOCKED store.Load. An adapter reaching for
//     store.Mutate — the "correct" locked read-modify-write — deadlocks
//     against the transaction's own lock, because lockfile.Acquire opens
//     a fresh descriptor per call. The seam does not hand out a way to
//     make that mistake.
//   - Verification. Whether a write means the account CHANGED is
//     ApplicationVerifier's answer, chosen by VerifierFor before
//     anything is staged. That seam already exists and already fails
//     closed; moving it would be motion rather than progress.
//   - The contract floor, ActiveSlot, and LastUsed. A verifier may
//     choose which evidence justifies applying; it may not claim
//     application on none, and it may not move cux's record of which
//     account is live. Those stay in the transaction.
//   - Exclusivity. monitor.syncLiveIfActive rewrites live credentials
//     with no verifier and no ActiveSlot move. A seam claiming sole
//     ownership of live writes would be stating something false.
type Swapper interface {
	// Attempt stages the target, refreshes the outgoing account's
	// backups, and writes the live surfaces.
	//
	// It writes; it does not decide. A nil error means both surfaces now
	// name the target on disk — not that the running agent has noticed,
	// which is exactly the distinction the verified-swap contract exists
	// to keep.
	//
	// state is the already-loaded, already-locked state. The adapter may
	// read it and must not save it.
	//
	// Five results rather than one struct, and that is the import graph
	// speaking rather than taste. A result type would have to be named
	// by both sides; it carries a store.Account so it cannot live in
	// provider, which imports nothing internal; and it cannot live here,
	// because an adapter naming it would import an orchestrator. Plain
	// types are what cross that boundary without inventing a package to
	// hold one struct.
	Attempt(state *store.State, target store.Account) (
		// current is the managed account that was live before the write,
		// zero if the live login was not one cux manages.
		current store.Account,

		// wrote is the exact credential blob written live, so the
		// verifier compares what is live against what was intended
		// rather than against the backup it came from.
		wrote string,

		// touched reports whether the attempt got as far as writing live
		// state.
		//
		// It exists because a failure that never reached the live
		// surfaces names no accounts in its result, and one that did
		// names both — which is how a caller tells "nothing was
		// disturbed" from "we were mid-write". Preserved rather than
		// simplified: the distinction predates the seam and is what a
		// user reading a failed switch sees.
		touched bool,

		// undo restores both live surfaces to what they were, reporting
		// whether each came back.
		//
		// Both, or the caller must say so: restoring one and not the
		// other leaves the identity file naming one account while the
		// credential store holds another, which manufactures the very
		// divergence the verifier's third check exists to detect.
		undo func() (credsRestored, oauthRestored bool),

		err error,
	)
}

// The installed swapper.
//
// Package state for the same reason the usage source is: SwitchTo is
// called from six sites across four packages, and the provider does not
// change during a process's life. Unset is an error, never a default —
// a transaction that fell back to Claude's credential mechanics for
// another provider would overwrite a login that is not its own.
var (
	swapperMu sync.RWMutex
	swapper   Swapper
)

// SetSwapper installs the swapper the transaction writes through. Call
// once, at process start.
func SetSwapper(s Swapper) {
	swapperMu.Lock()
	defer swapperMu.Unlock()
	swapper = s
}

var errNoSwapper = errors.New("switcher: no credential swapper installed for this provider")

func installedSwapper() (Swapper, error) {
	swapperMu.RLock()
	defer swapperMu.RUnlock()
	if swapper == nil {
		return nil, errNoSwapper
	}
	return swapper, nil
}
