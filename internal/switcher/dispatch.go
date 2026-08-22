package switcher

import (
	"fmt"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// Verifier dispatch.
//
// Whether a credential write means the account CHANGED is a claim about
// a runtime's auth-loading semantics, and each provider answers it with
// its own verifier. This file is the mapping, and the only thing that
// matters about it is that it fails closed.
//
// # Why a default would be the worst possible bug
//
// Suppose an unregistered provider silently got Claude's verifier. The
// transaction writes both credential surfaces; both succeed. The Claude
// verifier re-reads DISK — and disk is correct, because cux just wrote
// it — so all three of its checks pass and it returns SwapApplied.
//
// The contract floor in switchToWith does not catch this. It refuses a
// verifier that claims application on no evidence, and one that vouches
// while reporting its own mechanism failed. Neither describes what has
// happened here: this is correct logic applied to the wrong runtime, and
// it produces perfectly well-formed evidence.
//
// So the rollback is skipped, ActiveSlot moves, and SwitchTo returns
// nil. Applied() is true, so a history entry is written and `cux list`
// and `cux status` both name the new account. In the hook path it is
// worse still: writing nothing to stdout APPROVES the prompt, so the
// user's next request is dispatched on the account cux just told them it
// left. And a runtime that caches auth at construction never re-reads,
// so every request continues to go to the exhausted account.
//
// Nothing then contradicts it. Usage polling fetches per stored token,
// so the usage cache stays CORRECT while the active-account record is
// wrong — which means cux's own threshold logic sees a healthy target
// and keeps re-picking it. The loop is self-reinforcing and its
// detection latency is unbounded.
//
// That is why an unknown provider is an error here rather than a
// fallback, and why selection happens before the transaction writes
// anything.
//
// # Two limits this seam does NOT cover
//
// First: in production today the error branch is unreachable, because
// store.Account.Ref() returns provider.Claude unconditionally. It has
// to — store.Account has no provider field and cannot gain one while
// state.json is rewritten wholesale from a shadow struct, so an older
// build would erase it. That makes Ref the single point where a
// non-Claude account would silently acquire Claude's semantics, and it
// is one call below this file rather than in it. Anyone giving
// store.Account a provider must wire Ref in the same change; wiring the
// field without the accessor produces exactly the catastrophe described
// above, and reaches it without touching this file.
//
// Second: this chooses a verifier for the swap TARGET. It does not
// decide whether the transaction is applicable at all, and the
// transaction body is Claude-specific end to end — it reads Claude's
// live credential store, backs up the OUTGOING account through Claude's
// paths, and writes Claude's surfaces. In a mixed pool, switching to a
// Claude target while a non-Claude account is live would leave that
// account's credentials un-backed-up and overwrite surfaces that are not
// its own. Verification is guarded here; applicability is a Phase 5
// problem and is not.

// VerifierFor returns the swap verifier for a provider.
//
// An unregistered provider is an error. There is deliberately no default
// case that returns a verifier, and no registry a provider could add
// itself to at init time — a provider must be named here, which means a
// human decided its swap semantics.
func VerifierFor(id provider.ID) (ApplicationVerifier, error) {
	switch id {
	case provider.Claude:
		return claudeVerifierFor(), nil
	case provider.Codex:
		// Named separately from the unknown case so the error says what
		// is actually true: Codex is a provider cux knows about and has
		// no swap semantics for. Codex caches auth at construction and
		// rejects an on-disk credential naming a different account, so
		// its verifier can never be Claude's — it would have to answer
		// SwapNeedsRestart where Claude answers SwapApplied, on
		// identical evidence.
		return nil, fmt.Errorf("switcher: no swap verifier for provider %q yet; "+
			"a runtime that caches credentials cannot use Claude's", id)
	default:
		return nil, fmt.Errorf("switcher: no swap verifier for provider %q", id)
	}
}

// verifierSelector chooses a verifier once the swap target is known.
//
// A function rather than a value because the choice depends on the
// target, and the target is only resolved inside the transaction, under
// the lock. Passing a verifier in would mean choosing before knowing
// which account is being switched to — which is how a default gets
// introduced.
type verifierSelector func(store.Account) (ApplicationVerifier, error)

// verifierForAccount is the production selector.
//
// Note what this depends on: store.Account.Ref() supplies the provider,
// and today it always answers Claude. See the second limit in this
// file's header — this call is where a mis-wired provider field would
// become a wrong verifier.
func verifierForAccount(a store.Account) (ApplicationVerifier, error) {
	return VerifierFor(a.Ref().Provider)
}

// fixedVerifier adapts a single verifier into a selector, for tests that
// stand up a runtime with particular behavior.
func fixedVerifier(v ApplicationVerifier) verifierSelector {
	return func(store.Account) (ApplicationVerifier, error) { return v, nil }
}
