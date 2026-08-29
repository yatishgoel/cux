// Package codexcapture copies the Codex login already on this machine
// into an isolated home cux owns.
//
// # The rule everything here serves
//
// The user's native ~/.codex is READ. It is never written, moved,
// chmodded, or removed — not on success, not on failure, and not during
// rollback. A capture that logged the user out of their own Codex to
// give cux a copy would be worse than no capture at all.
//
// # The transitional custody state, stated plainly
//
// After a successful capture the native home and the managed slot hold
// EQUIVALENT credential material. That means two copies of one rotating,
// single-use refresh token exist on the machine.
//
// That is not yet safe concurrent ownership and cux does not pretend it
// is. The slot records RefreshOwned=false, and Phase 7 never launches
// Codex from a managed home — so cux is a holder, not a second writer.
// Establishing real ownership would require spending a refresh token to
// find out who wins, which is precisely the experiment that logs
// somebody out.
package codexcapture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// readIdentity reads a login from a home.
//
// A var so a test can make the destination read DISAGREE with the
// source. Nothing else can: a byte-identical copy always reports the
// same identity, so the comparison that guards against a torn or
// mid-refresh copy is unreachable from a fixture. Review of my own
// sabotage matrix found exactly that — deleting the comparison left the
// suite green.
// stagingPrefix names the directory a capture copies into before the
// credential is live. The leading dot keeps it out of the way of
// anything listing managed homes; reapStaleStaging is what makes sure
// that does not also mean "out of the way forever".
const stagingPrefix = ".capture-"

var readIdentity = codex.AccountIn

// ErrNoNativeLogin means there is nothing on this machine to capture.
var ErrNoNativeLogin = errors.New("codexcapture: no Codex login found to capture")

// ErrIdentityChanged means the copy does not name the account the source
// did.
//
// Its own error because the response is not "try again" — it is "throw
// this away". A destination whose identity differs from the source is
// either a torn copy or something cux does not understand, and
// registering it would file a credential under the wrong account.
var ErrIdentityChanged = errors.New("codexcapture: the copied login does not name the account it came from")

// Options control one capture.
type Options struct {
	// Alias is an optional short name.
	Alias string

	// SourceHome overrides where the native login is read from. Empty
	// means the ambient CODEX_HOME, which is what a user means.
	SourceHome string
}

// Result is what a successful capture produced.
type Result struct {
	Slot codexstore.Slot

	// SourceHome is where the credential was read from, so a caller can
	// tell the user which login was copied.
	SourceHome string
}

// aliasRE keeps an alias to something that is safe as a display name and
// impossible to confuse with a slot number.
var aliasRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`)

// Capture copies the native Codex login into a new managed slot.
//
// The stages, and what each one owes:
//
//	InspectNative      read the source identity through the same parser
//	                   native discovery uses — which already refuses a
//	                   keyring store and an excluded workspace
//	ReserveSlot        under the Codex provider lock, so two captures
//	                   cannot pick one slot number
//	CreateTempHome     a directory cux creates itself, never one it
//	                   found, so no attacker-controlled component is
//	                   followed
//	CopyCredential     auth.json only, O_EXCL, 0600 at creation
//	CheckPermissions   the copy is not readable by anyone else
//	RereadDestination  through the same parser, from the temp home
//	CompareIdentity    account and workspace must match the source
//	ExposeAtomically   rename the temp home into place
//	PersistMetadata    only now, and only if everything above held
//
// Failure at any stage removes what cux created and leaves no record.
func Capture(ctx context.Context, opts Options) (Result, error) {
	if opts.Alias != "" && !aliasRE.MatchString(opts.Alias) {
		return Result{}, fmt.Errorf("codexcapture: %q is not a usable alias: lowercase letters, digits and hyphens, starting with a letter", opts.Alias)
	}

	// --- InspectNative -------------------------------------------------
	srcHome := opts.SourceHome
	if srcHome == "" {
		home, ok := codex.Home()
		if !ok {
			return Result{}, ErrNoNativeLogin
		}
		srcHome = home
	}
	source, err := readIdentity(ctx, srcHome)
	if err != nil {
		if errors.Is(err, codex.ErrNotLoggedIn) || errors.Is(err, codex.ErrNoCodexHome) {
			return Result{}, ErrNoNativeLogin
		}
		return Result{}, err
	}

	// Refuse to capture out of a home cux already manages. Copying a
	// managed slot into a second slot is the duplicate-owner
	// catastrophe with extra steps.
	if err := refuseManagedSource(srcHome); err != nil {
		return Result{}, err
	}

	var out Result
	// Set by the change phase, run by the expose phase after the store
	// has been written. See codexstore.MutateThenExpose for why the
	// rename cannot happen before the save.
	var expose func() error

	// temp and committed live out here, not inside the change phase.
	// A defer registered inside that closure fires when it returns —
	// which is now BEFORE the rename — and would delete the staging
	// directory out from under the expose phase every time.
	var temp string
	committed := false
	defer func() {
		if temp != "" && !committed {
			// Rollback removes only what cux created. The path is one
			// MkdirTemp returned inside the accounts root, so there is
			// nothing here that could reach the native home.
			_ = os.RemoveAll(temp)
		}
	}()

	err = codexstore.MutateThenExpose(func(store *codexstore.Store) error {
		// --- ReserveSlot -----------------------------------------------
		// Inside the provider lock, so two concurrent captures cannot
		// pick the same number or both miss the other's duplicate.
		slotNo := store.NextSlot()
		rel := homeDirName(slotNo, source.Account.Email)

		candidate := codexstore.Slot{
			Slot:        slotNo,
			AccountID:   source.Account.AccountID,
			WorkspaceID: source.Account.WorkspaceID,
			Email:       source.Account.Email,
			Home:        rel,
			Alias:       opts.Alias,
			AddedAt:     time.Now().UTC(),
		}
		// Duplicate and shared-home checks run BEFORE anything is
		// created, so a refused capture leaves nothing behind at all.
		if err := store.WouldAccept(candidate); err != nil {
			return err
		}

		final, err := candidate.HomePath()
		if err != nil {
			return err
		}
		accounts, err := paths.EnsureProviderAccountsDir(provider.Codex)
		if err != nil {
			return err
		}
		if err := refuseExistingDestination(final); err != nil {
			return err
		}

		// --- ReapStaleStaging ------------------------------------------
		// A capture killed between the copy and its rollback leaves a
		// .capture-* directory holding a live credential. It is a
		// dotfile nothing else looks at, so without this it survives
		// forever. Safe to remove unconditionally: every staging
		// directory is created and destroyed inside this lock, so one
		// still present while we hold the lock has no owner.
		reapStaleStaging(accounts)

		// --- CreateTempHome --------------------------------------------
		// A sibling under the accounts root, created by cux with a name
		// cux chose. Never a directory that was already there: a
		// pre-existing one could be a symlink, and populating it would
		// write a credential wherever it pointed.
		temp, err = os.MkdirTemp(accounts, stagingPrefix)
		if err != nil {
			return fmt.Errorf("codexcapture: cannot create a staging home: %w", err)
		}
		if err := os.Chmod(temp, 0o700); err != nil {
			return fmt.Errorf("codexcapture: cannot secure the staging home: %w", err)
		}

		// --- CopyCredential --------------------------------------------
		if err := codex.CopyLoginInto(ctx, srcHome, temp); err != nil {
			return err
		}

		// --- CheckPermissions ------------------------------------------
		if err := credentialIsPrivate(temp); err != nil {
			return err
		}

		// --- RereadDestination + CompareIdentity -----------------------
		copied, err := readIdentity(ctx, temp)
		if err != nil {
			return fmt.Errorf("codexcapture: the copied login could not be read back: %w", err)
		}
		if err := sameIdentity(source, copied); err != nil {
			return err
		}

		// --- PersistMetadata -------------------------------------------
		// Before the home is exposed, not after. Captured and
		// IdentityVerified are asserted because both were just done:
		// the credential is staged and its identity was read back from
		// the copy. AccessTokenUsable is NOT: nothing has tried the
		// token, and claiming it would be a guess about a network the
		// capture never touched. RefreshOwned is NOT: establishing it
		// would mean spending a single-use refresh token to find out
		// who wins, which is the experiment that logs somebody out.
		candidate.Custody = codexstore.Custody{
			Captured:         true,
			IdentityVerified: true,
			VerifiedAt:       time.Now().UTC(),
		}
		if err := store.Add(candidate); err != nil {
			return err
		}

		// --- ExposeAtomically ------------------------------------------
		// Deferred until the store write has succeeded. Rename, so the
		// slot home appears complete or not at all — a half-populated
		// home is one a later phase would launch Codex against.
		//
		// committed is set here rather than inside the closure so the
		// rollback above stays armed for every path that does not reach
		// a successful rename.
		expose = func() error {
			if err := os.Rename(temp, final); err != nil {
				return fmt.Errorf("codexcapture: cannot place the managed home: %w", err)
			}
			committed = true
			return nil
		}
		out = Result{Slot: candidate, SourceHome: srcHome}
		return nil
	}, func() error { return expose() })
	if err != nil {
		return Result{}, err
	}
	return out, nil
}

// sameIdentity refuses a copy that names a different account.
//
// Compared on account and workspace, never on email: email is not
// canonical identity, it is mutable, and two accounts can share one.
func sameIdentity(source, copied codex.Login) error {
	if copied.Account.Provider != provider.Codex {
		return fmt.Errorf("%w: the copy is not a Codex account", ErrIdentityChanged)
	}
	if copied.Account.AccountID != source.Account.AccountID {
		return fmt.Errorf("%w: the account id differs", ErrIdentityChanged)
	}
	if source.Account.WorkspaceID != "" && copied.Account.WorkspaceID != source.Account.WorkspaceID {
		return fmt.Errorf("%w: the workspace differs", ErrIdentityChanged)
	}
	return nil
}

// credentialIsPrivate refuses a copy anyone else could read.
func credentialIsPrivate(home string) error {
	fi, err := os.Stat(filepath.Join(home, "auth.json"))
	if err != nil {
		return fmt.Errorf("codexcapture: the copied login is not there: %w", err)
	}
	// Windows has no Unix permission bits: os.FileInfo reports 0666 for
	// any writable file and 0444 for a read-only one, derived from a
	// single FILE_ATTRIBUTE_READONLY flag. Testing 0o077 there fails
	// EVERY capture, on a platform this repo builds for, while the test
	// that would have caught it skips Windows. Access control there is
	// the ACL the file inherits from cux's own directory tree, which
	// this check cannot see and must not pretend to.
	if runtime.GOOS == "windows" {
		return nil
	}
	if mode := fi.Mode().Perm(); mode&0o077 != 0 {
		return fmt.Errorf("codexcapture: the copied login is mode %o, which others can read", mode)
	}
	return nil
}

// refuseExistingDestination refuses a final path that already exists.
//
// Lstat, not Stat: a dangling symlink is exactly the thing to refuse,
// and Stat would report it as absent and let a rename replace it.
//
// # Defence in depth, and said so
//
// Deleting this check does NOT make a bad capture succeed, and the
// sabotage matrix showed it: a non-empty directory makes os.Rename fail
// with ENOTEMPTY, and a dangling symlink is already refused one layer
// up by Slot.HomePath, whose on-disk containment check cannot resolve
// it. Three layers, and any one of them would do.
//
// It stays because it is the only one that refuses BEFORE a credential
// is copied — the other two fail after cux has already written the
// user's token into a staging directory — and because a rollback is a
// deletion, and the best deletion is the one that was never needed.
// Tested directly, since removing it from the flow is masked.
func refuseExistingDestination(final string) error {
	if _, err := os.Lstat(final); err == nil {
		return fmt.Errorf("codexcapture: %s already exists", filepath.Base(final))
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("codexcapture: cannot inspect the destination: %w", err)
	}
	return nil
}

// refuseManagedSource refuses capturing out of a home cux already owns.
//
// Copying a managed slot into a second slot produces two managed holders
// of one rotating credential — the duplicate-owner catastrophe, reached
// by a route the store's own checks would not see, because the second
// slot's identity check compares against records rather than against
// where the bytes came from.
func refuseManagedSource(srcHome string) error {
	accounts, err := paths.ProviderAccountsDir(provider.Codex)
	if err != nil {
		return err
	}
	realAccounts, err := filepath.EvalSymlinks(accounts)
	if err != nil {
		return nil // the managed root does not exist yet
	}
	realSrc, err := filepath.EvalSymlinks(srcHome)
	if err != nil {
		return nil // the source will fail its own read
	}
	// Absolute before comparing. EvalSymlinks preserves a relative
	// input, and filepath.Rel of an absolute base against a relative
	// target errors — which this used to swallow as "not managed".
	// CODEX_HOME is read verbatim from the environment, so a relative
	// value walked straight past this check. Review of #114 confirmed
	// it; the store's duplicate check caught it one layer down, which is
	// why this was a lost defence rather than a hole.
	if abs, err := filepath.Abs(realSrc); err == nil {
		realSrc = abs
	}
	rel, err := filepath.Rel(realAccounts, realSrc)
	if err != nil {
		return nil
	}
	// Case-folded where the platform folds, for the same reason
	// codexstore.samePath does it: on macOS and Windows a path spelled
	// with different case is the same directory, and comparing the two
	// as bytes reports "not managed" about a home cux is managing.
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if r, err := filepath.Rel(strings.ToLower(realAccounts), strings.ToLower(realSrc)); err == nil {
			rel = r
		}
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("codexcapture: %s is already a cux-managed home; capturing it would make two managed holders of one credential",
			filepath.Base(srcHome))
	}
	return nil
}

// homeDirName builds the per-slot directory name.
//
// The slot number is the real key; the email is there so a directory
// listing is readable by a person. Sanitised hard, because it becomes a
// path component and it came from a JWT claim.
func homeDirName(slot int, email string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '-'
		}
	}, email)
	safe = strings.Trim(safe, "-.")
	if len(safe) > 40 {
		safe = safe[:40]
	}
	if safe == "" {
		safe = "account"
	}
	return fmt.Sprintf("%02d-%s", slot, safe)
}

// reapStaleStaging removes staging directories left by a capture that
// died before its rollback ran.
//
// Every .capture-* directory is created and removed while holding the
// provider lock, so one still on disk while this process holds that
// lock belongs to nobody: its creator is gone. A dead capture's staging
// directory holds a full copy of a live, rotating refresh token under a
// dotfile name that no other code path inspects, so without this it
// stays there for good.
//
// Errors are deliberately not fatal. Failing a capture because an
// unrelated leftover could not be removed would turn a cleanup problem
// into an outage; the reap is best-effort and the capture proceeds.
func reapStaleStaging(accounts string) {
	entries, err := os.ReadDir(accounts)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), stagingPrefix) {
			continue
		}
		// Join, not the entry path: ReadDir names are single components,
		// so this cannot escape the accounts root.
		_ = os.RemoveAll(filepath.Join(accounts, e.Name()))
	}
}
