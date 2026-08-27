// Package providerlock serialises cux's operations on one provider's
// stored account state.
//
// # What these locks can and cannot do
//
// They exclude cooperating cux processes. That is the whole claim.
//
// They do NOT enforce "one writer per refresh token". That invariant
// matters more here than anywhere else in cux — Codex's refresh tokens
// rotate and are single-use, so a stored copy dies the moment another
// holder refreshes, and the loser is permanently logged out — but the
// other writer is the PROVIDER'S OWN PROCESS, which knows nothing about
// a flock under cux's root. paths.ProviderAccountLockFile already says
// this; it is repeated here because this is where somebody reaches for
// a lock believing it solves the problem.
//
// What ownership of a refresh lifecycle actually requires is an
// operational rule — one managed home, one owner — enforced by never
// giving two slots the same credential, not by locking.
//
// # Why per provider, and per account
//
// monitor.refreshAll holds cux's single global lock across its whole
// HTTP fan-out. Putting a second provider's sweep on that lock would
// make Claude swaps time out, because every other acquirer waits with a
// ten-second timeout and the margin is already zero. Hence a lock per
// provider — and per account under it, so two cux processes working on
// different accounts do not serialise on one provider-wide lock.
package providerlock

import (
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// ErrClaudeUsesTheGlobalLock refuses a Claude provider lock.
//
// An alias for the error paths returns, so a caller has one name to
// compare against wherever the refusal happens to be enforced.
//
// It is enforced in paths, on the constructors that create the lock's
// parent, not here. Review found the refusal sitting only at this layer
// was bypassable one directory down: production code could call
// paths.EnsureProviderLockParent(claudeAlias) and hand the result to
// lockfile.Acquire, taking a real exclusive flock with nothing
// objecting. The check below is kept as the near guard, so a caller of
// this package gets the error without a directory being created first.
//
// The rule itself: splitting a LIVE lock changes a path, and two cux
// versions taking different lock files stop excluding each other — an
// older build keeps taking .lock while a newer one takes
// providers/claude/.lock, and both write state.json believing they hold
// it. Claude has released builds in the field; Codex has none.
//
// The first version of this rule was a TEST that scanned production code
// for the literal "provider.Claude" beside a lock call. It took about a
// minute to defeat: an aliased constant walks past it, and so does a
// loop over a slice of providers. paths/provider.go already says why
// that matters — code that claims to be a guard and is not is worse
// than no code.
var ErrClaudeUsesTheGlobalLock = paths.ErrClaudeUsesTheGlobalLock

// timeout is how long an acquisition waits before giving up.
//
// Matches the rest of cux. A var rather than a const so the package's
// own tests can shorten it — proving a second acquirer BLOCKS means
// waiting one out, and ten seconds per case is a suite nobody runs.
//
// UNEXPORTED, unlike the first version. An exported mutable timeout is
// the only one of its kind in the repo, and setting it to zero or
// negative turns every acquisition into a single non-blocking try that
// fails immediately — a caller could disable cux's mutual exclusion from
// outside the package without touching a lock.
var timeout = 10 * time.Second

// # Holding both locks
//
// The provider lock and an account lock under it are simultaneously
// holdable, and the order is PROVIDER FIRST, then account. Nothing
// enforces that; it is stated because two nestable locks with no stated
// order is how a deadlock gets written.
//
// Acquire is NOT re-entrant. A second acquisition of a lock this process
// already holds does not succeed — it burns the whole timeout and then
// reports "someone else holds it", which is a self-deadlock wearing
// somebody else's name. paths.go makes the same argument about the
// history lock and chose a design that makes the case impossible; this
// pair cannot, so it is documented instead.

// Provider takes the lock guarding one provider's resources.
//
// Returns ErrClaudeUsesTheGlobalLock for Claude, which uses cux's global
// lock instead — a generic dispatch over providers therefore fails
// closed here rather than silently splitting Claude's exclusion.
//
// The directory is created first. lockfile.Acquire opens with O_CREATE,
// which still fails when the parent is absent — and that ENOENT reads as
// "the lock is held" rather than "the tree does not exist yet", which is
// the confusing failure #58 was filed about.
//
// Created on every acquisition rather than once at startup, because a
// user who clears ~/.cux between two cux invocations has not done
// anything unusual.
func Provider(id provider.ID) (*lockfile.Lock, error) {
	if id == provider.Claude {
		return nil, ErrClaudeUsesTheGlobalLock
	}
	path, err := paths.EnsureProviderLockParent(id)
	if err != nil {
		return nil, err
	}
	lk, err := lockfile.Acquire(path, timeout)
	if err != nil {
		return nil, fmt.Errorf("providerlock: acquire %s lock: %w", id, err)
	}
	return lk, nil
}

// Account takes the lock for one account under one provider.
//
// Returns ErrClaudeUsesTheGlobalLock for Claude, for the reason on
// Provider.
//
// The slot is cux's own allocation index, recycled when an account is
// removed — so this is a lock on a SLOT, not on an identity. Correct for
// mutual exclusion, wrong for anything reasoning about an account over
// time; provider.AccountRef.Key exists for that.
func Account(id provider.ID, slot int) (*lockfile.Lock, error) {
	if id == provider.Claude {
		return nil, ErrClaudeUsesTheGlobalLock
	}
	path, err := paths.EnsureProviderAccountLockParent(id, slot)
	if err != nil {
		return nil, err
	}
	lk, err := lockfile.Acquire(path, timeout)
	if err != nil {
		return nil, fmt.Errorf("providerlock: acquire %s slot %d lock: %w", id, slot, err)
	}
	return lk, nil
}
