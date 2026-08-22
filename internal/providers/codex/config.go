package codex

import (
	"errors"
	"fmt"

	"github.com/BurntSushi/toml"
)

// Reading the two config.toml settings that gate an identity read.
//
// # Why this uses a real TOML parser
//
// It did not, at first. A line scanner looked proportionate for two
// scalars — until review found it disagreeing with TOML in nine ways,
// four of which let a `keyring` setting through and four of which
// refused a valid config. A rewrite aimed squarely at the first set was
// followed by a second review that found the next nine.
//
// The pattern is the argument. These two keys gate a security decision:
// getting one wrong means cux either reads credentials Codex has moved
// elsewhere, or reports nothing on a working machine. A parser that is
// approximately right is the wrong shape for that, and every round of
// patching bought a smaller error rather than a correct one.

const (
	// storeKey selects where Codex keeps CLI credentials.
	//
	// The name is `cli_auth_credentials_store`, confirmed against the
	// installed binary's own config-struct field list. An earlier note in
	// this repo recorded it as `..._store_mode`, which appears nowhere in
	// the binary — so the gate that used it watched a key that does not
	// exist and protected nobody. That probe had been aimed at the Node
	// shim on PATH rather than the Rust binary it spawns.
	storeKey = "cli_auth_credentials_store"

	// storeFile is the only value that leaves credentials in auth.json.
	// The binary's enum is file, keyring, auto and ephemeral.
	storeFile = "file"

	// forcedWorkspaceKey pins an enterprise deployment to a workspace.
	//
	// Enforced at every load_auth: a stored login outside it makes Codex
	// itself answer "not logged in". cux must reach the same answer, or
	// it reports an account Codex will refuse to use.
	forcedWorkspaceKey = "forced_chatgpt_workspace_id"

	// maxConfigFile bounds the config read, for the reason maxAuthFile
	// gives — which the first version of this code failed to apply here.
	maxConfigFile = 1 << 20
)

// config holds the settings cux reads. Everything else in the file is
// Codex's business.
type config struct {
	store         string
	storeSet      bool
	workspaces    []string
	workspacesSet bool
}

// parseConfig reads config.toml.
//
// A file Codex itself cannot parse is not a file cux will guess about.
// The error deliberately carries no content from it: a config is not a
// credential, but it is the user's, and there is no reason to echo it.
func parseConfig(src string) (config, error) {
	var raw map[string]any
	if _, err := toml.Decode(src, &raw); err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return config{}, fmt.Errorf("codex: config.toml is not valid TOML (line %d)", pe.Position.Line)
		}
		return config{}, errors.New("codex: config.toml is not valid TOML")
	}

	var c config
	// Top level by construction: nested tables decode into sub-maps, so a
	// key of the same name under [auth] is a different key and is not
	// here. That is the whole reason to decode rather than scan lines.
	if v, ok := raw[storeKey]; ok {
		c.storeSet = true
		s, isString := v.(string)
		if !isString {
			return config{}, fmt.Errorf("%w: %s is not a string", ErrCredentialsNotInFile, storeKey)
		}
		c.store = s
	}
	if v, ok := raw[forcedWorkspaceKey]; ok {
		c.workspacesSet = true
		list, err := stringOrList(v)
		if err != nil {
			return config{}, fmt.Errorf("%w: %s %v", ErrWorkspaceNotAllowed, forcedWorkspaceKey, err)
		}
		c.workspaces = list
	}
	return c, nil
}

// stringOrList accepts the two shapes the binary documents for the
// workspace pin: "must be a single workspace ID string or a TOML list of
// strings; comma-separated strings are not supported".
func stringOrList(v any) ([]string, error) {
	switch t := v.(type) {
	case string:
		return []string{t}, nil
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, errors.New("is a list containing something other than a string")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, errors.New("is neither a string nor a list of strings")
	}
}

// credentialsAreInFile refuses when config.toml puts the credentials
// somewhere cux will not read.
//
// The keyring store's save() DELETES auth.json, so a leftover file names
// a login the user has moved off. `auto` and `ephemeral` are refused for
// the same reason: neither promises the file is current.
//
// An absent key means the file store. That is Codex's documented default
// and it is also observable: the machine used for the read-only smoke
// test sets no store key, and its auth.json holds live tokens — which it
// would not if the default were keyring, because that path deletes the
// file.
func (c config) credentialsAreInFile() error {
	if !c.storeSet {
		return nil
	}
	if c.store != storeFile {
		// %q escapes control bytes, so an arbitrary config value cannot
		// repaint the terminal through this message.
		return fmt.Errorf("%w: %s is %q", ErrCredentialsNotInFile, storeKey, c.store)
	}
	return nil
}

// workspaceIsAllowed refuses an account an enterprise policy excludes.
//
// Codex enforces this at every load_auth and silently answers "not
// logged in" for a login outside the pin. Without the same check cux
// would report an account Codex itself will not use.
//
// A pin that is set but empty allows nothing. Reading it as "no pin" is
// the permissive guess, and this is not a setting to be permissive
// about: an admin who writes an empty list has said something, and the
// one thing it cannot mean is "anyone".
func (c config) workspaceIsAllowed(workspace string) error {
	if !c.workspacesSet {
		return nil
	}
	for _, w := range c.workspaces {
		if w != "" && w == workspace {
			return nil
		}
	}
	// The count is safe to state; the pinned ids are not named, and
	// neither is the login's own workspace.
	return fmt.Errorf("%w: this login's workspace is not among the %d %s allows",
		ErrWorkspaceNotAllowed, len(c.workspaces), forcedWorkspaceKey)
}
