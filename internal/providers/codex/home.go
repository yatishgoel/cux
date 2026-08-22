package codex

import (
	"os"
	"path/filepath"
)

// EnvHome is Codex's own override for where its state lives.
const EnvHome = "CODEX_HOME"

// Home reports the Codex home cux would inspect, and whether it exists.
//
// One helper, so `~/.codex` appears once in this package rather than in
// every file that wants something out of it — the same discipline
// internal/paths applies to Claude's.
//
// It resolves; it does not create. A missing home means "Codex is not
// configured here", which is a finding. Creating it would make cux the
// author of a directory Codex owns, and would turn an observation into a
// side effect on the one path that is supposed to have none.
//
// An empty CODEX_HOME is treated as unset rather than as the current
// directory: an exported-but-empty variable is a shell accident, and
// reading a user's working directory as their Codex home would be worse
// than reading nothing.
func Home() (path string, exists bool) {
	path = os.Getenv(EnvHome)
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		path = filepath.Join(home, ".codex")
	}
	fi, err := os.Stat(path)
	return path, err == nil && fi.IsDir()
}
