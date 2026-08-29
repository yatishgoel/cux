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

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// afterChecks runs between deleteHome's checks and the deletion. It is
// a no-op in production and exists so a test can occupy the race window
// the os.Root backstop is there to survive.
var afterChecks = func() {}

// ErrHomeNotOurs means the recorded home is not a directory cux may
// delete. It is deliberately one error for every way that can be true:
// a caller should refuse, not branch.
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
func Remove(slot int) (codexstore.Slot, error) {
	var out codexstore.Slot
	err := codexstore.Repair(func(s *codexstore.Store) error {
		sl, err := s.Get(slot)
		if err != nil {
			return err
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
	if err != nil {
		return codexstore.Slot{}, err
	}
	return out, nil
}

// deleteHome removes one slot's directory, or refuses and removes
// nothing.
func deleteHome(s *codexstore.Store, sl codexstore.Slot) error {
	accounts, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		return err
	}
	// HomePath does the lexical work: refuses an absolute path, a path
	// with .. that climbs out, and a home that resolves outside the
	// accounts root. It is the reason "../../../.codex" never reaches
	// the checks below.
	home, err := sl.HomePath()
	if err != nil {
		// Wrapped, so every refusal in this function is one class. The
		// package doc promises a caller can refuse rather than branch,
		// and this is the arm that catches the worst records — an
		// absolute path to ~/.codex, a "../../.." that climbs out, a
		// symlink resolving outside the root. Returning the bare store
		// error here meant the CLI's loud "nothing was deleted" branch
		// never fired for exactly those.
		return fmt.Errorf("%w: %v", ErrHomeNotOurs, err)
	}

	fi, err := os.Lstat(home)
	if os.IsNotExist(err) {
		// Nothing to delete. Not an error: this is what a capture that
		// failed after its store write leaves behind, and refusing here
		// would make that state permanent.
		return nil
	}
	if err != nil {
		return fmt.Errorf("codexslots: cannot examine the managed home: %w", err)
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
	if other, ok := sharesHome(s, sl); ok {
		return fmt.Errorf("%w: slot %d resolves to the same directory as slot %d; nothing was deleted",
			ErrHomeNotOurs, sl.Slot, other)
	}

	rel, err := filepath.Rel(accounts, home)
	if err != nil {
		return fmt.Errorf("%w: slot %d's home is not under the managed root", ErrHomeNotOurs, sl.Slot)
	}

	// A seam, and the only way to test what the backstop is for.
	//
	// Every check above reads the filesystem and then acts on it, which
	// is a TOCTOU by construction: a symlink planted in the gap makes
	// all of them describe a directory that is no longer there. That
	// gap is real but unreachable from a test that cannot get inside
	// it — so this is where a test gets inside it.
	afterChecks()

	// And the backstop, for the components the checks above cannot
	// speak for.
	//
	// Be exact about what this buys, because it is less than it looks.
	// Go's RemoveAll unlinks a symlink rather than recursing through it,
	// so for a single-component rel — which is every home capture
	// creates — plain os.RemoveAll is already safe, and sabotage
	// confirms swapping this for it changes nothing.
	//
	// It earns its place on a MULTI-component home. Slot.Home may be
	// "sub/dir": HomePath validates the whole path, but between that
	// check and this line an intermediate component can be replaced with
	// a symlink pointing anywhere, and plain RemoveAll would follow it
	// out of the tree. os.Root resolves every component relative to the
	// opened directory and refuses what escapes, which is a guarantee
	// from the kernel rather than one from a check that already ran.
	root, err := os.OpenRoot(accounts)
	if err != nil {
		return fmt.Errorf("codexslots: cannot open the managed root: %w", err)
	}
	defer root.Close() //nolint:errcheck

	if err := root.RemoveAll(rel); err != nil {
		return fmt.Errorf("codexslots: cannot remove slot %d's home: %w", sl.Slot, err)
	}
	return nil
}

// sharesHome reports another slot resolving to the same directory.
//
// codexstore refuses to CREATE this state, and Check refuses to load
// one that has it — but Remove runs under Repair precisely so it can
// open such a store, so it has to ask again here rather than assume the
// load already refused.
func sharesHome(s *codexstore.Store, sl codexstore.Slot) (int, bool) {
	want, err := sl.HomePath()
	if err != nil {
		return 0, false
	}
	wantReal, err := filepath.EvalSymlinks(want)
	if err != nil {
		return 0, false
	}
	for _, other := range s.Slots {
		if other.Slot == sl.Slot {
			continue
		}
		got, err := other.HomePath()
		if err != nil {
			continue
		}
		gotReal, err := filepath.EvalSymlinks(got)
		if err != nil {
			continue
		}
		if fa, err := os.Stat(wantReal); err == nil {
			if fb, err := os.Stat(gotReal); err == nil && os.SameFile(fa, fb) {
				return other.Slot, true
			}
		}
	}
	return 0, false
}
