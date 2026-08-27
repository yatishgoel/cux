package codex

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Copying a login into a home cux owns.
//
// # Why the bytes never leave this package
//
// CopyLoginInto reads and writes; it does not return the credential.
// Every other rule in this package is about not letting token material
// escape into an error, a log, a struct or a rendering, and an exported
// ReadAuthBytes would undo all of it by construction — the caller would
// hold a credential in a variable, and every future caller after them.
//
// # What is copied, and why only that
//
// auth.json, and nothing else. Established rather than assumed:
//
//   - cux's own identity reader works from a home containing only
//     auth.json (proved by fixture);
//   - the installed 0.146.0's config.toml on the machine this was
//     developed against carries ZERO auth-relevant keys — no
//     cli_auth_credentials_store, no forced_chatgpt_workspace_id — and
//     twelve machine-config ones: models, plugins, personality, and
//     per-project trust levels;
//   - an absent config.toml yields Codex's documented defaults, which
//     are exactly what cux requires: the file credential store and no
//     forced workspace.
//
// So copying it would import a model choice and a project trust list —
// a security-relevant set — into a directory that exists to hold one
// account's credential. Everything else under ~/.codex is machine or
// runtime state: history, sqlite databases, shell snapshots, model
// caches, logs, an installation id.
//
// The consequence is stated rather than hidden: a managed home carries
// no config, so a native forced-workspace pin does NOT follow the copy.
// Capture evaluates that pin against the SOURCE at capture time — see
// Account — and refuses an excluded account there. A managed home is
// never launched in Phase 7, so nothing reads that pin from it.
//
// # What this does NOT establish
//
// Whether the Codex BINARY would consider itself logged in from a home
// containing only auth.json is not established here, because Phase 7
// never launches it. That is Phase 8's question, and answering it by
// assumption is how a phase ships a home that does not work.

// authFileName is the one file capture copies.
const authFileName = "auth.json"

// CopyLoginInto copies the stored login from srcHome into destHome.
//
// destHome must already exist and be owned by the caller. Nothing here
// creates it: a copy that also creates its own destination is a copy
// that decides where credentials live, and that decision belongs to the
// transaction that can roll it back.
//
// The source is opened read-only through the same guards Account uses —
// regular files only, size-capped — and is never written, moved, or
// chmodded.
func CopyLoginInto(ctx context.Context, srcHome, destHome string) error {
	if srcHome == "" || destHome == "" {
		return fmt.Errorf("codex: a copy needs both a source and a destination home")
	}
	src := filepath.Join(srcHome, authFileName)
	dest := filepath.Join(destHome, authFileName)

	// Read through openRegular: a FIFO blocks in open(2) uninterruptibly
	// and a device makes the size cap meaningless, and neither is a
	// login. The same guard Account relies on.
	f, err := openRegular(src, maxAuthFile)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNotLoggedIn
		}
		return fmt.Errorf("codex: cannot read the stored login: %w", err)
	}
	defer f.Close()

	// One byte past the cap, so a file that grew between the stat and
	// the read is refused rather than silently truncated — a truncated
	// credential copy is a managed home that will never authenticate.
	b, err := io.ReadAll(io.LimitReader(f, maxAuthFile+1))
	if err != nil {
		return fmt.Errorf("codex: cannot read the stored login")
	}
	if int64(len(b)) > maxAuthFile {
		return fmt.Errorf("codex: the stored login is larger than the %d bytes cux will read", maxAuthFile)
	}
	if len(b) == 0 {
		// The visible half of Codex's truncate-then-write. Copying it
		// would produce a managed home holding nothing.
		return fmt.Errorf("codex: the stored login is empty; Codex may be rewriting it")
	}

	// O_EXCL: the destination must not already exist. A copy that
	// silently overwrote would be how one capture destroys another
	// slot's credential, and the mode is set at creation rather than
	// after, so the file is never briefly readable by anyone else.
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("codex: cannot create the managed login: %w", err)
	}
	if _, err := out.Write(b); err != nil {
		out.Close()
		return fmt.Errorf("codex: cannot write the managed login: %w", err)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return fmt.Errorf("codex: cannot flush the managed login: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("codex: cannot close the managed login: %w", err)
	}
	return nil
}

// AccountIn reads the identity from a specific home.
//
// Account reads the ambient CODEX_HOME; capture has to read a
// destination it just wrote, which is a different home from the one the
// environment names. Setting the environment variable to do that would
// mutate process-global state from inside a library, which is exactly
// the kind of thing that breaks a concurrent caller.
func AccountIn(ctx context.Context, home string) (Login, error) {
	if home == "" {
		return Login{}, ErrNoCodexHome
	}
	cfg, err := readConfig(filepath.Join(home, "config.toml"))
	if err != nil {
		return Login{}, err
	}
	if err := cfg.credentialsAreInFile(); err != nil {
		return Login{}, err
	}
	af, err := readAuthFile(ctx, filepath.Join(home, authFileName))
	if err != nil {
		return Login{}, err
	}
	if err := af.identifiable(); err != nil {
		return Login{}, err
	}
	return loginFrom(af, cfg)
}
