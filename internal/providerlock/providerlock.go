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
