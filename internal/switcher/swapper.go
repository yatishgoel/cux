package switcher

import (
	"errors"
	"sync"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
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
//
//   - Verification. Whether a write means the account CHANGED is
//     ApplicationVerifier's answer, chosen by VerifierFor before
//     anything is staged. That seam already exists and already fails
//     closed.
//
//     It could not move here even if it should: VerifyApplied returns
//     SwapResult, a type named by this package, so an adapter
//     implementing it would import an orchestrator — the exact cycle
//     ARCH-003 names. That is why this interface goes to the length of
//     five bare returns rather than a shared struct, and it is why the
//     verifier sits on the other side of the same question. The unlock
//     is moving SwapOutcome, VerificationLevel and SwapResult somewhere
//     both sides can name; SwapResult carries a store.Account, so it
//     cannot simply be provider. Tracked as #80.
//
//   - cux add and cux remove. AddCurrent reads Claude's live
//     credentials and identity block and writes Claude's backups;
//     Remove deletes them. Neither goes through any dispatch, so a
//     second provider reaches Claude's surfaces through them today.
//     Scoping this slice to the swap is deliberate — the swap is the
//     write that can sign a user out, and it now fails closed — but
//     leaving them unmentioned would make the list above read as a
//     completeness claim it has not earned.
//
//   - The contract floor, ActiveSlot, and LastUsed. A verifier may
//     choose which evidence justifies applying; it may not claim
//     application on none, and it may not move cux's record of which
//     account is live. Those stay in the transaction.
//
//   - Exclusivity. monitor.syncLiveIfActive rewrites live credentials
//     with no verifier and no ActiveSlot move. A seam claiming sole
//     ownership of live writes would be stating something false.
type Swapper interface {
	// Provider is who this swapper writes for.
	//
	// The transaction asserts it against the target's own provider
	// before writing anything. Without that, two independently chosen
	// halves get composed with nothing checking they agree: the verifier
	// is selected per account from target.Ref(), the swapper is
	// process-global, and a mismatch means one provider's credential
	// mechanics running against another's login — which is the
	// applicability hole VerifierFor's doc says it does not cover.
	Provider() provider.ID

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
	// Asked, not enforced, and worth being plain about which failures
	// that leaves open. store.State.Save is exported and takes no lock,
	// so an adapter calling it would succeed — committing an ActiveSlot
	// the transaction reserves for itself. The pointer is mutable, so an
	// in-place edit of state.Accounts is persisted by the transaction's
	// own Save whether the adapter meant it or not. What an adapter
	// actually needs is three read methods; narrowing this to them is
	// the fix, and it is #80.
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

		// undo restores the live state to what it was, reporting whether
		// it came back whole.
		//
		// One bool, for however many surfaces the provider has. An
		// earlier version returned two — credentials and identity —
		// which put Claude's anatomy in a provider-neutral type: a
		// provider with one surface would have to fake a second, and one
		// with three would have nowhere to report the third failure.
		//
		// Whole, or false. Restoring some surfaces and not others leaves
		// one naming an account another does not, which manufactures the
		// very divergence the verifier's third check exists to detect —
		// so a partial restore is a failure, not a partial success.
		undo func() (restored bool),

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
