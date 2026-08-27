package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/yatishgoel/cux/internal/provider"
)

// Creating the provider trees, which nothing did until now.
//
// # The bug this closes
//
// lockfile.Acquire opens with O_CREATE, which still fails when the
// PARENT directory is absent. Phase 4 added ProviderRoot, ProviderLockFile,
// ProviderAccountsDir and ProviderAccountLockFile and created none of
// them, so the first consumer to take a provider lock would have got
// ENOENT — and ENOENT out of Acquire reads as "the lock is held", not as
// "the directory is missing". A confusing failure at exactly the moment
// somebody is adding a second provider.
//
// internal/history already learned this and carries a comment about it;
// monitor does the same. This is that lesson applied to the namespace
// Phase 4 built. See #58.
//
// # Why the mode is 0700 everywhere
//
// These directories will hold copied credential material. The rest of
// cux's tree is 0700 and this is not the place to be the exception. On
// Windows the mode is advisory and the ACL inherited from the parent is
// what applies; that is the same trade the existing tree makes.

// dirMode is the mode every cux-owned directory is created with.
const dirMode os.FileMode = 0o700

// ErrClaudeUsesTheGlobalLock refuses a Claude provider lock.
//
// It lives HERE, on the constructors that create the lock's parent,
// rather than only in providerlock — because review showed the higher
// refusal was bypassable one layer down: production code could call
// EnsureProviderLockParent(claudeAlias) and hand the result straight to
// lockfile.Acquire, taking a real exclusive flock on Claude's provider
// lock with nothing objecting.
//
// Splitting a LIVE lock changes a path, and two cux versions taking
// different lock files stop excluding each other: an older build keeps
// taking .lock while a newer one takes providers/claude/.lock, and both
// write state.json believing they hold it. Claude has released builds in
// the field. Codex has none, and no released build knows its namespace
// exists, so it may take its own.
//
// The pure constructors — ProviderLockFile, ProviderAccountLockFile —
// stay permissive on purpose. They compute a path and create nothing,
// and path-comparison tests depend on being able to name Claude's.
// Refusing at the point where a directory appears is the narrowest
// place that closes the hole.
var ErrClaudeUsesTheGlobalLock = errors.New(
	"paths: Claude uses cux's global lock; a provider lock for it would " +
		"stop excluding older cux builds, which still take the global one")

// EnsureProviderRoot creates one provider's tree and returns its root.
//
// Idempotent, and safe to call before every lock acquisition — which is
// what callers should do, rather than creating once at startup and
// trusting the directory to still be there. A user who clears
// ~/.cux between two operations is not doing anything unusual.
func EnsureProviderRoot(id provider.ID) (string, error) {
	root, err := ProviderRoot(id)
	if err != nil {
		return "", err
	}
	if err := ensureDir(root); err != nil {
		return "", fmt.Errorf("paths: create provider root: %w", err)
	}
	// The accounts directory comes with the root. Review found it was
	// created on no reachable path — so whoever wrote Phase 7's account
	// store would have hit the same ENOENT this file exists to prevent,
	// one directory over, from a PR whose subject line is "create the
	// provider trees".
	accounts, err := ProviderAccountsDir(id)
	if err != nil {
		return "", err
	}
	if err := ensureDir(accounts); err != nil {
		return "", fmt.Errorf("paths: create provider accounts dir: %w", err)
	}
	return root, nil
}

// EnsureProviderAccountsDir creates one provider's accounts directory.
func EnsureProviderAccountsDir(id provider.ID) (string, error) {
	dir, err := ProviderAccountsDir(id)
	if err != nil {
		return "", err
	}
	if err := ensureDir(dir); err != nil {
		return "", fmt.Errorf("paths: create provider accounts dir: %w", err)
	}
	return dir, nil
}

// EnsureProviderLockParent creates the directory a provider's lock lives
// in and returns the lock's path.
//
// Named for what it does rather than for the lock, because it creates a
// directory and no lock file: Acquire owns that, and a helper that
// created the file itself would leave a stale one behind on a failed
// acquisition.
func EnsureProviderLockParent(id provider.ID) (string, error) {
	if id == provider.Claude {
		return "", ErrClaudeUsesTheGlobalLock
	}
	lock, err := ProviderLockFile(id)
	if err != nil {
		return "", err
	}
	if _, err := EnsureProviderRoot(id); err != nil {
		return "", err
	}
	if err := ensureDir(filepath.Dir(lock)); err != nil {
		return "", fmt.Errorf("paths: create provider lock dir: %w", err)
	}
	return lock, nil
}

// EnsureProviderAccountLockParent creates the directory one account's
// lock lives in and returns the lock's path.
func EnsureProviderAccountLockParent(id provider.ID, slot int) (string, error) {
	if id == provider.Claude {
		return "", ErrClaudeUsesTheGlobalLock
	}
	lock, err := ProviderAccountLockFile(id, slot)
	if err != nil {
		return "", err
	}
	if _, err := EnsureProviderRoot(id); err != nil {
		return "", err
	}
	if err := ensureDir(filepath.Dir(lock)); err != nil {
		return "", fmt.Errorf("paths: create account lock dir: %w", err)
	}
	return lock, nil
}

// ensureDir creates a directory and tightens it if it was already there
// with a looser mode.
//
// MkdirAll does not repair an existing component, and review proved the
// consequence: pre-create providers/ and providers/codex/ at 0755, take
// an account lock, and the tree this file calls "credential material"
// stays group- and world-readable. Every other MkdirAll in cux has the
// same property; this is the tree where it matters most, so this is
// where it stops.
//
// The chmod is best-effort on the leaf only. Walking upward to repair
// every ancestor would mean cux deciding the mode of directories it did
// not create, which is a different and worse kind of surprise.
func ensureDir(path string) error {
	if err := os.MkdirAll(path, dirMode); err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return os.Chmod(path, dirMode)
	}
	return nil
}
