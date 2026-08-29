package codex

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// Handing a Codex bearer token to one request, and nowhere else.
//
// # Why this exists at all
//
// monitor.refreshOne extracts a credential before consulting the
// provider — through creds.ReadBackup and creds.ExtractAccessToken,
// which read Claude's keychain and Claude's JSON. There is no Codex
// credential in that path and there must not be: Phase 6 does not touch
// account custody. So the Codex usage source reads its own at the moment
// it needs it, and provider.UsageRequest.Token arrives empty and is
// ignored — a case that type's own doc anticipates.
//
// # The rules
//
// The token is returned, used for one HTTP request, and dropped. It is
// never written to cux state, never cached, never logged, never put in
// an error, and never placed in an AccountRef. Go cannot promise the
// bytes leave memory promptly and nothing here pretends to scrub; what
// it does promise is that no path in cux copies them anywhere.
//
// Reading it is still read-only. It is the same passive read of
// auth.json that Account performs — no refresh, no rotation, no write.

// ErrNoUsableCredential means there is a Codex login but nothing in it
// that can authenticate a request.
var ErrNoUsableCredential = errors.New("codex: the stored Codex login has no access token")

// bearer reads the access token and the identity it belongs to.
//
// Unexported on purpose. A caller outside this package has no business
// holding one, and the only consumer is the usage source beside it.
func bearer(ctx context.Context) (string, Login, error) {
	home, exists := Home()
	if !exists {
		return "", Login{}, ErrNoCodexHome
	}
	return bearerIn(ctx, home)
}

// bearerIn is bearer against a named home rather than the ambient one.
//
// The whole of the multi-account story is this parameter. Phase 6's
// source read CODEX_HOME and could serve exactly one login; a machine
// with several managed slots has several homes, and a source that
// cannot be told which one either serves the first or files one
// account's reading under another's name.
func bearerIn(ctx context.Context, home string) (string, Login, error) {
	if strings.TrimSpace(home) == "" {
		return "", Login{}, ErrNoCodexHome
	}
	cfg, err := readConfig(filepath.Join(home, "config.toml"))
	if err != nil {
		return "", Login{}, err
	}
	if err := cfg.credentialsAreInFile(); err != nil {
		return "", Login{}, err
	}
	af, err := readAuthFile(ctx, filepath.Join(home, "auth.json"))
	if err != nil {
		return "", Login{}, err
	}
	if err := af.identifiable(); err != nil {
		return "", Login{}, err
	}

	// Identity first, so a file that cannot name its account is refused
	// before its token is handed to anything.
	login, err := loginFrom(af, cfg)
	if err != nil {
		return "", Login{}, err
	}
	if af.Tokens.AccessToken == "" {
		return "", Login{}, ErrNoUsableCredential
	}
	return af.Tokens.AccessToken, login, nil
}
