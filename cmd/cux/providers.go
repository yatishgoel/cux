package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/yatishgoel/cux/internal/config"
	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/status"
)

// `cux providers` — a read-only view of what cux knows about each
// provider. Issue #104.
//
// # What this is not
//
// It does not switch, select, or configure anything. Without --refresh
// it reads local files and runs one bounded local probe, and writes
// nothing at all.
//
// # What --refresh actually does, stated plainly
//
// An earlier version of this comment said the command "writes to no
// provider's state". That was FALSE, and review caught it. --refresh
// calls monitor.RefreshAll, and for Claude that path can:
//
//   - refresh an expired OAuth token, which ROTATES Claude's
//     single-use refresh token (creds.RefreshBlob);
//   - write the rotated token to cux's backup (creds.WriteBackup);
//   - write it to Claude's live credential store when the account is
//     the active one (syncLiveIfActive -> creds.WriteLive).
//
// That is the same thing `cux usage refresh` and `cux status` have
// always done — it is how cux polls Claude at all — but a diagnostic
// whose doc claimed otherwise was misleading about the one mechanism
// this codebase is most careful about. The help text says so too.
//
// Codex is genuinely read-only on both paths: its poll is a GET, a 401
// is reported rather than refreshed, and nothing writes to ~/.codex.
//
// # Why --refresh is opt-in
//
// Everything else here comes from reading local files and running one
// bounded local probe. A refresh crosses the network carrying
// credentials and, for Claude, rewrites them. A diagnostic that
// silently did that is surprising, and a person running a diagnostic
// because something is already wrong is exactly the person who should
// not be surprised. The default shows what was last read and says when.
//
// # Why unknown is printed
//
// A provider cux could not inspect prints "unknown", never nothing.
// Absence in a report reads as a confident negative, and the whole
// status model is tri-state to avoid exactly that.

const providersHelp = `usage: cux providers [--json] [--refresh]

  --json      machine-readable output
  --refresh   fetch fresh usage first, then report

              This goes to the network, and for Claude it is the same
              refresh 'cux usage refresh' performs: an expired token is
              renewed, which rotates Claude's refresh token and rewrites
              cux's stored copy. Codex is read-only either way.

              Without it, cached usage is shown with the time it was taken.`

// providersTimeout bounds the LOCAL PROBES — codex.Detect and
// codex.Capabilities — and nothing else. Generous rather than tight:
// the number exists to stop a wedged binary hanging a terminal forever.
//
// It is not the command's total budget, and the first version of this
// comment implied it was. Two things run outside it, both because of
// seams this command does not own:
//
//   - monitor.RefreshAll takes no context at all, so --refresh's Claude
//     half is bounded only by its own internals;
//   - monitor.UsageSource.Poll takes no context either, so the Codex
//     poll builds its own 10s deadline internally.
//
// Filed as #109. Until those seams carry a context, the honest
// statement is the one above: this bounds the probes.
const providersTimeout = 30 * time.Second

// The three things runProviders does that leave this function.
//
// Vars so a test can substitute them. Review showed all three could be
// deleted with the suite still green: --refresh could stop polling Codex
// entirely, stop refreshing Claude entirely, and swallow every refresh
// error, and nothing failed. A renderer test cannot reach any of them,
// and these are the behaviours the command is FOR.
var (
	refreshClaudeUsage = monitor.RefreshAll
	assembleSnapshot   = providerStatus
	assembleWithUsage  = providerStatusWithUsage
)

type providersOptions struct {
	asJSON  bool
	refresh bool
}

// parseProvidersArgs is separate from cmdProviders so the flag grammar
// can be tested without a process exit.
//
// A flag.FlagSet rather than a hand-rolled scan, so this command speaks
// the same grammar as `cux history` and `cux status`: -json and --json,
// --json=true, and the -- terminator all work here because they work
// there. The hand-rolled version refused all of them, and also made
// --help order-dependent — `--help --bogus` exited 0 while
// `--bogus --help` exited 2.
//
// ContinueOnError, not ExitOnError: a parse failure has to come back as
// a value so a test can assert it without the process leaving.
// Unknown arguments are still refused rather than ignored — a
// misspelled --refesh that printed a stale report and said nothing is
// the failure this command exists to avoid.
func parseProvidersArgs(args []string) (providersOptions, bool, error) {
	var opts providersOptions
	fs := flag.NewFlagSet("providers", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // cmdProviders prints the help itself
	fs.BoolVar(&opts.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&opts.refresh, "refresh", false, "fetch fresh usage first")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, true, nil
		}
		return opts, false, err
	}
	if rest := fs.Args(); len(rest) > 0 {
		return opts, false, fmt.Errorf("unexpected argument %q", rest[0])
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
	// The user's configured theme, as cmdList and cmdStatus do. Without
	// this `cux providers` rendered in default ANSI while every other
	// command honoured the setting.
	if cfg, err := config.Load(); err == nil {
		setTheme(cfg.Theme)
	}

	// Claude's reading lives in cux's own cache, so refreshing it is the
	// existing sweep — the same one `cux usage refresh` runs. Its errors
	// are shown rather than swallowed: a refresh that quietly failed and
	// left stale numbers on screen is worse than no refresh.
	var warnings []string
	if opts.refresh && claudeAccountsExist() {
		// Gated on there being Claude accounts, as cmdStatus is. Without
		// the guard a Codex-only user's diagnostic still entered the
		// sweep, which creates cux's data directory and takes the lock
		// for up to ten seconds — so running this while a wrapper
		// session was mid-swap would stall the diagnostic and print a
		// lock warning, for a refresh with nothing to refresh.
		if _, errs := refreshClaudeUsage(); len(errs) > 0 {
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

	// One assembler, one arm. The first version computed the plain
	// snapshot and then threw it away under --refresh, which ran every
	// local codex probe twice — measured at four child invocations
	// instead of two.
	var snap status.Snapshot
	if opts.refresh {
		snap = assembleWithUsage(ctx)
	} else {
		snap = assembleSnapshot(ctx)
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
			installed += "  " + safeText(p.Version)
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

		// Labelled either way. A provider with accounts printed them with
		// no "accounts" line at all while a provider without them printed
		// "accounts none", so the two read as different KINDS of answer
		// rather than the same field with different values.
		if len(p.Accounts) == 0 {
			fmt.Fprintf(w, "   %-16s %snone%s\n", "accounts", colorGray, colorReset)
		} else {
			fmt.Fprintf(w, "   %-16s %d\n", "accounts", len(p.Accounts))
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
		parts = append(parts, safeText(a.Ref.Email))
	}
	if a.Ref.AccountID != "" {
		parts = append(parts, colorGray+"id "+shortID(safeText(a.Ref.AccountID))+colorReset)
	}
	if a.Ref.WorkspaceID != "" {
		parts = append(parts, colorGray+"workspace "+shortID(safeText(a.Ref.WorkspaceID))+colorReset)
	}
	if len(parts) == 0 {
		return colorGray + "(an account naming nobody)" + colorReset
	}
	return strings.Join(parts, "  ")
}

// safeText makes provider-supplied text safe to put on a terminal.
//
// The identity fields it guards are decoded out of Codex's id_token —
// an unsigned, unverified JWT read off disk — and AccountRef.Valid only
// checks that they are non-empty. Review proved an email claim of
// "a\x1b[2J\x1b]0;PWNED\x07b" clearing the screen and setting the window
// title through this renderer, with no --refresh and no codex binary
// involved.
//
// The codex package already treats binary output this way (firstLine,
// "ANSI escapes in that position are terminal injection") — the claims
// path simply bypassed it. Sanitising here rather than at ingest is
// deliberate: the raw bytes are what AccountRef.Key hashes, and
// mangling them at the source would change an account's identity to fix
// a display problem.
func safeText(s string) string {
	const max = 96
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			b.WriteRune('?')
		case unicode.IsControl(r):
			b.WriteRune('?')
		default:
			b.WriteRune(r)
		}
		if b.Len() >= max {
			return b.String() + "…"
		}
	}
	return b.String()
}

// shortID abbreviates by RUNE, not by byte: slicing bytes can cut a
// multi-byte rune in half and emit a replacement character in the
// middle of an identifier.
func shortID(s string) string {
	r := []rune(s)
	if len(r) <= 12 {
		return s
	}
	return string(r[:6]) + "…" + string(r[len(r)-4:])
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
