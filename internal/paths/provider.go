package paths

import (
	"fmt"
	"path/filepath"

	"github.com/yatishgoel/cux/internal/provider"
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

// ProviderAccountLockFile returns the lock excluding concurrent CUX
// operations on one account's stored credentials.
//
// What this can and cannot do, stated precisely, because the obvious
// justification for it is wrong.
//
// It cannot enforce "one writer per refresh token". That invariant
// matters — Codex's refresh tokens rotate and are single-use, so a stored
// copy dies the moment the live process refreshes and the loser of a race
// is permanently logged out — but the other writer is the PROVIDER'S OWN
// PROCESS, which knows nothing about a lock file under cux's root. These
// are advisory flocks; they exclude cooperating processes only.
//
// What it can do is let two cux processes work on different accounts at
// once instead of serialising on one provider-wide lock. That is a real
// but modest benefit, and it is the only claim made here.
//
// Note the key is the SLOT, which is cux's own recycled allocation index
// rather than account identity: remove slot 3 and add a different login,
// and this becomes that login's lock. Harmless for mutual exclusion,
// wrong for anything that wanted to reason about an account over time —
// provider.AccountRef.Key exists for that.
//
// Nothing takes this lock today.
func ProviderAccountLockFile(id provider.ID, slot int) (string, error) {
	root, err := ProviderRoot(id)
	if err != nil {
		return "", err
	}
	if slot <= 0 {
		return "", fmt.Errorf("paths: slot %d is not a valid account slot", slot)
	}
	// A sibling directory rather than a file inside accounts/. Nothing
	// enumerates accounts/ today, but Phase 5's migration is exactly the
	// thing that will have to — and a scanner reading leading digits
	// would take "01.lock" for slot 1. Every other lock in cux is a
	// dotfile in a directory nobody lists; this keeps that property.
	return filepath.Join(root, "locks", formatSlot(slot)+".lock"), nil
}

// checkProviderSegment rejects any provider that must not become a path
// component.
//
// The closed provider set IS the guard, and it is the whole guard. Its
// members are compile-time constants matching [a-z]+, so no
// caller-supplied string can reach a path here.
//
// An earlier version added explicit character checks below this one —
// separators, NUL, "..", filepath.IsAbs — as future-proofing for a
// configurable provider set. They were deleted, because they were
// unreachable AND would not have been sufficient if they weren't:
// filepath.IsAbs("C:") is false on Unix, and nothing there handles
// Windows reserved device names (CON, PRN, AUX, COM1), trailing dots or
// spaces that Windows silently strips, leading dots, or case variants
// that collide on a case-insensitive volume. Unreachable code that
// CLAIMS to be a guard is worse than no code: whoever makes the set
// configurable would read it, believe the segment check is handled, and
// ship a hole.
//
// So: if the provider set ever becomes configurable, a real segment
// validator has to be written, and the list above is what it owes.
func checkProviderSegment(id provider.ID) error {
	if id.Known() {
		return nil
	}
	if id == provider.Unknown {
		return fmt.Errorf("paths: no provider given")
	}
	return fmt.Errorf("paths: unknown provider %q", string(id))
}
