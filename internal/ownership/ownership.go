// Package ownership answers one question that no single cux root can
// answer for itself: is some OTHER cux installation already managing
// this account's credential?
//
// # Why a per-document check cannot do it
//
// Every guard in codexstore runs against the store it loaded, and the
// provider lock is a file inside the same backup root. Two roots are two
// documents and two locks, mutually invisible. Capture the same native
// Codex login under HOME=/a and again under HOME=/b and both succeed
// (#122). When a later phase launches Codex from a managed home, each
// root refreshes one rotating, single-use token; one wins and the other
// slot -- and the user's native login -- are permanently signed out.
//
// # The anchor
//
// The fix needs somewhere to write that does NOT move when the backup
// root moves. paths.BackupRoot() is derived from $HOME and, on Linux,
// $XDG_DATA_HOME, which is exactly why the roots diverge in the first
// place.
//
// os/user.Current() reads the passwd database (or the platform's
// directory service), not the environment. Verified on macOS and Linux:
// with HOME and XDG_DATA_HOME both pointed at /tmp it still returns the
// real account and its real home. So the default domain hangs off that,
// and the accidental cases collapse back into one domain:
//
//	a container or service with a different XDG_DATA_HOME  -> same domain
//	a restored ~/.cux mounted beside the live one          -> same domain
//	a second cux version writing elsewhere                 -> same domain
//
// # What it deliberately does not cover
//
// Different OS users are different passwd entries and therefore
// different domains. That is correct rather than a gap: two OS users
// already have two credential stores, and cux has no business reaching
// across them.
//
// Different machines are different domains. A ~/.cux tree copied to
// another machine arrives with no claim of its own, because the registry
// does not travel inside the tree. The claim records a host so an entry
// that arrived inside a synced home directory can at least be
// recognised.
//
// A uid with no passwd entry -- a container run as `--user 12345` --
// cannot resolve a home at all. Verified: user.Current() errors there.
// The domain falls back to the backup root and the guarantee degrades to
// Phase 7's, which Domain reports so a caller can say so rather than
// imply otherwise.
//
// # No credential material, ever
//
// A claim is (provider, account id, workspace id, owning root, slot,
// host, time). Identity comes from the provider's own account and
// workspace ids, which is what codexstore already treats as identity.
//
// A hash of the refresh token was considered and rejected. It would go
// stale at the first rotation -- fingerprint(T1) != fingerprint(T2) --
// so it cannot be a durable identity, and it would put
// credential-derived bytes into a file that deliberately holds none, to
// buy a check that stops working the moment it matters.
package ownership

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// EnvDomain names the ownership domain explicitly.
//
// Setting it CHOOSES a domain rather than disabling the check, and that
// distinction is the whole of its safety story: two shells with two
// different values are two domains and will not see each other, exactly
// as two OS users would not. Tests use it to stay isolated, which is the
// same requirement from the other side.
const EnvDomain = "CUX_OWNERSHIP_DIR"

const (
	registryFileName = "ownership.json"
	lockFileName     = ".lock"
	registryVersion  = 1
	lockTimeout      = 10 * time.Second
	// maxRegistry bounds the read. A claim is roughly 200 bytes, so this
	// is room for thousands of accounts and nowhere near enough to be a
	// memory problem. codex.maxAuthFile sets the precedent that an
	// unbounded read of an adjacent file is a defect in this repo.
	maxRegistry = 4 << 20
)

// ErrOwnedElsewhere means another cux root in this domain already owns
// this account's credential lifecycle.
var ErrOwnedElsewhere = errors.New("ownership: another cux installation already manages this account")

// ErrRegistryUnreadable means the registry exists and cannot be trusted.
//
// Fail closed. A registry cux cannot parse is indistinguishable from one
// naming an owner, and guessing "probably nobody" is how a corrupt file
// creates a second writer.
var ErrRegistryUnreadable = errors.New("ownership: the ownership registry cannot be read")

// Scope says how strong the guarantee is in this process.
type Scope int

const (
	// ScopeUser is the default: one domain per OS user per machine,
	// anchored on the passwd home, immune to HOME and XDG_DATA_HOME.
	ScopeUser Scope = iota
	// ScopeExplicit means CUX_OWNERSHIP_DIR chose the domain.
	ScopeExplicit
	// ScopeBackupRoot means the passwd lookup failed and the domain
	// collapsed to this backup root -- Phase 7's guarantee, no more.
	ScopeBackupRoot
)

func (s Scope) String() string {
	switch s {
	case ScopeExplicit:
		return "explicit"
	case ScopeBackupRoot:
		return "backup-root"
	}
	return "user"
}

// Guarantee is a sentence a command can print. It says what the domain
// covers, not what cux would like it to.
func (s Scope) Guarantee() string {
	switch s {
	case ScopeExplicit:
		return "one managed owner per account within the ownership domain named by " + EnvDomain
	case ScopeBackupRoot:
		return "one managed owner per account within THIS cux root only: this user has no resolvable home, so cux cannot see other roots"
	}
	return "one managed owner per account for this OS user on this machine"
}

// Claim is one account's ownership record. No credential material.
type Claim struct {
	Provider    provider.ID `json:"provider"`
	AccountID   string      `json:"accountId"`
	WorkspaceID string      `json:"workspaceId,omitempty"`
	// Root is the backup root whose store holds the managed slot. It is
	// what makes a stale claim recognisable: if that root no longer
	// records the account, nobody owns it.
	Root string `json:"root"`
	Slot int    `json:"slot"`
	// Host distinguishes a claim made on this machine from one that
	// arrived inside a synced home directory.
	Host      string    `json:"host"`
	ClaimedAt time.Time `json:"claimedAt"`
}

// normalise folds an id the way codexstore.normaliseID does, so the two
// cannot disagree about whether two spellings are one account.
// unicode.IsSpace covers U+00A0 and U+0085, which a hand-written set
// would not.
func normalise(s string) string {
	return strings.ToLower(strings.TrimFunc(s, unicode.IsSpace))
}

// conflicts reports whether two claims would share a refresh lifecycle.
//
// A PREDICATE, not a key, and that distinction is the whole of this
// change. The first version compared a length-prefixed hash key, which
// is only correct if "same account" is an equivalence relation. It is
// not. codexstore.sameAccount treats an EMPTY workspace as a wildcard,
// deliberately and with a comment calling it "the permissive direction
// on the one question that must never be answered permissively by
// accident" — so (x, "") matches (x, "ws1") and (x, "ws2") while those
// two do not match each other. No hash can express that.
//
// Independent review of #122 reproduced the consequence with a real
// binary: root A captures a login with no workspace, the user joins a
// workspace, root B captures the same chatgpt_user_id, and BOTH succeed
// with byte-identical refresh tokens on disk. Inside one root the store
// refuses exactly that. The cross-root guard was strictly weaker than
// the in-root guard on the very axis it existed to close, which is
// #122 unfixed for the case a real user is most likely to hit.
//
// So this mirrors sameAccount rather than approximating it. If the two
// ever disagree again, an account is one identity to the store and a
// different one to ownership, and that gap is exactly where a second
// writer appears.
func conflicts(a, b Claim) bool {
	if a.Provider != b.Provider {
		return false
	}
	if normalise(a.AccountID) != normalise(b.AccountID) {
		return false
	}
	wa, wb := normalise(a.WorkspaceID), normalise(b.WorkspaceID)
	if wa != "" && wb != "" && wa != wb {
		return false // two workspaces, two logins, two refresh tokens
	}
	return true
}

type registry struct {
	Version int     `json:"version"`
	Claims  []Claim `json:"claims"`
}

// Domain reports where ownership is recorded and how strong that is.
func Domain() (string, Scope, error) {
	if dir := strings.TrimSpace(os.Getenv(EnvDomain)); dir != "" {
		if !filepath.IsAbs(dir) {
			return "", ScopeExplicit, fmt.Errorf("ownership: %s must be an absolute path, got %q", EnvDomain, dir)
		}
		return filepath.Clean(dir), ScopeExplicit, nil
	}
	if u, err := user.Current(); err == nil && strings.TrimSpace(u.HomeDir) != "" {
		return filepath.Join(u.HomeDir, ".cux-ownership"), ScopeUser, nil
	}
	// No passwd entry: a container run with an arbitrary uid. The domain
	// collapses to this root, which is Phase 7's guarantee -- reported,
	// not implied.
	return filepath.Join(paths.BackupRoot(), "ownership"), ScopeBackupRoot, nil
}
