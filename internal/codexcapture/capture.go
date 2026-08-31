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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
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

// afterReserve runs inside the held ownership domain, immediately after
// the reservation and before the credential is copied.
//
// A seam, because the property it exists to test is a WINDOW and a
// window cannot be observed from outside. Review's reproduction of the
// unlocked version was probabilistic — eight processes, a window of
// microseconds, several trials — and a test that only sometimes fails
// is not a test. This lets one capture be held open while another root
// tries to take the same account.
var afterReserve = func() {}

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

	// An ownership reservation made and then abandoned is released on
	// the way out. A stale claim is recoverable — the staleness rule
	// reclaims one whose root no longer records the account — but
	// leaving one behind on a failure cux noticed would make the user
	// wait for that rule to notice something cux already knows.
	var claim ownership.Claim
	reserved := false
	defer func() {
		if reserved && !committed {
			// Runs after WithDomain has returned, so it takes the lock
			// itself. A stale claim is recoverable, but leaving one
			// behind on a failure cux noticed would make the user wait
			// for the staleness rule to find out something cux knew.
			_ = ownership.Release(claim)
		}
	}()

	defer func() {
		if temp != "" && !committed {
			// Rollback removes only what cux created. The path is one
			// MkdirTemp returned inside the accounts root, so there is
			// nothing here that could reach the native home.
			_ = os.RemoveAll(temp)
		}
	}()

	// The domain lock is held across the WHOLE capture, not just the
	// reservation.
	//
	// Staleness is decided by reading the owning root's accounts.json,
	// and that file does not exist until this transaction's store write
	// — while the directory around it already does. So a reservation
	// that was written and unlocked left a window, exactly as long as
	// the copy, in which every other root judged this claim stale and
	// took it. Review reproduced six roots each writing a
	// byte-identical refresh token with one claim in the registry.
	//
	// Lock order is domain THEN provider, here and in codexslots.Remove.
	// The reverse in either one deadlocks a capture against a removal.
	err = ownership.WithDomain(func(sess *ownership.Session) error {
		return codexstore.MutateThenExpose(func(store *codexstore.Store) error {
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

			// --- ReserveOwnership ------------------------------------------
			// The check no single root can make for itself: is another cux
			// installation already managing this credential? (#122.)
			//
			// Before the copy, deliberately. Reserving first means a failure
			// leaves a claim with no credential — recognisable as stale,
			// reclaimable, holding nothing. Copying first would leave a
			// credential with no claim, which is a second writer nobody can
			// see, and is the whole subject of the issue.
			claim = ownership.ClaimFor(candidate.Ref(), paths.BackupRoot(), slotNo)
			if err := sess.Reserve(claim, stillHeld); err != nil {
				return err
			}
			reserved = true
			afterReserve()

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
			// capture never touched.
			//
			// Origin and Authority are the Phase 9 fields, and they say
			// the honest thing rather than the flattering one: this is a
			// COPY, and the machine's native ~/.codex is still the owner
			// of the refresh lifecycle it copies. Codex rotates whichever
			// home refreshes first and writes the new token only there,
			// so a copy that authenticates can sign the user out of their
			// own Codex. That is why this produces a HELD slot and why
			// only `cux codex login --slot` produces an active one.
			candidate.Custody = codexstore.Custody{
				Captured:         true,
				IdentityVerified: true,
				Origin:           codexstore.OriginCopiedNative,
				Authority:        codexstore.AuthorityNativeHome,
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
	})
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

// stillHeld answers whether the root named by a claim still records the
// account, which is what lets a crashed capture's reservation be taken
// over rather than poisoning the account for good.
//
// It lives here rather than in the ownership package because only a
// provider's own store can answer it, and a store that imported
// ownership while ownership imported the store is a cycle.
//
// Reading ANOTHER root's store means reading a file this process does
// not own, so every uncertainty is reported as an error and the caller
// treats an error as "still held". An unreadable root is an owner, not
// an absence: the alternative is that unmounting a volume silently frees
// somebody else's credential.
func stillHeld(c ownership.Claim) (bool, error) {
	// A root that is not there at all is the strongest evidence there
	// is that nobody holds this.
	//
	// DEFENCE IN DEPTH, not a guard, and sabotage says so: ownership's
	// own stale() checks rootExists before it ever calls this, so
	// removing this branch leaves the suite green. It stays because
	// this function's contract is "does that root still hold it", and a
	// caller that asked without the other check in front of it would
	// otherwise be told a deleted root is unreadable.
	//
	// The ordering it mirrors is what review found inverted: an absent
	// root produced an ERROR, stale() turned every error into "still
	// held", and the account could never be captured again by any root
	// — while the refusal message itself invited the user to "remove
	// its slot there", which a reader can reasonably do by deleting the
	// other installation.
	if _, err := os.Lstat(c.Root); err != nil {
		return false, nil
	}

	path := filepath.Join(c.Root, "providers", string(provider.Codex), "accounts.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// The root is there and records nothing. Genuinely free.
		return false, nil
	}
	if err != nil {
		// There and unreadable: a permissions change, an I/O error. An
		// owner cux cannot read is an owner, not an absence.
		return false, fmt.Errorf("codexcapture: the owning root %s cannot be read", c.Root)
	}
	var doc struct {
		Slots []struct {
			AccountID   string `json:"accountId"`
			WorkspaceID string `json:"workspaceId"`
		} `json:"slots"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		// Unparseable is not empty. Refusing to call it free is the
		// fail-closed half of this function.
		return false, fmt.Errorf("codexcapture: the owning root %s holds an unreadable store", c.Root)
	}
	for _, sl := range doc.Slots {
		got := ownership.Claim{
			Provider: c.Provider, AccountID: sl.AccountID, WorkspaceID: sl.WorkspaceID,
		}
		// The same predicate the registry uses, so a store record and a
		// claim cannot disagree about whether they name one account.
		if ownership.Conflicts(got, c) {
			return true, nil
		}
	}
	return false, nil
}
