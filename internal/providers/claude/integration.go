package claude

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/hookinstall"
	"github.com/yatishgoel/cux/internal/paths"
)

// Claude Code integration: the slash commands and hooks cux installs
// into ~/.claude so that /switch works and the wrapper hears about
// turns.
//
// All of this is optional from the supervisor's point of view. A
// provider with no hook mechanism and no slash commands is a real case,
// and three things used to assume otherwise: setup hard-failed on a hook
// error, printed "installed slash commands" with no data behind it, and
// the launch path nagged "setup is not complete" on every session
// forever. The seam in cmd/cux fixes all three by asking rather than
// assuming; what is here is Claude's answer.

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
// This is the single source of truth: installSlashCommands writes exactly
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

func installSlashCommands() error {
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

// slashCommandPaths is the set Installed checks for. Derived from
// slashCommands so it is exactly what installSlashCommands wrote.
// Sorted because map iteration order is random and a stable order keeps
// any failure reproducible.
func slashCommandPaths() []string {
	cmds := slashCommands()
	out := make([]string, 0, len(cmds))
	for rel := range cmds {
		out = append(out, slashCommandPath(rel))
	}
	sort.Strings(out)
	return out
}

// Line is one thing an install did or warned about, in the order it
// happened.
type Line struct {
	Text    string
	Warning bool
}

// Done reports something that succeeded.
func Done(text string) Line { return Line{Text: text} }

// Warn reports something that did not, without failing the install.
func Warn(text string) Line { return Line{Text: text, Warning: true} }

// Integration installs what Claude Code needs to work with cux: the
// /switch and /cux:* slash commands under ~/.claude/commands, and cux's
// hooks in ~/.claude/settings.json.
type Integration struct{}

// NewIntegration returns Claude's editor-side integration.
func NewIntegration() *Integration { return &Integration{} }

// Install writes the slash commands and the hooks, returning the lines
// `cux setup` prints, in order.
//
// One ordered stream rather than a done-list and a warning-list. Two
// slices force the caller to print all of one before any of the other,
// and on a terminal both land on the same tty — so a PATH warning that
// belongs between the slash-command line and the hook line would appear
// after both, inverting "here is the problem, here is what happened
// anyway". That was a real regression in the first version of this seam.
//
// The lines come from here rather than from the command because a
// provider that installs nothing must print nothing, and a command that
// phrases its own output cannot tell "nothing to do" from "done,
// quietly".
func (i *Integration) Install() ([]Line, error) {
	var out []Line
	if err := installSlashCommands(); err != nil {
		return nil, err
	}
	out = append(out, Done("Installed /switch and /cux:* slash commands under ~/.claude/commands"))

	// The PATH check warns and continues. Hooks are entries in Claude's
	// settings naming `cux`, so an install with cux off PATH is inert
	// rather than wrong — and failing setup over it would leave the user
	// with neither hooks nor commands over something they can fix
	// afterwards.
	if resolved, perr := hookinstall.VerifyOnPATH(); perr != nil {
		out = append(out, Warn(perr.Error()), Warn("hooks will be inert until `cux` is on PATH."))
	} else {
		out = append(out, Done("cux is on PATH: "+resolved))
	}

	changed, err := hookinstall.Install()
	if err != nil {
		return out, err
	}
	if len(changed) == 0 {
		out = append(out, Done("Hooks already installed in ~/.claude/settings.json"))
	} else {
		out = append(out, Done("Installed hooks: "+strings.Join(changed, ", ")))
	}
	return out, nil
}

// InstallRuntimeOnly writes only what the agent runtime itself reads —
// for Claude, the hook entries — and not the slash commands.
//
// It exists because `cux install-hooks` is a separate command from `cux
// setup` with its own wording, and it was the one caller the first
// version of this seam skipped: it kept calling hookinstall directly,
// with the same VerifyOnPATH-then-Install logic written a second time in
// four different strings and a warning indent one space narrower. Two
// spellings of one operation is how they drift.
func (i *Integration) InstallRuntimeOnly() ([]Line, error) {
	var out []Line
	if resolved, perr := hookinstall.VerifyOnPATH(); perr != nil {
		out = append(out, Warn(perr.Error()),
			Warn("hooks installed in settings.json will only work once `cux` is on PATH."))
	} else {
		out = append(out, Done("cux on PATH: "+resolved))
	}
	changed, err := hookinstall.Install()
	if err != nil {
		return out, err
	}
	if len(changed) == 0 {
		out = append(out, Done("All cux hooks already installed in ~/.claude/settings.json."))
	} else {
		out = append(out, Done("Installed/updated hooks in ~/.claude/settings.json: "+strings.Join(changed, ", ")))
	}
	return out, nil
}

// Uninstall removes cux's hook entries. The slash commands are left
// alone, as they always have been — they are inert without the hooks and
// a user who reinstalls should not have to re-add them.
func (i *Integration) Uninstall() ([]string, error) { return hookinstall.Uninstall() }

// Installed reports whether everything this integration writes is
// present.
//
// Hooks first, because a missing hook is the one that stops the
// inline-switch flow working; then every slash command file, checked
// individually. The installer wrote nine files while an earlier verifier
// checked eight, so `cux setup` could report success with one command
// missing (#41) — the two are derived from one table now.
func (i *Integration) Installed() (bool, error) {
	hooksInstalled, err := hookinstall.Installed()
	if err != nil || !hooksInstalled {
		return hooksInstalled, err
	}
	for _, p := range slashCommandPaths() {
		if _, err := os.Stat(p); err != nil {
			if os.IsNotExist(err) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}
