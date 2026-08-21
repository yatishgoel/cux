package main

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/inulute/cux/internal/atomicfile"
	"github.com/inulute/cux/internal/paths"
)

// switchSlashCommand is the markdown body installed at
// ~/.claude/commands/switch.md. Embedding keeps the binary self-contained
// so `cux setup` works on a freshly downloaded binary with no source tree.
//
//go:embed slashcmd_switch.md
var switchSlashCommand []byte

//go:embed slashcmd_cux_add.md
var cuxAddSlashCommand []byte

//go:embed slashcmd_cux_list.md
var cuxListSlashCommand []byte

//go:embed slashcmd_cux_status.md
var cuxStatusSlashCommand []byte

//go:embed slashcmd_cux_support.md
var cuxSupportSlashCommand []byte

//go:embed slashcmd_cux_switch.md
var cuxSwitchSlashCommand []byte

//go:embed slashcmd_cux_config.md
var cuxConfigSlashCommand []byte

//go:embed slashcmd_cux_remove.md
var cuxRemoveSlashCommand []byte

//go:embed slashcmd_cux_usage_refresh.md
var cuxUsageRefreshSlashCommand []byte

// slashCommands maps each installed file, relative to
// ~/.claude/commands and always slash-separated, to its embedded body.
//
// This is the single source of truth: installSlashCommand writes exactly
// this set and setupSlashCommandPaths verifies exactly this set, so the
// two cannot drift. They had: the installer wrote nine files while the
// verifier checked eight, leaving cux/support.md unverified, so
// `cux setup` could report success with that command missing (#41).
func slashCommands() map[string][]byte {
	return map[string][]byte{
		"switch.md":            switchSlashCommand,
		"cux/add.md":           cuxAddSlashCommand,
		"cux/config.md":        cuxConfigSlashCommand,
		"cux/list.md":          cuxListSlashCommand,
		"cux/remove.md":        cuxRemoveSlashCommand,
		"cux/status.md":        cuxStatusSlashCommand,
		"cux/support.md":       cuxSupportSlashCommand,
		"cux/switch.md":        cuxSwitchSlashCommand,
		"cux/usage-refresh.md": cuxUsageRefreshSlashCommand,
	}
}

// slashCommandPath resolves one slashCommands key to an absolute path.
// The keys are compile-time constants in this file, never user input, so
// there is nothing to sanitise.
//
// FromSlash is belt-and-braces, not load-bearing: filepath.Join already
// cleans, which converts separators on Windows, so the nested "cux/"
// entries would land in a subdirectory either way. It is kept because it
// states the intent at the point the slash-separated keys are consumed.
func slashCommandPath(rel string) string {
	return filepath.Join(paths.ClaudeDir(), "commands", filepath.FromSlash(rel))
}

func installSlashCommand() error {
	for rel, body := range slashCommands() {
		p := slashCommandPath(rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return fmt.Errorf("setup: mkdir %s: %w", filepath.Dir(p), err)
		}
		if err := atomicfile.Write(p, body, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// setupSlashCommandPaths is the set setupInstalled checks for. Derived
// from slashCommands so it is exactly what installSlashCommand wrote.
// Sorted because map iteration order is random and a stable order keeps
// any failure reproducible.
func setupSlashCommandPaths() []string {
	cmds := slashCommands()
	out := make([]string, 0, len(cmds))
	for rel := range cmds {
		out = append(out, slashCommandPath(rel))
	}
	sort.Strings(out)
	return out
}
