// Package codexactivate turns a held Codex slot into an active one by
// having Codex log itself in.
//
// # Why cux does not do the login
//
// Phase 9 read the Codex 0.146.0 source and established that every auth
// backend keys on CODEX_HOME, that a Codex process refreshes and
// rewrites only its own home, and that `codex login` performs a fresh
// authorization_code exchange whose refresh token is issued for that
// home. See docs/adr/codex-refresh-custody.md.
//
// So activation is not cux acquiring a credential. It is cux setting
// CODEX_HOME and standing back. Codex issues the grant, Codex writes
// it, Codex rotates it. cux owns the directory and nothing inside it.
//
// The alternative -- promote the copy `cux codex add` already made --
// is the thing this package exists to make impossible. That copy's
// refresh lifecycle belongs to the machine's native ~/.codex, and
// Codex rotates whichever home refreshes first, so a promoted copy can
// sign the user out of their own Codex.
package codexactivate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// ErrIdentityChanged means the login produced a different account.
//
// Returned rather than absorbed: a slot is a named account, and
// rewriting which account a slot means because a login happened to
// produce a different one is how a swap silently sends a turn to the
// wrong place.
var ErrIdentityChanged = errors.New("codexactivate: the login is for a different account than this slot")

// ErrLoginFailed means the official login did not complete.
var ErrLoginFailed = errors.New("codexactivate: the Codex login did not complete")

// ErrCannotQuarantine means cux could not move an existing credential
// out of the way, so the login was not run.
var ErrCannotQuarantine = errors.New("codexactivate: could not move the held credential out of the way")

// ErrNoSuchSlot means the slot is not in the store.
var ErrNoSuchSlot = errors.New("codexactivate: no such slot")

// ErrAlreadyActive means the slot has already been logged into.
var ErrAlreadyActive = errors.New("codexactivate: that slot is already active")

// Options configure an activation.
type Options struct {
	// Slot is the slot number to activate. Required; there is no
	// default, because the default would be somebody's real account.
	Slot int

	// DeviceCode runs `codex login --device-auth` instead of the
	// browser flow. The device flow needs no local callback listener,
	// which is what makes it work over ssh.
	DeviceCode bool

	// Exe overrides the Codex binary. Empty resolves the installed one.
	Exe string

	// Stdin, Stdout and Stderr are wired straight to the child.
	//
	// Straight through, not captured: this is an interactive login and
	// the user has to see the URL and the code. Capturing it would also
	// mean cux holding login output in memory, which is the direction
	// this package spends its effort avoiding.
	Stdin  *os.File
	Stdout *os.File
	Stderr *os.File
}

// Result describes what activation did.
type Result struct {
	Slot    codexstore.Slot
	Account provider.AccountRef
}

// runLogin is the seam a test replaces. It must behave like `codex
// login`: interactive, writes into the home it is told about, exits
// non-zero on failure or cancellation.
var runLogin = func(ctx context.Context, exe, home string, opts Options) error {
	args := []string{"login"}
	if opts.DeviceCode {
		args = append(args, "--device-auth")
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	// The child's environment is the parent's with CODEX_HOME replaced.
	//
	// Replaced rather than appended: a CODEX_HOME already in the
	// environment would otherwise appear twice, and which one a
	// process honours is platform-dependent. On the wrong answer the
	// login lands in the user's native home.
	cmd.Env = withCodexHome(os.Environ(), home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opts.Stdin, opts.Stdout, opts.Stderr
	return cmd.Run()
}

// withCodexHome returns env with exactly one CODEX_HOME, set to home.
func withCodexHome(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if len(kv) >= len("CODEX_HOME=") && kv[:len("CODEX_HOME=")] == "CODEX_HOME=" {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "CODEX_HOME="+home)
}

// readIdentity is the seam for reading a home back. Defaults to the
// real reader so a caller that forgets to wire it still does the real
// thing.
var readIdentity = codex.AccountIn

// Activate logs Codex into a slot's own home.
//
// The stages, and what each one refuses:
//
//	ResolveSlot        the slot exists and is not already active
//	AcquireOwnership   this cux root holds the claim for that account
//	RunOfficialLogin   `codex login` with CODEX_HOME set to the slot
//	ReadIdentity       the home now names an account
//	CompareIdentity    it is the SAME account, or nothing is committed
//	CommitCustody      only now, and only if everything above held
//
// A failure at any stage leaves the store unchanged. Deliberately:
// the credential Codex may have written is still in the slot's home,
// so a retry finds it, and a half-written record claiming an active
// slot is worse than no record at all.
func Activate(ctx context.Context, opts Options) (Result, error) {
	if opts.Slot <= 0 {
		return Result{}, fmt.Errorf("%w: %d", ErrNoSuchSlot, opts.Slot)
	}
	exe := opts.Exe
	if exe == "" {
		p, err := codex.ResolveBinary()
		if err != nil {
			return Result{}, err
		}
		exe = p
	}

	// --- ResolveSlot ----------------------------------------------------
	s, err := codexstore.Load()
	if err != nil {
		return Result{}, err
	}
	sl, err := s.Get(opts.Slot)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %d", ErrNoSuchSlot, opts.Slot)
	}
	if sl.Custody.Active() {
		return Result{}, fmt.Errorf("%w: %d", ErrAlreadyActive, opts.Slot)
	}
	home, err := sl.HomePath()
	if err != nil {
		return Result{}, err
	}
	// The home must exist before the child runs: Codex's own
	// find_codex_home REQUIRES CODEX_HOME to exist and be a directory,
	// and errors otherwise. Creating it here rather than letting the
	// child fail makes the failure cux's, with cux's message.
	if err := os.MkdirAll(home, 0o700); err != nil {
		return Result{}, err
	}
	if err := requireDirectory(home); err != nil {
		return Result{}, err
	}

	before := sl.Ref()

	// --- QuarantineHeldCredential ---------------------------------------
	//
	// `codex login` calls clear_existing_auth_before_login, which is
	// logout_with_revoke: it POSTs whatever refresh token is already in
	// the target home to /oauth/revoke BEFORE starting.
	//
	// A slot created by `cux codex add` holds a byte-identical COPY of
	// the native refresh token. Running the login there therefore
	// revokes the token string the user's own ~/.codex holds -- and it
	// happens whether or not the login then succeeds. This is not
	// theoretical: the first real activation attempt did exactly that,
	// timed out, and left the machine's native Codex answering
	// "token_invalidated". No file changed, because revocation is
	// server-side; a fingerprint cannot see it.
	//
	// So the login never runs against a home that holds credential
	// material. What is there is MOVED first -- moved, not deleted, so
	// a failed login leaves the held copy recoverable, and never
	// revoked, because revoking a copy revokes the original.
	q, err := quarantine(home)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrCannotQuarantine, err)
	}
	committed := false
	defer func() {
		if committed {
			// The login succeeded and the slot has its own credential
			// now. The quarantined copy is a dead copy of somebody
			// else's token: deleted, never revoked.
			q.discard()
			return
		}
		q.restore()
	}()

	// --- RunOfficialLogin -----------------------------------------------
	// Under the slot's ownership claim, so a second cux root cannot be
	// logging the same account in at the same time.
	claim := ownership.ClaimFor(before, paths.BackupRoot(), sl.Slot)
	var loginErr error
	err = ownership.WithDomain(func(sess *ownership.Session) error {
		if err := sess.Reserve(claim, nil); err != nil {
			return err
		}
		loginErr = runLogin(ctx, exe, home, opts)
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if loginErr != nil {
		// Cancellation lands here too -- Ctrl-C, a closed browser, a
		// device-code timeout all exit non-zero. Nothing is committed,
		// so a cancelled login leaves a held slot held.
		return Result{}, fmt.Errorf("%w: %v", ErrLoginFailed, loginErr)
	}

	// --- ReadIdentity ---------------------------------------------------
	after, err := readIdentity(ctx, home)
	if err != nil {
		return Result{}, fmt.Errorf("%w: the home holds no readable login afterwards: %v", ErrLoginFailed, err)
	}

	// --- CompareIdentity ------------------------------------------------
	if err := sameAccount(before, after.Account); err != nil {
		return Result{}, err
	}

	// --- CommitCustody --------------------------------------------------
	var out codexstore.Slot
	err = codexstore.Mutate(func(st *codexstore.Store) error {
		cur, err := st.Get(opts.Slot)
		if err != nil {
			return err
		}
		// Re-checked inside the lock. Between the read above and here,
		// another process may have removed or activated this slot.
		if !sameRef(cur.Ref(), before) {
			return fmt.Errorf("%w: the slot changed identity while the login was running", ErrIdentityChanged)
		}
		cur.Custody.Captured = true
		cur.Custody.IdentityVerified = true
		cur.Custody.Origin = codexstore.OriginLoggedInSlot
		cur.Custody.Authority = codexstore.AuthorityCodexInSlot
		// AccessTokenUsable stays as it was. A login wrote a token;
		// nothing has SPENT one, and claiming otherwise would be a
		// guess about a network this package never touched.
		cur.Custody.VerifiedAt = time.Now().UTC()
		if err := st.Replace(cur); err != nil {
			return err
		}
		out = cur
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	committed = true
	return Result{Slot: out, Account: after.Account}, nil
}

// credentialFiles are the names a Codex home stores credentials under.
//
// Both, because config decides which: auth.json is the default
// (AuthCredentialsStoreMode::File) and .credentials.json is what the
// secrets backend writes. A home could hold either, and leaving one
// behind means leaving something for `codex login` to revoke.
var credentialFiles = []string{"auth.json", ".credentials.json"}

// heldAside remembers what was moved so it can be put back.
type heldAside struct {
	dir   string
	moved map[string]string // original path -> quarantined path
}

// quarantine moves every credential file out of home.
//
// Into a sibling directory rather than a subdirectory of the home:
// Codex walks its own home, and a credential parked inside it is a
// credential something might still find.
func quarantine(home string) (*heldAside, error) {
	q := &heldAside{moved: map[string]string{}}
	var present []string
	for _, name := range credentialFiles {
		if _, err := os.Lstat(filepath.Join(home, name)); err == nil {
			present = append(present, name)
		}
	}
	if len(present) == 0 {
		return q, nil
	}
	dir, err := os.MkdirTemp(filepath.Dir(home), ".quarantine-")
	if err != nil {
		return nil, err
	}
	q.dir = dir
	for _, name := range present {
		from := filepath.Join(home, name)
		to := filepath.Join(dir, name)
		if err := os.Rename(from, to); err != nil {
			// Put back whatever already moved, so a partial failure
			// does not leave the home half-stripped.
			q.restore()
			return nil, err
		}
		q.moved[from] = to
	}
	return q, nil
}

// restore puts the held credential back. Best effort by necessity --
// there is nothing useful to do about a failure here except leave the
// files where they are, which quarantine's own naming makes findable.
func (q *heldAside) restore() {
	for from, to := range q.moved {
		_ = os.Rename(to, from)
	}
	if q.dir != "" {
		_ = os.Remove(q.dir)
	}
}

// discard deletes the quarantined copy.
//
// DELETES. It must never call `codex logout`, whose revoke variant is
// the whole reason this quarantine exists: the copy holds the same
// token string as the home it was copied from, and revoking it revokes
// that one too.
func (q *heldAside) discard() {
	for _, to := range q.moved {
		_ = os.Remove(to)
	}
	if q.dir != "" {
		_ = os.Remove(q.dir)
	}
}

// sameAccount refuses a login that produced a different account.
//
// Canonical identity wins: the account id and the workspace id are what
// Codex's own id_token claims, and the email is a label that can change
// under a stable account. So a changed email on a matching id is fine
// and a changed id on a matching email is not -- which is the pair a
// reader gets backwards if the rule is not written down.
//
// A slot with no recorded workspace ADOPTING one is allowed: that is a
// slot captured before workspaces were recorded learning a fact, not
// changing one. The reverse -- a recorded workspace becoming a
// different one -- is a different account in Codex's own model and is
// refused.
func sameAccount(want, got provider.AccountRef) error {
	if want.AccountID != got.AccountID {
		return fmt.Errorf("%w: this slot is account %s and the login produced %s",
			ErrIdentityChanged, short(want.AccountID), short(got.AccountID))
	}
	if want.WorkspaceID != "" && want.WorkspaceID != got.WorkspaceID {
		return fmt.Errorf("%w: this slot is workspace %s and the login produced %s",
			ErrIdentityChanged, short(want.WorkspaceID), short(got.WorkspaceID))
	}
	return nil
}

func sameRef(a, b provider.AccountRef) bool {
	return a.Provider == b.Provider && a.AccountID == b.AccountID && a.WorkspaceID == b.WorkspaceID
}

// short truncates an identifier for a message.
//
// Identifiers are not secrets, but they are long and a message that
// wraps is a message nobody reads. Never applied to anything
// token-shaped: nothing token-shaped reaches this package.
func short(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:8] + "…"
}

func requireDirectory(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	// The symlink check comes FIRST, and the order is the point: Lstat
	// reports a symlink-to-a-directory as not-a-directory, so putting
	// IsDir first makes this branch unreachable and reports the wrong
	// reason for the right refusal. A message that misnames the hazard
	// is how the hazard gets "fixed" by making the path a directory.
	//
	// Refused rather than followed because Codex canonicalizes
	// CODEX_HOME: a slot home symlinked at the native one would have
	// Codex log in to ~/.codex while cux believed it was isolated --
	// the single failure this whole design exists to prevent.
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("codexactivate: %s is a symlink; a login through it would land somewhere cux did not choose", filepath.Base(p))
	}
	if !fi.IsDir() {
		return fmt.Errorf("codexactivate: %s is not a directory", filepath.Base(p))
	}
	return nil
}
