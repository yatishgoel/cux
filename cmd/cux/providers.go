package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/status"
)

// `cux providers` — a read-only view of what cux knows about each
// provider. Issue #104.
//
// # What this is not
//
// It does not switch, select, or configure anything, and it writes to no
// provider's state. The only thing it can change is cux's own usage
// cache, and only when the caller asks with --refresh.
//
// # Why --refresh is opt-in
//
// Every other field here comes from reading local files and running one
// bounded local probe. A usage reading crosses the network carrying a
// credential. A diagnostic that silently does that is surprising, and a
// person running a diagnostic because something is already wrong is
// exactly the person who should not be surprised. So the default shows
// what was last read and says when, and --refresh is a deliberate act.
//
// # Why unknown is printed
//
// A provider cux could not inspect prints "unknown", never nothing.
// Absence in a report reads as a confident negative, and the whole
// status model is tri-state to avoid exactly that.

const providersHelp = `usage: cux providers [--json] [--refresh]

  --json      machine-readable output
  --refresh   fetch fresh usage first (network); without it, cached usage
              is shown with the time it was taken`

// providersTimeout bounds the local probe and, under --refresh, the
// poll. Generous rather than tight: the number exists to stop a wedged
// binary hanging a terminal forever, not to fail a slow machine.
const providersTimeout = 30 * time.Second

type providersOptions struct {
	asJSON  bool
	refresh bool
}

// parseProvidersArgs is separate from cmdProviders so the flag grammar
// can be tested without a process exit. Unknown arguments are refused
// rather than ignored: a misspelled --refesh that printed a stale report
// and said nothing is the failure this command exists to avoid.
func parseProvidersArgs(args []string) (providersOptions, bool, error) {
	var opts providersOptions
	for _, a := range args {
		switch a {
		case "--json":
			opts.asJSON = true
		case "--refresh":
			opts.refresh = true
		case "-h", "--help":
			return opts, true, nil
		default:
			return opts, false, fmt.Errorf("unknown argument %q", a)
		}
	}
	return opts, false, nil
}

func cmdProviders(args []string) {
	opts, wantHelp, err := parseProvidersArgs(args)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "cux providers: %v\n\n%s\n", err, providersHelp)
		os.Exit(2)
	case wantHelp:
		fmt.Println(providersHelp)
		return
	}
	os.Exit(runProviders(os.Stdout, opts))
}

// runProviders is the whole command with its output redirected, so what
// a user sees is what a test reads.
//
// The exit code reports whether cux could produce a report, not what the
// report says. A provider that is missing, logged out or unreadable is
// an answer — the thing a person ran this to find out — and exiting
// non-zero for it would make `cux providers` unusable in the shell
// pipelines people put diagnostics in.
func runProviders(w io.Writer, opts providersOptions) int {
	// Claude's reading lives in cux's own cache, so refreshing it is the
	// existing sweep — the same one `cux usage refresh` runs. Its errors
	// are shown rather than swallowed: a refresh that quietly failed and
	// left stale numbers on screen is worse than no refresh.
	var warnings []string
	if opts.refresh {
		if _, errs := monitor.RefreshAll(); len(errs) > 0 {
			for _, e := range errs {
				warnings = append(warnings, "usage refresh: "+e.Error())
			}
		}
	}

	// A bounded context, because one arm of this report shells out to
	// the installed Codex binary and the other leaves the machine.
	// CODEXCAP-008 exists so a caller can put a ceiling on a hung probe;
	// a command a person runs when something is already wrong is the
	// caller that most needs to.
	ctx, cancel := context.WithTimeout(context.Background(), providersTimeout)
	defer cancel()

	// One assembler, two arms. Codex is polled only when asked, and the
	// difference is which reporter is built — see status.CodexReporter.
	snap := providerStatus(ctx)
	if opts.refresh {
		snap = providerStatusWithUsage(ctx)
	}

	if opts.asJSON {
		b, err := json.MarshalIndent(viewOf(snap, warnings), "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, "cux providers:", err)
			return 1
		}
		fmt.Fprintln(w, string(b))
		return 0
	}
	printProviders(w, snap, warnings, opts.refresh)
	return 0
}

// The JSON shape.
//
// Built here rather than by tagging the status types, for two reasons.
// Presentation is cmd/cux's business, and every enum in the model is an
// int whose number means nothing to a reader — a report that printed
// `"installed": 1` would be worse than useless.
type snapshotView struct {
	TakenAt   string         `json:"takenAt"`
	Providers []providerView `json:"providers"`
	Warnings  []string       `json:"warnings,omitempty"`
}

type providerView struct {
	Provider       string            `json:"provider"`
	Installed      string            `json:"installed"`
	Version        string            `json:"version,omitempty"`
	Login          string            `json:"login"`
	RuntimeControl string            `json:"runtimeControl"`
	ControlNote    string            `json:"runtimeControlNote,omitempty"`
	Accounts       []accountView     `json:"accounts"`
	Capabilities   map[string]string `json:"probedFeatures,omitempty"`
	Diagnostics    []string          `json:"diagnostics,omitempty"`
}

type accountView struct {
	Provider    string     `json:"provider"`
	AccountID   string     `json:"accountId,omitempty"`
	WorkspaceID string     `json:"workspaceId,omitempty"`
	Email       string     `json:"email,omitempty"`
	Key         string     `json:"key,omitempty"`
	Active      bool       `json:"active"`
	Usage       *usageView `json:"usage,omitempty"`
}

type usageView struct {
	PolledAt    string       `json:"polledAt"`
	AuthExpired bool         `json:"authExpired"`
	Windows     []windowView `json:"windows"`
}

type windowView struct {
	ID          string  `json:"id"`
	Label       string  `json:"label,omitempty"`
	Utilization float64 `json:"utilization"`
	ResetsAt    string  `json:"resetsAt,omitempty"`

	// Role is the window's own word — ignored, decisive,
	// deprioritising — not a boolean.
	//
	// The first version printed `"decides": false` for everything cux
	// has no rule for, which reads as "cux considered this and declined
	// to act on it". Two of the three roles are not that, and Codex's
	// windows are all the third one (CODEXUSAGE-001) precisely because
	// Phase 6 is read-only, which is a fact worth being able to see.
	Role string `json:"role"`
}

func viewOf(s status.Snapshot, warnings []string) snapshotView {
	out := snapshotView{TakenAt: s.TakenAt.Format(time.RFC3339), Warnings: warnings}
	for _, d := range s.Malformed {
		out.Warnings = append(out.Warnings, d.Summary)
	}
	// Never null: a consumer that has to distinguish "no providers" from
	// "the field was missing" is one this command created work for.
	out.Providers = []providerView{}
	for _, p := range s.Providers {
		pv := providerView{
			Provider:       string(p.Provider),
			Installed:      p.Installed.String(),
			Version:        p.Version,
			Login:          p.Login.String(),
			RuntimeControl: p.RuntimeControl.String(),
			ControlNote:    p.ControlNote,
			Accounts:       []accountView{},
		}
		for _, d := range p.Diagnostics {
			pv.Diagnostics = append(pv.Diagnostics, d.Summary)
		}
		if len(p.Capabilities) > 0 {
			pv.Capabilities = map[string]string{}
			for name, support := range p.Capabilities {
				pv.Capabilities[name] = support.String()
			}
		}
		for _, a := range p.Accounts {
			av := accountView{
				Provider:    string(a.Ref.Provider),
				AccountID:   a.Ref.AccountID,
				WorkspaceID: a.Ref.WorkspaceID,
				Email:       a.Ref.Email,
				Active:      a.Active,
			}
			// The key is what keeps two providers' identical-looking
			// accounts apart, so a report that claims they are distinct
			// should show the thing that makes them so.
			if k, err := a.Ref.Key(); err == nil {
				av.Key = string(k)
			}
			if a.Usage != nil {
				uv := &usageView{
					PolledAt:    a.Usage.PolledAt.Format(time.RFC3339),
					AuthExpired: a.Usage.AuthExpired,
					Windows:     []windowView{},
				}
				for _, w := range a.Usage.Windows {
					wv := windowView{
						ID:          w.ID,
						Label:       w.Label,
						Utilization: w.Utilization,
						Role:        w.Role.String(),
					}
					if w.ResetsAt != nil {
						wv.ResetsAt = w.ResetsAt.Format(time.RFC3339)
					}
					uv.Windows = append(uv.Windows, wv)
				}
				av.Usage = uv
			}
			pv.Accounts = append(pv.Accounts, av)
		}
		out.Providers = append(out.Providers, pv)
	}
	return out
}

func printProviders(w io.Writer, s status.Snapshot, warnings []string, refreshed bool) {
	fmt.Fprintf(w, "\n %sas of %s%s\n", colorGray, s.TakenAt.Local().Format("15:04:05"), colorReset)

	for _, p := range s.Providers {
		fmt.Fprintf(w, "\n %s%s%s\n", colorBold, strings.ToUpper(string(p.Provider)), colorReset)

		installed := p.Installed.String()
		if p.Version != "" {
			installed += "  " + p.Version
		}
		fmt.Fprintf(w, "   %-16s %s\n", "installed", installed)
		fmt.Fprintf(w, "   %-16s %s\n", "login", p.Login.String())

		// Never a bare word: "none" on its own tells a reader nothing
		// about what they can do next.
		control := p.RuntimeControl.String()
		if p.ControlNote != "" {
			control += "  " + colorGray + "(" + p.ControlNote + ")" + colorReset
		}
		fmt.Fprintf(w, "   %-16s %s\n", "runtime control", control)

		if len(p.Accounts) == 0 {
			fmt.Fprintf(w, "   %-16s %snone%s\n", "accounts", colorGray, colorReset)
		}
		for _, a := range p.Accounts {
			marker := " "
			if a.Active {
				marker = "*"
			}
			fmt.Fprintf(w, "   %s %s\n", marker, describeAccount(a))
			printAccountUsage(w, a, refreshed)
		}

		if len(p.Capabilities) > 0 {
			names := make([]string, 0, len(p.Capabilities))
			for name := range p.Capabilities {
				names = append(names, name)
			}
			sort.Strings(names)
			fmt.Fprintf(w, "   %s\n", "probed features")
			for _, name := range names {
				fmt.Fprintf(w, "     %-24s %s\n", name, p.Capabilities[name])
			}
		}

		for _, d := range p.Diagnostics {
			fmt.Fprintf(w, "   %s! %s%s\n", colorYellow, d.Summary, colorReset)
		}
	}

	for _, d := range s.Malformed {
		warnings = append(warnings, d.Summary)
	}
	for _, warn := range warnings {
		fmt.Fprintf(w, "\n %s! %s%s\n", colorYellow, warn, colorReset)
	}
	fmt.Fprintln(w)
}

// describeAccount names an account without printing anything secret.
//
// An AccountRef holds four fields and none of them is a credential, so
// this is safe by construction rather than by filtering — but the email
// is the one a person actually recognises, so it leads.
func describeAccount(a status.Account) string {
	parts := []string{}
	if a.Ref.Email != "" {
		parts = append(parts, a.Ref.Email)
	}
	if a.Ref.AccountID != "" {
		parts = append(parts, colorGray+"id "+shortID(a.Ref.AccountID)+colorReset)
	}
	if a.Ref.WorkspaceID != "" {
		parts = append(parts, colorGray+"workspace "+shortID(a.Ref.WorkspaceID)+colorReset)
	}
	if len(parts) == 0 {
		return colorGray + "(an account naming nobody)" + colorReset
	}
	return strings.Join(parts, "  ")
}

func shortID(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:6] + "…" + s[len(s)-4:]
}

func printAccountUsage(w io.Writer, a status.Account, refreshed bool) {
	if a.Usage == nil {
		// Telling someone to run the command they just ran is worse than
		// saying nothing. Found by running this against a real Codex
		// login: the poll returned 401, the reason was printed as a
		// diagnostic two lines below, and this line still told the user
		// to --refresh.
		if refreshed {
			fmt.Fprintf(w, "       %sno usage reading — see the note below%s\n", colorGray, colorReset)
		} else {
			fmt.Fprintf(w, "       %sno usage reading — run `cux providers --refresh`%s\n", colorGray, colorReset)
		}
		return
	}
	if a.Usage.AuthExpired {
		fmt.Fprintf(w, "       %s⚠ the provider rejected this credential%s\n", colorYellow, colorReset)
		return
	}
	if len(a.Usage.Windows) == 0 {
		fmt.Fprintf(w, "       %sread at %s, no windows reported%s\n",
			colorGray, a.Usage.PolledAt.Local().Format("15:04"), colorReset)
		return
	}
	fmt.Fprintf(w, "       %sread at %s%s\n", colorGray, a.Usage.PolledAt.Local().Format("15:04"), colorReset)
	for _, win := range a.Usage.Windows {
		label := win.Label
		if label == "" {
			label = win.ID
		}
		reset := ""
		if win.ResetsAt != nil {
			reset = fmt.Sprintf("  %sresets %s%s",
				colorGray, win.ResetsAt.Local().Format("Mon 15:04"), colorReset)
		}
		fmt.Fprintf(w, "         %-18s %5.1f%%%s\n", label, win.Utilization, reset)
	}
}
