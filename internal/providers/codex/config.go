package codex

import (
	"fmt"
	"strings"
)

// A deliberately small TOML reader.
//
// cux needs two scalars out of config.toml and nothing else, so it reads
// lines rather than taking a TOML dependency. That is a defensible trade
// only if the reader is honest about its limits, because both scalars
// are safety gates and a gate that silently mis-reads is worse than no
// gate at all.
//
// So it handles the constructs that actually change the meaning of a
// line — multi-line strings, quoted keys, comments after a quoted value,
// table headers — and refuses anything it cannot resolve. It never
// guesses.

const (
	// storeKey selects where Codex keeps CLI credentials.
	//
	// The name is `cli_auth_credentials_store`, confirmed against the
	// installed binary's own config-struct field list. An earlier note in
	// this repo recorded it as `..._store_mode`, which appears nowhere in
	// the binary — so the gate that used it was watching a key that does
	// not exist and protected nobody.
	storeKey = "cli_auth_credentials_store"

	// storeFile is the only value that leaves credentials in auth.json.
	// The binary's enum is file | keyring | auto | ephemeral.
	storeFile = "file"

	// forcedWorkspaceKey pins an enterprise deployment to a workspace.
	//
	// Enforced at every load_auth: a stored login outside it makes Codex
	// itself answer "not logged in". cux must reach the same answer, or
	// it reports an account Codex will refuse to use.
	forcedWorkspaceKey = "forced_chatgpt_workspace_id"

	// maxConfigFile bounds the config read.
	//
	// The same reasoning as maxAuthFile, which this originally failed to
	// apply: an unbounded ReadFile on a path the caller does not control
	// is a way for one stray file to take memory.
	maxConfigFile = 1 << 20
)

// assignment is one top-level-or-not key/value line.
type assignment struct {
	key      string
	value    string
	topLevel bool
}

// scanTOML returns every assignment in source order.
//
// Multi-line strings are tracked so their contents cannot be mistaken
// for settings — a `"""` block containing what looks like a table header
// or a key assignment is text, and reading it as configuration is how a
// decoy defeats a gate.
func scanTOML(src string) []assignment {
	var out []assignment
	topLevel := true
	var openDelim string // "" when not inside a multi-line string

	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimRight(raw, "\r")

		if openDelim != "" {
			if i := strings.Index(line, openDelim); i >= 0 {
				openDelim = ""
				line = line[i+len(openDelim):]
			} else {
				continue
			}
		}

		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "[") {
			topLevel = false
			continue
		}

		key, value, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)

		// A value that opens a multi-line string swallows the rest of
		// the block. Record the assignment with what is on this line and
		// let the value parser refuse it — cux needs no multi-line value.
		for _, d := range []string{`"""`, `'''`} {
			if strings.HasPrefix(value, d) && !strings.Contains(value[len(d):], d) {
				openDelim = d
			}
		}

		out = append(out, assignment{
			key:      normalizeKey(key),
			value:    value,
			topLevel: topLevel,
		})
	}
	return out
}

// normalizeKey strips the quotes TOML allows around a bare key.
//
// `"cli_auth_credentials_store"` and `cli_auth_credentials_store` are
// the same key. Comparing raw text treats them as different, which lets
// the quoted spelling walk straight past a gate.
func normalizeKey(k string) string {
	s := strings.TrimSpace(k)
	if len(s) >= 2 {
		if q := s[0]; (q == '"' || q == '\'') && s[len(s)-1] == q {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// tomlString reads a single-line quoted scalar.
//
// A trailing comment is allowed and stripped, but only after the closing
// quote is found — looking for `#` first refuses `= "file"  # default`,
// which is ordinary valid TOML.
func tomlString(v string) (string, bool) {
	s := strings.TrimSpace(v)
	if len(s) < 2 {
		return "", false
	}
	q := s[0]
	if q != '"' && q != '\'' {
		return "", false
	}
	// Escapes would need real unescaping to compare safely, so a value
	// containing one is refused rather than half-read.
	if strings.Contains(s, `\`) {
		return "", false
	}
	end := strings.IndexByte(s[1:], q)
	if end < 0 {
		return "", false
	}
	inner := s[1 : 1+end]
	rest := strings.TrimSpace(s[2+end:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return "", false
	}
	return inner, true
}

// tomlStrings reads a scalar or an inline array of scalars.
//
// forced_chatgpt_workspace_id takes either — the binary says so in its
// own words: "must be a single workspace ID string or a TOML list of
// strings; comma-separated strings are not supported".
func tomlStrings(v string) ([]string, bool) {
	s := strings.TrimSpace(v)
	if !strings.HasPrefix(s, "[") {
		one, ok := tomlString(s)
		if !ok {
			return nil, false
		}
		return []string{one}, true
	}
	end := strings.LastIndexByte(s, ']')
	if end < 0 {
		return nil, false
	}
	if rest := strings.TrimSpace(s[end+1:]); rest != "" && !strings.HasPrefix(rest, "#") {
		return nil, false
	}
	body := strings.TrimSpace(s[1:end])
	if body == "" {
		return nil, true
	}
	var out []string
	for _, part := range strings.Split(body, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		one, ok := tomlString(part)
		if !ok {
			return nil, false
		}
		out = append(out, one)
	}
	return out, true
}

// credentialsAreInFile refuses when config.toml puts the credentials
// somewhere cux will not read.
//
// The keyring store's save() DELETES auth.json, so a leftover file names
// a login the user has moved off. `auto` and `ephemeral` are refused for
// the same reason: neither promises the file is current.
//
// Every unresolvable spelling is refused rather than assumed. The
// asymmetry is deliberate — refusing costs cux saying it does not know,
// guessing wrong costs naming an abandoned account.
func credentialsAreInFile(config string) error {
	for _, a := range scanTOML(config) {
		if a.key != storeKey {
			continue
		}
		if !a.topLevel {
			return fmt.Errorf("%w: %s appears under a table, where cux cannot resolve it",
				ErrCredentialsNotInFile, storeKey)
		}
		mode, ok := tomlString(a.value)
		if !ok {
			return fmt.Errorf("%w: %s is not a plain single-line string",
				ErrCredentialsNotInFile, storeKey)
		}
		if mode != storeFile {
			// %q escapes control bytes, so an arbitrary config value
			// cannot repaint the terminal through this message.
			return fmt.Errorf("%w: %s is %q", ErrCredentialsNotInFile, storeKey, mode)
		}
		// Keep scanning. A later assignment overrides an earlier one, and
		// stopping at the first `= "file"` is how a decoy wins.
	}
	return nil
}

// workspaceIsAllowed refuses an account an enterprise policy excludes.
//
// Codex enforces this at every load_auth and silently answers "not
// logged in" for a login outside the pin. Without the same check cux
// would report an account Codex itself will not use.
func workspaceIsAllowed(config, workspace string) error {
	for _, a := range scanTOML(config) {
		if a.key != forcedWorkspaceKey {
			continue
		}
		if !a.topLevel {
			return fmt.Errorf("%w: %s appears under a table, where cux cannot resolve it",
				ErrWorkspaceNotAllowed, forcedWorkspaceKey)
		}
		allowed, ok := tomlStrings(a.value)
		if !ok {
			return fmt.Errorf("%w: %s is neither a string nor a list of strings",
				ErrWorkspaceNotAllowed, forcedWorkspaceKey)
		}
		if len(allowed) == 0 {
			continue
		}
		for _, w := range allowed {
			if w == workspace {
				return nil
			}
		}
		// The stored workspace is named because it is the user's own
		// identifier, already visible in their config; the pin is not.
		return fmt.Errorf("%w: this login's workspace is not among the %d %s allows",
			ErrWorkspaceNotAllowed, len(allowed), forcedWorkspaceKey)
	}
	return nil
}
