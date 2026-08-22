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
	tornReadBackoff  = 40 * time.Millisecond

	// storeModeKey names Codex's credential-store selector.
	//
	// Absent from the 0.146.0 binary on this machine — that build has no
	// keyring path at all. Honoured anyway because the build that adds
	// it is the one where guessing is dangerous, and a gate that only
	// arrives with the hazard arrives too late.
	storeModeKey  = "cli_auth_credentials_store_mode"
	storeModeFile = "file"
)

// ErrNoCodexHome means there is no Codex state to read here.
var ErrNoCodexHome = errors.New("codex: no Codex home")

// ErrNotLoggedIn means the home exists but holds no ChatGPT login.
var ErrNotLoggedIn = errors.New("codex: no Codex login stored")

// ErrAPIKeyLogin means Codex is authenticated with an API key.
//
// An API key names no user, no workspace and no email. There is nothing
// for cux to report, and inventing one from the key would be both wrong
// and a way to leak key material into an identity field.
var ErrAPIKeyLogin = errors.New("codex: Codex is using an API key, which carries no account identity")

// ErrCredentialsNotInFile means the credentials live somewhere cux will
// not read.
//
// The keyring store's save() DELETES auth.json, so a cux that read the
// file regardless would be reading the leftovers of a login that has
// moved — and confidently naming an account the user is no longer on.
var ErrCredentialsNotInFile = errors.New("codex: Codex credentials are not stored in auth.json")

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

	// Expired reports that the identity token's own expiry has passed.
	//
	// Reported, never acted on. An expired token still NAMES the
	// account, and refreshing it to find out is the one thing that must
	// not happen.
	//
	// Not a proxy for "logged out", and measurably so: on a working
	// 0.146.0 install this was already true, the id_token having expired
	// three weeks earlier while Codex itself worked fine. The refresh
	// token outlives the identity token, and Codex renews lazily. Refuse
	// on Expired and cux reports no Codex account on a machine that has
	// one.
	Expired bool

	// ExpiresAt is when it claims to expire, zero if it does not say.
	ExpiresAt time.Time
}

// authFile is the subset of auth.json cux reads.
//
// The id token is declared because reaching the identity claims needs
// it. It is never stored, returned, or logged.
type authFile struct {
	APIKey   *string `json:"OPENAI_API_KEY"`
	AuthMode string  `json:"auth_mode"`
	Tokens   struct {
		IDToken   string `json:"id_token"`
		AccountID string `json:"account_id"`
	} `json:"tokens"`
}

// idClaims is the subset of the identity token cux decodes.
//
// Only these. Decoding the whole payload would mean holding more of a
// credential in memory than the question needs, and the question is only
// "which account is this".
type idClaims struct {
	Email string `json:"email"`
	Exp   int64  `json:"exp"`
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

	if err := credentialsAreInFile(filepath.Join(home, "config.toml")); err != nil {
		return Login{}, err
	}

	af, err := readAuthFile(ctx, filepath.Join(home, "auth.json"))
	if err != nil {
		return Login{}, err
	}
	if af.Tokens.IDToken == "" {
		if af.APIKey != nil && *af.APIKey != "" {
			return Login{}, ErrAPIKeyLogin
		}
		return Login{}, ErrNotLoggedIn
	}

	claims, err := identityClaims(af.Tokens.IDToken)
	if err != nil {
		return Login{}, err
	}

	// Strongest identifier first, per provider.AccountRef: the account
	// is chatgpt_user_id, the workspace is chatgpt_account_id. account_id
	// sits beside the tokens and agrees with the claim, so it is the
	// fallback for a token that omits it — not the primary.
	workspace := claims.Auth.ChatGPTAccountID
	if workspace == "" {
		workspace = af.Tokens.AccountID
	}
	ref := provider.AccountRef{
		Provider:    provider.Codex,
		AccountID:   claims.Auth.ChatGPTUserID,
		WorkspaceID: workspace,
		Email:       claims.Email,
	}
	if err := ref.Valid(); err != nil {
		// ref.Valid reports only which fields are empty, never their
		// contents, so wrapping it cannot surface token material.
		return Login{}, fmt.Errorf("%w: %v", ErrUnreadableIdentity, err)
	}

	out := Login{Account: ref, PlanType: claims.Auth.PlanType}
	if claims.Exp > 0 {
		out.ExpiresAt = time.Unix(claims.Exp, 0).UTC()
		out.Expired = time.Now().After(out.ExpiresAt)
	}
	return out, nil
}

// credentialsAreInFile refuses when config.toml points the credential
// store somewhere other than auth.json.
//
// It scans for one key rather than parsing TOML, which is enough because
// the key is a top-level scalar. Anything it cannot read confidently —
// the key nested under a section, an unquoted or unexpected value — is
// refused rather than assumed, because the cost of guessing wrong is
// reporting an account the user has left, and the cost of refusing is
// only that cux says it does not know.
func credentialsAreInFile(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // no config, so the default: file.
		}
		return fmt.Errorf("codex: cannot read config.toml: %w", err)
	}

	topLevel := true
	for _, line := range strings.Split(string(b), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "[") {
			topLevel = false
			continue
		}
		key, value, ok := strings.Cut(s, "=")
		if !ok || strings.TrimSpace(key) != storeModeKey {
			continue
		}
		if !topLevel {
			return fmt.Errorf("%w: %s appears under a table, where cux cannot read it reliably",
				ErrCredentialsNotInFile, storeModeKey)
		}
		mode, ok := tomlString(value)
		if !ok {
			return fmt.Errorf("%w: %s is not a plain string", ErrCredentialsNotInFile, storeModeKey)
		}
		if mode != storeModeFile {
			return fmt.Errorf("%w: %s is %q", ErrCredentialsNotInFile, storeModeKey, mode)
		}
		return nil
	}
	return nil
}

// tomlString reads a quoted scalar, rejecting anything it is not sure of.
func tomlString(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if i := strings.Index(s, "#"); i >= 0 && !strings.HasPrefix(s, `"`) && !strings.HasPrefix(s, "'") {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) < 2 {
		return "", false
	}
	q := s[0]
	if (q != '"' && q != '\'') || s[len(s)-1] != q {
		return "", false
	}
	inner := s[1 : len(s)-1]
	if strings.ContainsAny(inner, `"'\`) {
		return "", false
	}
	return inner, true
}

// readAuthFile reads and parses auth.json, tolerating a concurrent
// rewrite.
func readAuthFile(ctx context.Context, path string) (authFile, error) {
	var last error
	for attempt := 0; attempt < tornReadAttempts; attempt++ {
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
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return authFile{}, ErrNotLoggedIn
		}
		// Includes permission denied, which is itself an answer: cux can
		// see that a login exists and cannot read it.
		return authFile{}, fmt.Errorf("codex: cannot read auth.json: %w", err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return authFile{}, fmt.Errorf("codex: cannot stat auth.json: %w", err)
	}
	if fi.Size() > maxAuthFile {
		return authFile{}, fmt.Errorf("codex: auth.json is %d bytes, larger than the %d cux will read",
			fi.Size(), maxAuthFile)
	}
	if fi.Size() == 0 {
		// The visible half of truncate-then-write.
		return authFile{}, tornReadError{errors.New("auth.json is empty")}
	}

	b := make([]byte, fi.Size())
	if _, err := io.ReadFull(f, b); err != nil {
		// A short read is itself a sign of a file shrinking underneath.
		return authFile{}, tornReadError{err}
	}

	var af authFile
	if err := json.Unmarshal(b, &af); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			// Well-formed JSON whose fields are the wrong types. Waiting
			// will not change that, and the message names a field, not a
			// value.
			return authFile{}, fmt.Errorf("codex: auth.json field %q is not the expected type",
				ute.Field)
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
	if len(parts[1]) > maxAuthFile {
		return idClaims{}, ErrUnreadableIdentity
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// Note what is NOT in this error: the token. An error quoting
		// "eyJ..." puts credential material into logs, terminals, and
		// pasted bug reports.
		return idClaims{}, ErrUnreadableIdentity
	}
	var c idClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return idClaims{}, ErrUnreadableIdentity
	}
	return c, nil
}
