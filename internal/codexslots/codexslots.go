// Package codexslots is what a user does with a managed Codex slot
// after it has been captured: see it, name it, and take it away.
//
// Removal is the whole reason this package is careful. Everything else
// here edits a JSON document; removal deletes a directory, and the
// directory is named by metadata that a user can hand-edit, a sync tool
// can merge and a restored backup can bring back from another machine.
// The threat model in #115 is not a typo — it is a slot record whose
// home is "../../../.codex", or a symlink to it. Deleting through one
// of those logs the user out of native Codex permanently.
//
// So the deletion is guarded twice, deliberately, because the two
// guards fail differently:
//
//   - Before anything is deleted, the recorded home is resolved and
//     interrogated. A symlink, a non-directory, a path that resolves
//     outside the accounts root, or a directory another slot also
//     resolves to is REFUSED — loudly, with nothing removed. This is
//     the guard that gives the user a sentence they can act on.
//
//   - The deletion itself goes through os.Root, opened on the accounts
//     directory. The kernel resolves every component relative to that
//     directory and refuses anything that escapes it. This is the guard
//     that holds when the first one is raced: nothing a check performed
//     a moment ago survives a symlink created since, and a check-then-
//     delete on a path is a TOCTOU by construction.
//
// The second is not a substitute for the first. os.Root will happily
// unlink a symlink inside the root, which would report success while
// leaving the credential it pointed at untouched — correct as an escape
// barrier, wrong as an answer to "remove this slot".
package codexslots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// afterChecks runs between deleteHome's checks and the deletion. It is
// a no-op in production and exists so a test can occupy the race window
// the os.Root backstop is there to survive.
var afterChecks = func() {}

// releaseFn is Session.Release behind a seam.
//
// A release failure after the credential is already deleted is the one
// state ReleaseError exists for, and it is not reachable from a test
// otherwise: the domain lock is held, the directory has just been
// created and tightened, and the write is atomic. Without a seam the
// wrapping is deletable with the suite green, which is exactly the
// unfalsifiable-guard shape the Phase 7 audit recorded twice.
var releaseFn = func(sess *ownership.Session, c ownership.Claim) error {
	return sess.Release(c)
}

// ErrHomeNotOurs means the recorded home is not a directory cux may
// delete. It is deliberately one error for every way that can be true:
// a caller should refuse, not branch.
// ErrSlotChanged means the slot stopped naming the account the caller
// expected between reading it and acting on it.
var ErrSlotChanged = errors.New("codexslots: the slot changed before it could be removed")

var ErrHomeNotOurs = errors.New("codexslots: the recorded home is not a directory cux owns")

// Entry is one slot as `list` sees it.
type Entry struct {
	Slot codexstore.Slot
	// Home is the resolved directory, empty when the record does not
	// name one cux can use.
	Home string
	// Present is whether that directory is actually there. A slot whose
	// home is missing is not corruption — it is what a capture that
	// failed after its store write leaves, and it is removable.
	Present bool
	// Problems are this slot's defects. A slot with problems is still
	// listed; hiding it is how a user ends up hand-editing JSON.
	Problems []error
}

// Healthy reports whether the slot has nothing wrong with it.
func (e Entry) Healthy() bool { return len(e.Problems) == 0 && e.Present }

// List reports every slot, including the broken ones.
//
// It does not take the provider lock. Listing is a read, and a `list`
// that blocks behind a running capture is worse than one that shows a
// slot mid-flight — there is no destructive decision being made here.
func List() ([]Entry, error) {
	s, probs, err := codexstore.Inspect()
	if err != nil {
		return nil, err
	}
	bySlot := map[int][]error{}
	for _, p := range probs {
		bySlot[p.Slot] = append(bySlot[p.Slot], p.Err)
	}
	out := make([]Entry, 0, len(s.Slots))
	for _, sl := range s.Slots {
		e := Entry{Slot: sl, Problems: bySlot[sl.Slot]}
		if home, err := sl.HomePath(); err == nil {
			e.Home = home
			if _, err := os.Lstat(home); err == nil {
				e.Present = true
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// SetAlias names a slot, or clears the name when alias is empty.
//
// Goes through Replace rather than editing in place, so the alias
// collision check runs. Two slots answering to one name is not
// dangerous the way two slots holding one credential is, but it makes
// every later command ambiguous about which credential it means.
func SetAlias(slot int, alias string) error {
	return codexstore.Mutate(func(s *codexstore.Store) error {
		sl, err := s.Get(slot)
		if err != nil {
			return err
		}
		sl.Alias = alias
		return s.Replace(sl)
	})
}

// Remove deletes the slot's managed home and then forgets the slot.
//
// The deletion happens BEFORE the store is written, and that is the
// load-bearing part. A record with no home is a dangling entry the user
// can see and remove again; a home with no record is a live, rotating
// refresh token in cux's own tree that nothing will ever list, verify or
// clean up. Deleting first means a failed save leaves the recoverable
// half. This is capture's rule reached from the other side — capture
// writes its record before exposing the home for the same reason: never
// let a credential exist on disk without a record naming it.
//
// What is NOT load-bearing, and was claimed to be until sabotage said
// otherwise: the order of deleteHome and s.Remove within the closure.
// Repair does not save when change returns an error, so removing the
// record first is an in-memory edit that never reaches disk. The two
// orders are equivalent, and the test pins delete-before-SAVE.
//
// Runs under Repair, not Mutate, because the slot most in need of
// removal is the one that makes the document fail its consistency
// check. A remove that cannot open a broken store is a remove that
// cannot fix anything.
func Remove(slot int, expectAccountID string) (codexstore.Slot, error) {
	var out codexstore.Slot
	var relErr error
	// Domain lock first, then the provider lock inside Repair — the
	// same order codexcapture.Capture uses. The reverse in either one
	// deadlocks a capture in one root against a removal in another.
	err := ownership.WithDomain(func(sess *ownership.Session) error {
		repairErr := codexstore.Repair(func(s *codexstore.Store) error {
			sl, err := s.Get(slot)
			if err != nil {
				return err
			}
			// The caller says which account it believes is in this slot, and
			// that belief is re-checked HERE, under the lock.
			//
			// List is lock-free on purpose, so an interactive confirmation
			// reads the store, shows the user an account, and waits for a
			// keystroke. In that gap another process can remove this slot
			// and a capture can reallocate the number — NextSlot hands back
			// the lowest free one — and the "y" would then destroy an
			// account the user was never shown. Review found it; an empty
			// expectation means the caller genuinely has none.
			if expectAccountID != "" && sl.AccountID != expectAccountID {
				return fmt.Errorf("%w: slot %d now holds a different account than the one you were shown",
					ErrSlotChanged, slot)
			}
			if err := deleteHome(s, sl); err != nil {
				return err
			}
			if _, err := s.Remove(slot); err != nil {
				return err
			}
			out = sl
			return nil
		})
		if repairErr != nil {
			return repairErr
		}
		// --- ReleaseOwnership ------------------------------------------
		// Inside the same held domain lock, after the credential is gone
		// and the record is written. Releasing before either would open
		// a window in which the managed credential is still on disk and
		// another root is free to claim it — two copies of one rotating
		// lifecycle, reached through the removal path instead of the
		// capture one.
		relErr = releaseFn(sess, ownership.ClaimFor(out.Ref(), paths.BackupRoot(), out.Slot))
		return nil
	})
	if err != nil {
		return codexstore.Slot{}, err
	}
	// The release error is returned SEPARATELY, not as the removal's
	// error.
	//
	// Review reproduced the conflation as a lie about a destructive
	// act: a removal that deleted the credential and then failed to
	// release printed only the ownership error and exited 1, so the
	// user was told — twice, since the retry then said "there is no
	// slot 1" — that nothing had happened. A scripted caller checking
	// the exit status concluded the credential was still held. It was
	// gone.
	if relErr != nil {
		return out, ReleaseError{Err: relErr}
	}
	return out, nil
}

// ReleaseError reports that the credential was deleted and the slot
// forgotten, but the ownership claim could not be cleared.
//
// A distinct type so a caller cannot mistake it for a failed removal.
// The claim left behind is recoverable — the staleness rule reclaims a
// claim whose root no longer records the account — but the user should
// be told, because until then another root will still be refused.
type ReleaseError struct{ Err error }

func (e ReleaseError) Error() string {
	return "codexslots: the slot was removed but its ownership claim was not released: " + e.Err.Error()
}
func (e ReleaseError) Unwrap() error { return e.Err }

// Removed reports whether an error from Remove still means the slot and
// its credential are gone.
func Removed(err error) bool {
	if err == nil {
		return true
	}
	var re ReleaseError
	return errors.As(err, &re)
}

// deleteHome removes one slot's directory, or refuses and removes
// nothing.
//
// The accounts directory is opened ONCE, up front, and every step after
// that — the checks and the deletion — goes through that one handle.
//
// That ordering is the fix for a real defect review found. Opening the
// root after the checks meant os.OpenRoot resolved a PATH, following
// symlinks, at the end of the window the checks had already opened:
// replace ~/.cux/providers/codex/accounts with a symlink to ~/.codex in
// that gap and the kernel barrier is enforced perfectly, relative to
// the wrong tree. The reviewer deleted the user's real native
// credential that way. An open directory handle cannot be redirected
// after the fact, so anchoring both halves to it removes the window
// rather than backstopping it.
func deleteHome(s *codexstore.Store, sl codexstore.Slot) error {
	accounts, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		return err
	}
	// HomePath does the lexical work: refuses an absolute path, a path
	// with .. that climbs out, and a home that resolves outside the
	// accounts root. It is the reason "../../../.codex" never reaches
	// the checks below.
	//
	// Wrapped, so every refusal in this function is one class. The
	// package doc promises a caller can refuse rather than branch, and
	// this is the arm that catches the worst records. Returning the bare
	// store error here meant the CLI's loud "nothing was deleted" branch
	// never fired for exactly those.
	home, err := sl.HomePath()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrHomeNotOurs, err)
	}
	rel, err := filepath.Rel(accounts, home)
	if err != nil {
		// Unreachable in practice — home is filepath.Join(accounts, ...)
		// so both are absolute and share a root. Kept because "cannot
		// express this as a path inside the root" is exactly the
		// condition that must not fall through to a delete.
		return fmt.Errorf("%w: slot %d's home is not under the managed root", ErrHomeNotOurs, sl.Slot)
	}

	root, err := os.OpenRoot(accounts)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // no accounts directory, so nothing to delete
		}
		return fmt.Errorf("%w: the managed root cannot be opened: %v", ErrHomeNotOurs, err)
	}
	defer root.Close() //nolint:errcheck

	fi, err := root.Lstat(rel)
	if os.IsNotExist(err) {
		// Nothing to delete. Not an error: this is what a capture that
		// failed after its store write leaves behind, and refusing here
		// would make that state permanent.
		return nil
	}
	if err != nil {
		// Wrapped like the rest. A home containing a NUL byte reached
		// here as a bare error, and the CLI dropped its "nothing was
		// deleted" line for it — nothing was deleted, but the user was
		// not told so.
		return fmt.Errorf("%w: slot %d's home cannot be examined: %v", ErrHomeNotOurs, sl.Slot, err)
	}
	// Lstat, so a symlink is seen as a symlink rather than as whatever
	// it points at.
	//
	// This branch is a MESSAGE, not a second guard, and saying so is the
	// point: IsDir() is false for a symlink's mode, so the check below
	// already refuses every one of these. Sabotage confirmed it — the
	// suite stays green with this removed. It stays because "your home
	// is a symlink" tells a user what to fix and "not a directory" does
	// not, and the test pins the message so it cannot be quietly lost.
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: slot %d's home is a symlink; nothing was deleted", ErrHomeNotOurs, sl.Slot)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: slot %d's home is not a directory; nothing was deleted", ErrHomeNotOurs, sl.Slot)
	}
	// One directory, one owner. Two slots resolving to the same real
	// path means deleting either one destroys the other's credential,
	// and the store can hold that state — a hand edit or a merged sync
	// reaches it, which is why Inspect reports it rather than refusing
	// to load.
	if other, ok := sharesHome(s, sl, accounts, home); ok {
		return fmt.Errorf("%w: slot %d resolves to the same directory as slot %d; nothing was deleted",
			ErrHomeNotOurs, sl.Slot, other)
	}

	// A seam, and the only way to test what the barrier is for. Every
	// check above reads the filesystem and then acts on it; a test needs
	// to get inside that window to show the handle closes it.
	afterChecks()

	// The deletion, through the same handle the checks used. Every
	// component of rel is resolved by the kernel relative to that open
	// directory and anything escaping it is refused there.
	//
	// Be exact about what this buys on its own, because it is less than
	// it looks: Go's RemoveAll unlinks a symlink rather than recursing
	// through it, so for a single-component rel — every home capture
	// creates — plain os.RemoveAll is already safe, and sabotage
	// confirms substituting it changes nothing. It earns its place on a
	// MULTI-component home, where an intermediate component can be
	// replaced with a symlink between the check and the delete.
	if err := root.RemoveAll(rel); err != nil {
		return fmt.Errorf("codexslots: cannot remove slot %d's home: %w", sl.Slot, err)
	}
	return nil
}

// sharesHome reports another slot resolving to the same directory.
//
// Two things here are deliberate, and both were wrong until review.
//
// It compares by INDEX, not slot number. Remove runs under Repair so a
// store holding one slot number twice can be opened at all — and a twin
// with the same number was skipped by the "not me" test every time,
// which is the one case where a shared directory is most likely.
//
// And it FAILS CLOSED. Every error path used to `continue`, meaning a
// record cux could not resolve was treated as proof of no conflict.
// That is backwards for a guard protecting a single-use refresh token:
// a twin naming the same directory by ABSOLUTE path — the natural thing
// a hand-editor writes — was invisible, and its credential was deleted
// with a success message. When another record cannot be resolved, it is
// compared lexically instead of dismissed.
func sharesHome(s *codexstore.Store, sl codexstore.Slot, accounts, home string) (int, bool) {
	self := -1
	for i := range s.Slots {
		if sameRecord(s.Slots[i], sl) {
			self = i
			break
		}
	}
	homeReal, haveReal := realPath(home)

	for i, other := range s.Slots {
		if i == self {
			continue
		}
		got, err := other.HomePath()
		if err != nil {
			// Unresolvable, so ask the only question still available:
			// could this string name the same directory anyway?
			if lexicallySame(accounts, other.Home, home) {
				return other.Slot, true
			}
			continue
		}
		if lexicallySame(accounts, other.Home, home) {
			return other.Slot, true
		}
		if !haveReal {
			continue
		}
		if gotReal, ok := realPath(got); ok && os.SameFile(homeReal, gotReal) {
			return other.Slot, true
		}
	}
	return 0, false
}

// sameRecord identifies the record being removed among records that may
// share its slot number.
func sameRecord(a, b codexstore.Slot) bool {
	return a.Slot == b.Slot && a.AccountID == b.AccountID &&
		a.WorkspaceID == b.WorkspaceID && a.Home == b.Home
}

// realPath resolves a path far enough to compare it with os.SameFile.
func realPath(p string) (os.FileInfo, bool) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, false
	}
	fi, err := os.Stat(resolved)
	if err != nil {
		return nil, false
	}
	return fi, true
}

// lexicallySame asks whether a raw recorded home could name the same
// directory as want, without needing either to exist.
//
// This is what catches the record HomePath refuses. An absolute home is
// compared as written; a relative one is joined to the accounts root the
// way HomePath would have. Case is folded where the platform folds it,
// for the same reason codexstore.samePath does.
func lexicallySame(accounts, raw, want string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	got := raw
	if !filepath.IsAbs(got) {
		got = filepath.Join(accounts, got)
	}
	got, want = filepath.Clean(got), filepath.Clean(want)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(got, want)
	}
	return got == want
}
