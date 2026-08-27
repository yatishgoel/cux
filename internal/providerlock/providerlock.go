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
	"errors"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// ErrClaudeUsesTheGlobalLock refuses a Claude provider lock.
//
// Not a style rule — a correctness one, and enforced here rather than
// asserted by a test that scans for call sites.
//
// Splitting a LIVE lock changes a path, and two cux versions taking
// different lock files no longer exclude each other: an older build
// keeps taking .lock while a newer one takes providers/claude/.lock,
// and both write state.json believing they hold it. Claude has released
// builds in the field, so its exclusion cannot move until a migration
// keeps .lock as one of the locks taken. Codex has no legacy and no
// released build knows its namespace exists, so it may take its own.
//
// The first version of this rule WAS a test that scanned production
// code for the literal string "provider.Claude" beside a lock call. It
// took about a minute to defeat — an aliased constant walks past it, and
// so does a loop over a slice of providers. paths/provider.go already
// says it: code that CLAIMS to be a guard and is not is worse than no
// code, because the next person reads it and believes the case is
// handled. So the guard is the refusal below, which cannot be aliased
// around, and the test asserts the refusal.
var ErrClaudeUsesTheGlobalLock = errors.New(
	"providerlock: Claude uses cux's global lock; a provider lock for it would " +
		"stop excluding older cux builds, which still take the global one")

// Timeout is how long an acquisition waits before giving up.
//
// Matches the rest of cux. A var so a test can shorten it: proving that
// a second acquirer BLOCKS means waiting for a timeout, and ten seconds
// per case is a suite nobody runs.
var Timeout = 10 * time.Second

// Provider takes the lock guarding one provider's resources.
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
	lk, err := lockfile.Acquire(path, Timeout)
	if err != nil {
		return nil, fmt.Errorf("providerlock: acquire %s lock: %w", id, err)
	}
	return lk, nil
}

// Account takes the lock for one account under one provider.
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
	lk, err := lockfile.Acquire(path, Timeout)
	if err != nil {
		return nil, fmt.Errorf("providerlock: acquire %s slot %d lock: %w", id, slot, err)
	}
	return lk, nil
}
