package paths

import (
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
	if err := os.MkdirAll(root, dirMode); err != nil {
		return "", fmt.Errorf("paths: create provider root: %w", err)
	}
	return root, nil
}

// EnsureProviderAccountsDir creates one provider's accounts directory.
func EnsureProviderAccountsDir(id provider.ID) (string, error) {
	dir, err := ProviderAccountsDir(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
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
	lock, err := ProviderLockFile(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(lock), dirMode); err != nil {
		return "", fmt.Errorf("paths: create provider lock dir: %w", err)
	}
	return lock, nil
}

// EnsureProviderAccountLockParent creates the directory one account's
// lock lives in and returns the lock's path.
func EnsureProviderAccountLockParent(id provider.ID, slot int) (string, error) {
	lock, err := ProviderAccountLockFile(id, slot)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(lock), dirMode); err != nil {
		return "", fmt.Errorf("paths: create account lock dir: %w", err)
	}
	return lock, nil
}
