package paths

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/inulute/cux/internal/provider"
)

// Provider-scoped paths.
//
// Everything here is NEW namespace. No existing file moves, and no
// existing path function changes — Claude's accounts stay under
// accounts/ and the global lock stays at .lock. These construct where a
// second provider's resources WOULD live, so that the shape can be
// decided and tested before anything depends on it.
//
//	$BACKUP_ROOT/
//	├── accounts/                 Claude's, today. Unchanged.
//	├── .lock                     the global lock. Unchanged.
//	├── .history.lock             unchanged.
//	└── providers/                new, and empty
//	    ├── claude/
//	    │   ├── .lock
//	    │   └── accounts/
//	    └── codex/
//	        ├── .lock
//	        └── accounts/
//
// # Why a separate lock per provider is the point
//
// monitor.refreshAll holds the single global lock across its entire HTTP
// fan-out: per account, an OAuth refresh POST and a usage GET, each with
// a ten-second client timeout, in parallel, bounded by the slowest
// account — plus unbounded keychain-prompt time on macOS. Every other
// acquirer waits with a ten-second timeout of its own. The margin is
// zero: one degraded account does not make a concurrent swap wait, it
// makes it FAIL.
//
// Adding a second provider's usage sweep to that lock would make Claude
// swaps time out. Hence a lock per provider.
//
// # Why nothing switches to them yet
//
// Splitting a lock CHANGES A PATH, and two cux versions taking different
// lock files no longer exclude each other. An older build would keep
// taking .lock while a newer one took providers/claude/.lock, and both
// would write state.json believing they held it. So a live split has to
// keep the existing path as one of the locks taken, which is a
// migration, not a primitive. This file is the primitives.
//
// # What stays global
//
// Not everything divides. state.json holds the slot allocation and the
// project-to-directory map, and a directory is not provider-specific.
// The attach sockets and the session registry are keyed by PID, and a
// PID namespace is machine-global — two providers cannot produce the
// same one. The update cache and the config are cux's own. Those keep
// exactly one location, and the absence of a ProviderStateFile here is
// deliberate rather than an omission.

// providersDirName is the segment under BackupRoot that holds
// per-provider trees. A fixed literal, never derived from input.
const providersDirName = "providers"

// ProvidersRoot is the parent of every provider tree.
func ProvidersRoot() string { return filepath.Join(BackupRoot(), providersDirName) }

// ProviderRoot returns one provider's tree.
//
// Errors on a provider cux does not know. That is not defensive
// programming against a typo — it is the same rule the swap verifier
// dispatch follows, one layer down: a provider cux cannot name is one
// whose isolation requirements nobody has decided, and giving it a
// directory implies otherwise.
func ProviderRoot(id provider.ID) (string, error) {
	if err := checkProviderSegment(id); err != nil {
		return "", err
	}
	return filepath.Join(ProvidersRoot(), string(id)), nil
}

// ProviderLockFile returns the lock guarding one provider's resources.
func ProviderLockFile(id provider.ID) (string, error) {
	root, err := ProviderRoot(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, ".lock"), nil
}

// ProviderAccountsDir returns the accounts root for one provider.
func ProviderAccountsDir(id provider.ID) (string, error) {
	root, err := ProviderRoot(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "accounts"), nil
}

// ProviderAccountDir returns one account's directory under a provider.
//
// The email is sanitised exactly as AccountDir sanitises it, and for the
// same reason: the slot is the real key and the email is there so a
// human can read the directory listing.
func ProviderAccountDir(id provider.ID, slot int, email string) (string, error) {
	dir, err := ProviderAccountsDir(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, formatSlot(slot)+"-"+sanitizeEmail(email)), nil
}

// ProviderAccountLockFile returns the lock guarding one account's
// credential material under one provider.
//
// Finer than a per-provider lock because one provider genuinely needs
// it. Codex's refresh tokens rotate and are single-use: a stored copy
// dies the moment the live process refreshes, so two writers race and
// the loser is permanently logged out. That is a per-ACCOUNT invariant —
// one writer per refresh token — and a provider-wide lock would
// serialise unrelated accounts to enforce it.
//
// Claude has no such requirement; its tokens are re-refreshable. Nothing
// takes this lock today.
func ProviderAccountLockFile(id provider.ID, slot int) (string, error) {
	dir, err := ProviderAccountsDir(id)
	if err != nil {
		return "", err
	}
	if slot <= 0 {
		return "", fmt.Errorf("paths: slot %d is not a valid account slot", slot)
	}
	return filepath.Join(dir, formatSlot(slot)+".lock"), nil
}

// checkProviderSegment rejects any provider that must not become a path
// component.
//
// Known() is the real gate — the set is closed and its members are
// compile-time constants, so no caller-supplied string reaches here. The
// explicit character checks below are therefore unreachable today, and
// deliberately kept: they are what makes this function still correct if
// the provider set ever becomes configurable, and their cost is a few
// comparisons on a path that is not hot.
func checkProviderSegment(id provider.ID) error {
	if !id.Known() {
		if id == provider.Unknown {
			return fmt.Errorf("paths: no provider given")
		}
		return fmt.Errorf("paths: unknown provider %q", string(id))
	}
	s := string(id)
	switch {
	case s == "" || s == "." || s == "..":
		return fmt.Errorf("paths: provider %q is not a usable path segment", s)
	case strings.ContainsAny(s, `/\`):
		return fmt.Errorf("paths: provider %q contains a path separator", s)
	case strings.ContainsRune(s, 0):
		return fmt.Errorf("paths: provider %q contains a NUL", s)
	case filepath.IsAbs(s):
		return fmt.Errorf("paths: provider %q is an absolute path", s)
	}
	return nil
}
