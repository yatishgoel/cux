package main

import (
	"fmt"
	"os"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/claude"
)

// Integration is whatever a provider needs installed on the user's
// machine to work with cux: hooks, slash commands, support files.
//
// # It is optional, and that is the point
//
// A provider with no hook mechanism and no slash commands is a real
// case, and three things used to assume otherwise:
//
//   - setup hard-failed on a hook error, so a user got neither hooks nor
//     commands over something they could have fixed afterwards;
//   - setup printed "installed slash commands" unconditionally, with no
//     data behind the claim;
//   - the launch path nagged "setup is not complete" on every session,
//     forever, for a provider that installs nothing.
//
// The precedent for the right shape was already in the tree: the PATH
// check treats its own failure as a warning and continues.
//
// So Install returns what it DID rather than the caller phrasing it, and
// a provider with nothing to install is expressed by nothing() — which
// reports itself complete, because nothing is missing.
type Integration interface {
	// Install writes what this provider needs, returning what it did and
	// warned about as ONE ordered stream.
	//
	// One stream, not a done-list and a warning-list. Two slices force
	// the caller to print all of one before any of the other, and on a
	// terminal both land on the same tty — so a warning that belongs
	// between two successes appears after both, inverting "here is the
	// problem, here is what happened anyway".
	Install() ([]claude.Line, error)

	// InstallRuntimeOnly writes only what the agent runtime itself
	// reads, for `cux install-hooks`.
	InstallRuntimeOnly() ([]claude.Line, error)

	// Uninstall removes what Install wrote, returning what it removed.
	Uninstall() ([]string, error)

	// Installed reports whether everything this integration writes is
	// present.
	Installed() (bool, error)
}

// printLines writes an install's report: successes to stdout with a
// tick, warnings to stderr with the indent they have always had, in the
// order the integration reported them.
func printLines(lines []claude.Line) {
	warned := false
	for _, l := range lines {
		if !l.Warning {
			fmt.Println("✓ " + l.Text)
			warned = false
			continue
		}
		if !warned {
			fmt.Fprintln(os.Stderr, "  warning:", l.Text)
			warned = true
			continue
		}
		fmt.Fprintln(os.Stderr, "         ", l.Text)
	}
}

// integrationFor picks the integration for a provider.
//
// Fail-closed on an UNKNOWN provider, like every other dispatch. But a
// known provider with nothing to install is not a failure — it is
// nothing(), and the difference between those two answers is the whole
// reason this returns an error rather than a nil interface.
func integrationFor(pctx provider.Context) (Integration, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		return claude.NewIntegration(), nil
	case provider.Codex:
		// Named separately so the answer says what is true: cux knows
		// about Codex and has nothing to install for it. When that stops
		// being true this arm changes; until then a Codex session must
		// not be told its setup is incomplete.
		return nothing{}, nil
	}
	return nil, fmt.Errorf("cux: no integration for provider %q", pctx.Provider)
}

// nothing is the integration of a provider that installs nothing.
//
// Installed reports true, which is not a lie: there is nothing to
// install, so nothing is missing. Reporting false would nag a user
// forever about a setup step that does not exist.
type nothing struct{}

func (nothing) Install() ([]claude.Line, error)            { return nil, nil }
func (nothing) InstallRuntimeOnly() ([]claude.Line, error) { return nil, nil }
func (nothing) Uninstall() ([]string, error)               { return nil, nil }
func (nothing) Installed() (bool, error)                   { return true, nil }
