package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Read-only identity discovery.
//
// # Why nothing here writes
//
// Codex refresh tokens rotate and are single-use: persisting one always
// overwrites, and replaying a spent one gets "your refresh token was
// already used. Please log out and sign in again." Two holders race and
// the loser is logged out for good — so cux does not become a second
// holder. It does not copy auth.json, does not back it up, does not
// refresh, and does not put a token anywhere.
//
// # Why a parse failure is ambiguous
//
// FileAuthStorage::save is truncate-then-write, not atomic. A reader can
// see an empty or half-written file while Codex is refreshing. So a JSON
// error means either "mid-rewrite, look again shortly" or "genuinely
// corrupt", and only whether it resolves tells the two apart.

const (
	// maxAuthFile bounds what will be read. The real file is a few KB;
	// something of a different order is not an auth file, and reading it
	// unbounded lets a stray write take memory.
	maxAuthFile = 256 * 1024

	// tornReadAttempts is how many times a parse failure is retried
	// before the file is called corrupt.
	//
	// Small and finite. A truncate-then-write window is microseconds, so
	// a file still unparseable after a few looks is not being rewritten,
	// it is broken — and polling it forever would turn a diagnosable
	// problem into a hang.
	tornReadAttempts = 3

	// authModeChatGPT is the only login shape that carries an account
	// identity. The binary also knows apikey, and auth.json can hold
	// personal_access_token, bedrock_api_key and agent_identity blobs.
	authModeChatGPT = "chatgpt"
)

// tornReadBackoff is how long to wait before looking again.
//
// A var, not a const, purely so a test can stretch it. The branch that
// aborts this wait when the caller's context ends cannot be pinned
// against a 40ms constant without racing the scheduler: a test tight
// enough to tell "returned on the deadline" from "returned after one
// sleep" is a test that fails on a loaded machine. Nothing outside the
// package's own tests writes it.
var tornReadBackoff = 40 * time.Millisecond

// ErrNoCodexHome means there is no Codex state to read here.
var ErrNoCodexHome = errors.New("codex: no Codex home")

// ErrNotLoggedIn means the home exists but holds no ChatGPT login.
var ErrNotLoggedIn = errors.New("codex: no Codex login stored")

// ErrNoAccountIdentity means Codex is authenticated in a way that names
// no account.
//
// An API key, a personal access token and a Bedrock key identify a
// caller to a service; none of them names a user, a workspace or an
// email. There is nothing for cux to report, and the only strings
// available to invent one from are the credentials themselves.
var ErrNoAccountIdentity = errors.New("codex: this Codex login carries no account identity")

// ErrCredentialsNotInFile means the credentials live somewhere cux will
// not read.
var ErrCredentialsNotInFile = errors.New("codex: Codex credentials are not stored in auth.json")

// ErrWorkspaceNotAllowed means an enterprise policy excludes this login.
var ErrWorkspaceNotAllowed = errors.New("codex: this login's workspace is excluded by Codex policy")

// ErrUnreadableIdentity means the file parsed but the identity did not.
//
// Deliberately says nothing about what it saw. The thing that failed to
// decode is a token.
var ErrUnreadableIdentity = errors.New("codex: unable to decode the Codex account identity")

// Login is what cux can say about a Codex account without touching it.
type Login struct {
	// Account is the identity, provider-qualified.
	Account provider.AccountRef

	// PlanType is the subscription tier the token claims, when it says
	// so. Descriptive only — nothing in cux decides from it.
	PlanType string

	// IdentityTokenExpired reports that the id_token's own exp has
	// passed.
	//
	// Named for the token it measures, because it is NOT the session's
	// expiry: Codex's session outlives the id_token, whose exp is the
	// only expiry an identity read can see. On the working 0.146.0
	// install used for the read-only smoke test this was already true,
	// the id_token having expired three weeks earlier while Codex worked
	// fine. A caller deciding whether a slot is usable must not read
	// this field as the answer.
	IdentityTokenExpired bool

	// IdentityTokenExpiresAt is when it claims to expire, zero if it
	// does not say.
	IdentityTokenExpiresAt time.Time
}

// authFile is the subset of auth.json cux reads.
//
// The id token is declared because reaching the identity claims needs
// it. It is never stored, returned, or logged. The other credential
// shapes are declared as bare presence flags so a login cux cannot
// identify is recognised rather than misread.
type authFile struct {
	APIKey              *string         `json:"OPENAI_API_KEY"`
	AuthMode            string          `json:"auth_mode"`
	PersonalAccessToken json.RawMessage `json:"personal_access_token"`
	BedrockAPIKey       json.RawMessage `json:"bedrock_api_key"`
	AgentIdentity       json.RawMessage `json:"agent_identity"`
	Tokens              struct {
		IDToken   string `json:"id_token"`
		AccountID string `json:"account_id"`

		// AccessToken is declared so the usage source can borrow it for
		// one request. It is never returned by Account, never stored,
		// never logged, and never placed in an AccountRef — see
		// credential.go for the rules and the redaction tests.
		AccessToken string `json:"access_token"`
	} `json:"tokens"`
}

// idClaims is the subset of the identity token cux decodes.
//
// Only these. Decoding the whole payload would mean holding more of a
// credential in memory than the question needs, and the question is only
// "which account is this".
//
// exp is a json.Number because a NumericDate may legally arrive as a
// float. Decoding it straight into int64 makes one odd timestamp fail
// the whole unmarshal, which would discard a perfectly readable identity
// over a field cux only uses to print a date.
type idClaims struct {
	Email string      `json:"email"`
	Exp   json.Number `json:"exp"`
	Auth  struct {
		ChatGPTAccountID string `json:"chatgpt_account_id"`
		ChatGPTUserID    string `json:"chatgpt_user_id"`
		PlanType         string `json:"chatgpt_plan_type"`
	} `json:"https://api.openai.com/auth"`
}

// Account reads the Codex login already present on this machine.
//
// Passive throughout: it stats and reads, and never creates, writes, or
// asks Codex for anything.
func Account(ctx context.Context) (Login, error) {
	home, exists := Home()
	if !exists {
		return Login{}, ErrNoCodexHome
	}

	cfg, err := readConfig(filepath.Join(home, "config.toml"))
	if err != nil {
		return Login{}, err
	}
	if err := cfg.credentialsAreInFile(); err != nil {
		return Login{}, err
	}

	af, err := readAuthFile(ctx, filepath.Join(home, "auth.json"))
	if err != nil {
		return Login{}, err
	}
	if err := af.identifiable(); err != nil {
		return Login{}, err
	}

	return loginFrom(af, cfg)
}

// loginFrom turns a parsed auth file into an identity.
//
// Split out so the usage source reaches the same answer through the same
// code. Two readers of one credential file that disagree about which
// account it names is a bug waiting for a second Codex account.
func loginFrom(af authFile, cfg config) (Login, error) {
	claims, err := identityClaims(af.Tokens.IDToken)
	if err != nil {
		return Login{}, err
	}

	// Strongest identifier first, per provider.AccountRef: the account
	// is chatgpt_user_id, the workspace is chatgpt_account_id.
	// account_id sits beside the tokens and agrees with the claim, so it
	// is the fallback for a token that omits it — not the primary.
	workspace := claims.Auth.ChatGPTAccountID
	if workspace == "" {
		workspace = af.Tokens.AccountID
	}

	// A Codex ref must carry the account id. AccountRef.Valid accepts an
	// email-only ref, but that leniency exists for Claude accounts
	// recorded before uuids were stored — Codex has no such history, so
	// an email-only Codex ref can only come from a malformed token. Left
	// unchecked it would key an account on a mutable attribute, and the
	// account would silently become a different one when the user
	// changed their ChatGPT email.
	if claims.Auth.ChatGPTUserID == "" {
		return Login{}, fmt.Errorf("%w: the token names no chatgpt_user_id", ErrUnreadableIdentity)
	}
	ref := provider.AccountRef{
		Provider:    provider.Codex,
		AccountID:   claims.Auth.ChatGPTUserID,
		WorkspaceID: workspace,
		Email:       claims.Email,
	}
	if err := ref.Valid(); err != nil {
		// Valid reports only which fields are empty, never their
		// contents, so wrapping it cannot surface token material.
		return Login{}, fmt.Errorf("%w: %v", ErrUnreadableIdentity, err)
	}
	if err := cfg.workspaceIsAllowed(ref.WorkspaceID); err != nil {
		return Login{}, err
	}

	out := Login{Account: ref, PlanType: claims.Auth.PlanType}
	if exp, err := claims.Exp.Float64(); err == nil && exp > 0 {
		out.IdentityTokenExpiresAt = time.Unix(int64(exp), 0).UTC()
		out.IdentityTokenExpired = time.Now().After(out.IdentityTokenExpiresAt)
	}
	return out, nil
}

// identifiable reports whether this login names an account at all.
//
// Gated on auth_mode rather than on token presence. Codex writes the
// mode into the same document, and nothing requires it to clear a
// previous ChatGPT login's tokens when the user switches to an API key —
// so "tokens are present" is not evidence that the tokens are what Codex
// is using. Fail-closed on every mode but chatgpt.
func (a authFile) identifiable() error {
	switch mode := a.AuthMode; {
	case mode == authModeChatGPT:
	case mode == "":
		// Older files predate the field. Fall through to token presence,
		// which is all such a file offers.
	default:
		return fmt.Errorf("%w: auth_mode is %q", ErrNoAccountIdentity, mode)
	}

	if a.Tokens.IDToken != "" {
		return nil
	}
	if (a.APIKey != nil && *a.APIKey != "") ||
		hasJSON(a.PersonalAccessToken) || hasJSON(a.BedrockAPIKey) || hasJSON(a.AgentIdentity) {
		return ErrNoAccountIdentity
	}
	return ErrNotLoggedIn
}

func hasJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

// readConfig reads config.toml, bounded, or returns defaults when absent.
func readConfig(path string) (config, error) {
	f, err := openRegular(path, maxConfigFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return config{}, nil // no config, so every default applies.
		}
		return config{}, fmt.Errorf("codex: cannot read config.toml: %w", err)
	}
	defer f.Close()

	// One byte past the cap, so a file that grew between the stat and
	// the read is REFUSED rather than silently truncated. A truncation
	// that happened to drop the store-mode line would fail open.
	b, err := io.ReadAll(io.LimitReader(f, maxConfigFile+1))
	if err != nil {
		return config{}, fmt.Errorf("codex: cannot read config.toml: %w", err)
	}
	if int64(len(b)) > maxConfigFile {
		return config{}, fmt.Errorf("codex: config.toml is larger than the %d bytes cux will read",
			maxConfigFile)
	}
	return parseConfig(string(b))
}

// openRegular opens a plain file, refusing anything else.
//
// Two hazards it closes. A FIFO blocks in open(2) until someone writes,
// which no context can interrupt — so a mistaken CODEX_HOME would hang
// the call past every deadline the caller set. A device like /dev/zero
// reads forever, so a size cap taken from Stat means nothing.
//
// Stat-then-open leaves a window in which the path could change. It is
// the user's own directory, and the alternative — O_NONBLOCK — is not
// portable to Windows, where cux also builds.
func openRegular(path string, max int64) (*os.File, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if fi.Size() > max {
		return nil, fmt.Errorf("%s is %d bytes, larger than the %d cux will read",
			filepath.Base(path), fi.Size(), max)
	}
	return os.Open(path)
}

// readAuthFile reads and parses auth.json, tolerating a concurrent
// rewrite.
func readAuthFile(ctx context.Context, path string) (authFile, error) {
	var last error
	for attempt := 0; attempt < tornReadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return authFile{}, err
		}
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return authFile{}, ctx.Err()
			case <-time.After(tornReadBackoff):
			}
		}

		af, err := readAuthFileOnce(path)
		if err == nil {
			return af, nil
		}
		if !isTornRead(err) {
			// A missing file, a permission error or a wrong-shaped
			// document will not resolve by waiting, and retrying only
			// delays the answer.
			return authFile{}, err
		}
		last = err
	}
	// Still unparseable after the rewrite window has had time to close.
	// Not torn — broken.
	return authFile{}, fmt.Errorf("codex: auth.json is still not valid JSON after %d attempts: %w",
		tornReadAttempts, last)
}

// tornReadError marks a parse failure a concurrent rewrite could explain.
type tornReadError struct{ err error }

func (e tornReadError) Error() string { return e.err.Error() }
func (e tornReadError) Unwrap() error { return e.err }

func isTornRead(err error) bool {
	var t tornReadError
	return errors.As(err, &t)
}

func readAuthFileOnce(path string) (authFile, error) {
	f, err := openRegular(path, maxAuthFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return authFile{}, ErrNotLoggedIn
		}
		// Includes permission denied, which is itself an answer: cux can
		// see that a login exists and cannot read it.
		return authFile{}, fmt.Errorf("codex: cannot read auth.json: %w", err)
	}
	defer f.Close()

	b, err := io.ReadAll(io.LimitReader(f, maxAuthFile))
	if err != nil {
		// A read that fails partway is itself a sign of a file changing
		// underneath.
		return authFile{}, tornReadError{err}
	}
	if len(b) == 0 {
		// The visible half of truncate-then-write.
		return authFile{}, tornReadError{errors.New("auth.json is empty")}
	}

	var af authFile
	if err := json.Unmarshal(b, &af); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			// Well-formed JSON whose fields are the wrong types. Waiting
			// will not change that.
			//
			// ute.Field, not ute. UnmarshalTypeError.Error embeds the
			// offending literal when a number will not fit its target,
			// and the input here is a credential file. No field in
			// authFile is numeric today, so that path is currently
			// unreachable and a sabotage swapping this back goes
			// undetected — this is a guard against the next field
			// somebody adds, not a live one. Kept because it costs
			// nothing and the alternative fails open. Field is derived
			// from the struct, so it can only be a name declared above.
			where := ute.Field
			if where == "" {
				where = "the document root"
			}
			return authFile{}, fmt.Errorf("codex: auth.json is not the expected shape at %s", where)
		}
		// A syntax error is exactly what half a document looks like.
		return authFile{}, tornReadError{errors.New("auth.json is not valid JSON")}
	}
	return af, nil
}

// identityClaims decodes the claims cux needs, and no others.
//
// It does not verify the signature, deliberately: verifying means
// fetching a JWKS, a network call cux has no reason to make to read a
// name. The token is this machine's own, written by Codex, and the
// question is which account it names — not whether a server would accept
// it.
//
// It also does not refresh. Refreshing rotates a single-use token and
// logs out whoever holds the other copy.
func identityClaims(token string) (idClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return idClaims{}, ErrUnreadableIdentity
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Note what is NOT in this error: the token, and not the decoder's
		// error either. An error quoting "eyJ..." puts credential material
		// into logs, terminals, and pasted bug reports.
		return idClaims{}, ErrUnreadableIdentity
	}
	var c idClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return idClaims{}, ErrUnreadableIdentity
	}
	return c, nil
}
