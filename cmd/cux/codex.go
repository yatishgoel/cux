package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/yatishgoel/cux/internal/codexactivate"
	"github.com/yatishgoel/cux/internal/codexcapture"
	"github.com/yatishgoel/cux/internal/codexselect"
	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/codexsupervisor"
	"github.com/yatishgoel/cux/internal/codexthreads"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/provider"
)

// `cux codex` — the managed Codex slots. Issue #115.
//
// Kept under its own verb rather than folded into `cux list` and
// `cux remove`, which are Claude's. The two providers do not have the
// same lifecycle: a Claude account is swapped into place and run, and a
// Codex slot in this phase is a credential cux holds and does not
// launch. Sharing a command would mean one output shape describing two
// different things, and a `remove` whose meaning depends on which
// provider the argument happens to name.
//
// Nothing here launches Codex or touches ~/.codex.
func cmdCodex(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, codexUsage)
		os.Exit(2)
	}
	rest := args[1:]
	switch args[0] {
	case "add":
		cmdCodexAdd(rest)
	case "list", "ls":
		cmdCodexList(rest)
	case "alias":
		cmdCodexAlias(rest)
	case "remove", "rm":
		cmdCodexRemove(rest)
	case "login":
		cmdCodexLogin(args[1:])
	case "run":
		cmdCodexRun(rest)
	case "watch":
		cmdCodexWatch(args[1:])
	case "sessions":
		cmdCodexSessions(args[1:])
	case "ownership":
		cmdCodexOwnership(rest)
	case "help", "--help", "-h":
		fmt.Print(codexUsage)
	default:
		fmt.Fprintf(os.Stderr, "cux codex: unknown subcommand %q\n\n%s", args[0], codexUsage)
		os.Exit(2)
	}
}

const codexUsage = `usage: cux codex <command>

  add [--alias name]   copy your current Codex login into a slot cux owns
  list [--json]        show every managed Codex slot, including broken ones
  alias <slot> [name]  name a slot, or clear its name when name is omitted
  remove <slot>        delete cux's copy of a slot's login
  login --slot <n>     run the official Codex login into a slot's own home
  run [--slot <n>] "<prompt>"
                       send one turn to Codex and print what it said; without
                       --slot, cux picks the slot with the most quota headroom
  watch [--slot <n>]   run an app-server against an active slot and publish its
                       state; without --slot, cux picks the slot with the most
                       quota headroom
  sessions --slot <n>  list the Codex sessions written under a slot's home
  ownership [--json]   show which cux installation owns each account
  ownership --release <account-id>
                       forcibly clear a claim whose owner is unreachable

add HOLDS a copy of your native login: useful for inspection, never used to
authenticate, because the native ~/.codex still owns that rotating token.
login makes a slot ACTIVE by having Codex issue a new grant into the slot's
own home; Codex owns it from then on and cux never holds a refresh token.

watch starts a Codex app-server against an active slot so cux sessions can
show what it is doing. It sends no prompt and starts no turn.

sessions reads the rollout files Codex wrote; it starts nothing and sends
nothing.

run is the one command that sends anything to the model. It starts a NEW
Codex thread every time: cux does not resume a Codex conversation, and a
turn on one slot has no relationship to a session on another slot or to
any Claude session.

Adding copies ~/.codex/auth.json; it never moves it, and you stay logged
in to Codex. Removing deletes only the directory cux created for it.
Neither touches ~/.codex in any other way.
`

// cmdCodexAdd copies the machine's current Codex login into a slot cux
// owns.
//
// What the user is told before it happens is the whole of the honesty
// here. A capture leaves TWO copies of one rotating, single-use refresh
// token on the machine — cux's and Codex's own. cux has not tried the
// token and has not established that it owns the refresh lifecycle, and
// it cannot without spending a single-use credential to find out, which
// is the experiment that logs somebody out.
//
// So the message says what was done and stops there. A line implying
// cux now "manages" the login would be claiming an ownership nobody
// established.
func cmdCodexAdd(args []string) {
	fs := flag.NewFlagSet("cux codex add", flag.ExitOnError)
	alias := fs.String("alias", "", "a short name for this slot")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fmt.Fprint(os.Stderr, "usage: cux codex add [--alias name]\n")
		os.Exit(2)
	}

	res, err := codexcapture.Capture(context.Background(), codexcapture.Options{Alias: *alias})
	if err != nil {
		switch {
		case errors.Is(err, codexcapture.ErrNoNativeLogin):
			fmt.Fprintln(os.Stderr, "cux codex add: there is no Codex login to copy. Run `codex login` first.")
		case errors.Is(err, codexstore.ErrAccountAlreadyManaged):
			fmt.Fprintf(os.Stderr, "cux codex add: %v\n", err)
			fmt.Fprintln(os.Stderr, "Nothing was copied. `cux codex list` shows the slot that already holds it.")
		case errors.Is(err, ownership.ErrOwnedElsewhere):
			// The refusal that only the ownership domain can make, and
			// the one a user has no other way to diagnose: the other
			// installation is somewhere else on this machine.
			fmt.Fprintf(os.Stderr, "cux codex add: %s\n", safe(err.Error()))
			fmt.Fprintln(os.Stderr, "Nothing was copied. Two cux installations holding one rotating Codex")
			fmt.Fprintln(os.Stderr, "token means whichever refreshes first signs the other out, and your")
			fmt.Fprintln(os.Stderr, "native login with it. Use that installation, or remove its slot there.")
			fmt.Fprintln(os.Stderr, "`cux codex ownership` shows the whole picture.")
		case errors.Is(err, ownership.ErrRegistryUnreadable):
			fmt.Fprintf(os.Stderr, "cux codex add: %s\n", safe(err.Error()))
			fmt.Fprintln(os.Stderr, "Nothing was copied. cux refuses rather than guess: a registry it cannot")
			fmt.Fprintln(os.Stderr, "read may already name an owner. `cux codex ownership` shows where it is.")
		default:
			fmt.Fprintf(os.Stderr, "cux codex add: %s\n", safe(err.Error()))
		}
		os.Exit(1)
	}

	fmt.Printf("Copied %s into slot %d.\n", safe(dashIfEmpty(res.Slot.Email)), res.Slot.Slot)
	fmt.Printf("Your ~/.codex login is untouched and you are still signed in there.\n")
	fmt.Printf("\ncux now holds a COPY of a token that Codex rotates. If Codex refreshes it,\n")
	fmt.Printf("this copy stops working — cux has not tried it and does not claim to own it.\n")
	fmt.Printf("Remove the copy at any time with `cux codex remove %d`.\n", res.Slot.Slot)
}

// slotJSON is the shape `--json` prints. Deliberately explicit rather
// than marshalling codexslots.Entry: this is a user-facing contract, and
// an internal field renamed later must not silently change it.
type slotJSON struct {
	Slot        int      `json:"slot"`
	Alias       string   `json:"alias,omitempty"`
	Email       string   `json:"email"`
	AccountID   string   `json:"accountId"`
	WorkspaceID string   `json:"workspaceId,omitempty"`
	Home        string   `json:"home"`
	Present     bool     `json:"present"`
	Custody     custody  `json:"custody"`
	Problems    []string `json:"problems,omitempty"`
}

// custody is the four facts, printed as four facts. Collapsing them to
// one "ok" is what makes a holder look like an owner.
type custody struct {
	Captured          bool   `json:"captured"`
	IdentityVerified  bool   `json:"identityVerified"`
	AccessTokenUsable bool   `json:"accessTokenUsable"`
	LoginOrigin       string `json:"loginOrigin,omitempty"`
	RefreshAuthority  string `json:"refreshAuthority,omitempty"`
	// Active is the derived answer, emitted alongside the facts it is
	// derived from. A consumer that recomputed it from loginOrigin and
	// refreshAuthority would be reimplementing the rule that decides
	// whether a credential may be used, in a language cux does not
	// control.
	Active bool `json:"active"`
}

func cmdCodexList(args []string) {
	fs := flag.NewFlagSet("cux codex list", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print as JSON")
	_ = fs.Parse(args)

	entries, err := codexslots.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex list: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		out := make([]slotJSON, 0, len(entries))
		for _, e := range entries {
			row := slotJSON{
				Slot: e.Slot.Slot, Alias: e.Slot.Alias, Email: e.Slot.Email,
				AccountID: e.Slot.AccountID, WorkspaceID: e.Slot.WorkspaceID,
				Home: e.Home, Present: e.Present,
				Custody: custody{
					Captured:          e.Slot.Custody.Captured,
					IdentityVerified:  e.Slot.Custody.IdentityVerified,
					AccessTokenUsable: e.Slot.Custody.AccessTokenUsable,
					LoginOrigin:       string(e.Slot.Custody.Origin),
					RefreshAuthority:  string(e.Slot.Custody.Authority),
					Active:            e.Slot.Custody.Active(),
				},
			}
			for _, p := range e.Problems {
				row.Problems = append(row.Problems, p.Error())
			}
			out = append(out, row)
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex list: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		return
	}

	if len(entries) == 0 {
		fmt.Println("No Codex accounts are managed by cux.")
		return
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SLOT\tALIAS\tEMAIL\tHOME\tCUSTODY")
	for _, e := range entries {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n",
			e.Slot.Slot, safe(dashIfEmpty(e.Slot.Alias)), safe(dashIfEmpty(e.Slot.Email)),
			safe(homeCell(e)), custodyCell(e.Slot.Custody))
	}
	_ = w.Flush()

	// Problems go after the table, one line each, naming their slot.
	// Folding them into a column would truncate the only text that says
	// what to do about them.
	for _, e := range entries {
		for _, p := range e.Problems {
			fmt.Fprintf(os.Stderr, "slot %d: %s\n", e.Slot.Slot, safe(p.Error()))
		}
	}
}

func homeCell(e codexslots.Entry) string {
	if e.Home == "" {
		return "unusable"
	}
	if !e.Present {
		return "missing"
	}
	return e.Slot.Home
}

// custodyCell says what cux established, never more.
//
// "held" rather than "ok" or "owned" on purpose. After a capture there
// are two copies of one rotating refresh token on the machine, cux has
// not tried the token, and the OWNER of that token is still the native
// home — a column that said "ok" would be claiming otherwise.
//
// "active" is the one word that means authenticated work is allowed,
// and only a slot Codex logged into gets it. Phase 9 separated the two
// because before it they were both just "managed".
func custodyCell(c codexstore.Custody) string {
	switch {
	case !c.Captured:
		return "not captured"
	case c.Active():
		return "active"
	case c.Authority == codexstore.AuthorityConflicted:
		return "held, refresh authority unclear"
	case c.Origin == codexstore.OriginLoggedInSlot:
		// Logged in but not active: identity unverified, or an
		// activation that did not finish. Not "active", and not a bare
		// "held" either, because the difference matters to whoever has
		// to fix it.
		return "held, login incomplete"
	case c.AccessTokenUsable:
		return "held, token works"
	case c.IdentityVerified:
		return "held, identity verified"
	default:
		return "held"
	}
}

// safe strips the control characters that would let a hostile
// accounts.json forge terminal output.
//
// The store is the declared hostile input for this command, and email,
// alias and home are not checked for control characters. Review used an
// email holding an escape sequence to forge a "Removed slot 1. Your
// ~/.codex login is unchanged." line INSIDE the confirmation prompt,
// and a home holding a newline to forge an extra table row. A user
// cannot make a safe decision from a screen the file can write on.
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r // the tabwriter's own separator
		}
		if unicode.IsControl(r) {
			return '\uFFFD'
		}
		return r
	}, s)
}

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func cmdCodexAlias(args []string) {
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprint(os.Stderr, "usage: cux codex alias <slot> [name]\n")
		os.Exit(2)
	}
	slot, err := strconv.Atoi(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex alias: %q is not a slot number\n", args[0])
		os.Exit(2)
	}
	var name string
	if len(args) == 2 {
		name = args[1]
	}
	if err := codexslots.SetAlias(slot, name); err != nil {
		fmt.Fprintf(os.Stderr, "cux codex alias: %v\n", err)
		os.Exit(1)
	}
	if name == "" {
		fmt.Printf("Slot %d no longer has an alias.\n", slot)
		return
	}
	fmt.Printf("Slot %d is now %q.\n", slot, name)
}

func cmdCodexRemove(args []string) {
	fs := flag.NewFlagSet("cux codex remove", flag.ExitOnError)
	yes := fs.Bool("yes", false, "do not ask for confirmation")
	_ = fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprint(os.Stderr, "usage: cux codex remove [--yes] <slot>\n")
		os.Exit(2)
	}
	slot, err := strconv.Atoi(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex remove: %q is not a slot number\n", fs.Arg(0))
		os.Exit(2)
	}

	// expect carries the account the user was SHOWN into the locked
	// removal, so a slot that changed while they were reading is
	// refused rather than deleted.
	var expect string

	// What is about to be destroyed, before it is destroyed. cux's copy
	// of a login is not recoverable from cux, and after the native token
	// has rotated it may not be recoverable at all.
	if !*yes {
		entries, err := codexslots.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex remove: %v\n", err)
			os.Exit(1)
		}
		var matches []codexslots.Entry
		for _, e := range entries {
			if e.Slot.Slot == slot {
				matches = append(matches, e)
			}
		}
		if len(matches) == 0 {
			fmt.Fprintf(os.Stderr, "cux codex remove: there is no slot %d\n", slot)
			os.Exit(1)
		}
		if len(matches) > 1 {
			// Never offer to delete one of several things by a name that
			// does not distinguish them. An earlier version printed a
			// paragraph per match, asked once, and deleted whichever was
			// first in the file.
			fmt.Fprintf(os.Stderr, "cux codex remove: %s records slot %d %d times, so that number does not name one account:\n",
				"accounts.json", slot, len(matches))
			for _, m := range matches {
				fmt.Fprintf(os.Stderr, "  %s (home %s)\n", safe(dashIfEmpty(m.Slot.Email)), safe(dashIfEmpty(m.Slot.Home)))
			}
			fmt.Fprintln(os.Stderr, "Nothing was deleted. Give each record its own slot number first.")
			os.Exit(1)
		}
		expect = matches[0].Slot.AccountID
		fmt.Printf("This deletes cux's copy of %s (slot %d).\n", safe(dashIfEmpty(matches[0].Slot.Email)), slot)
		fmt.Printf("Your own ~/.codex login is not touched.\n")
		fmt.Fprint(os.Stderr, "Remove it? [y/N]: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Println("Nothing was removed.")
			return
		}
	}

	sl, err := codexslots.Remove(slot, expect)
	if codexslots.Removed(err) && err != nil {
		// The credential IS gone. Reporting this as a failed removal is
		// what review caught: the user was told nothing happened about
		// an irreversible act.
		fmt.Printf("Removed slot %d (%s). Your ~/.codex login is unchanged.\n", sl.Slot, safe(dashIfEmpty(sl.Email)))
		fmt.Fprintf(os.Stderr, "\nwarning: %v\n", safe(err.Error()))
		fmt.Fprintln(os.Stderr, "The copy is deleted. The stale claim clears itself the next time any")
		fmt.Fprintln(os.Stderr, "cux checks it, or immediately with `cux codex ownership --release`.")
		return
	}
	if err != nil {
		if errors.Is(err, codexslots.ErrHomeNotOurs) {
			// The loud refusal #115 asks for. Nothing was deleted, and
			// the message has to be enough to act on.
			fmt.Fprintf(os.Stderr, "cux codex remove: %s\n", safe(err.Error()))
			fmt.Fprintf(os.Stderr, "Nothing was deleted. Inspect the home recorded for slot %d before retrying.\n", slot)
			os.Exit(1)
		}
		if errors.Is(err, codexstore.ErrSlotMissing) {
			fmt.Fprintf(os.Stderr, "cux codex remove: there is no slot %d\n", slot)
			os.Exit(1)
		}
		if errors.Is(err, codexslots.ErrSlotChanged) || errors.Is(err, codexstore.ErrSlotAmbiguous) {
			fmt.Fprintf(os.Stderr, "cux codex remove: %s\n", safe(err.Error()))
			fmt.Fprintln(os.Stderr, "Nothing was deleted. Run `cux codex list` and try again.")
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cux codex remove: %s\n", safe(err.Error()))
		os.Exit(1)
	}
	fmt.Printf("Removed slot %d (%s). Your ~/.codex login is unchanged.\n", sl.Slot, safe(dashIfEmpty(sl.Email)))
}

// cmdCodexOwnership shows who owns what, and says plainly how far the
// guarantee reaches.
//
// The scope line is not decoration. cux can prevent two managed owners
// for one OS user on one machine; it cannot see another user's domain,
// another machine, or a tree copied to one. Printing the guarantee is
// the difference between a user knowing that and assuming otherwise.
func cmdCodexOwnership(args []string) {
	fs := flag.NewFlagSet("cux codex ownership", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print as JSON")
	release := fs.String("release", "", "forcibly release the claim on this account id")
	_ = fs.Parse(args)

	dir, scope, err := ownership.Domain()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex ownership: %v\n", err)
		os.Exit(1)
	}
	// The header goes out BEFORE List is consulted.
	//
	// It used to come after, so a registry cux could not read produced
	// an error naming no file and no path — while the `add` refusal
	// told the user "`cux codex ownership` shows where it is", which
	// was provably false because that command failed the same way.
	// Review caught it. The domain path is the one thing a user needs
	// in exactly that situation.
	if !*asJSON {
		fmt.Printf("Ownership domain: %s\n", safe(dir))
		fmt.Printf("Guarantee:        %s\n\n", scope.Guarantee())
	}

	if *release != "" {
		forceRelease(dir, *release)
		return
	}

	claims, err := ownership.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex ownership: %v\n", safe(err.Error()))
		fmt.Fprintf(os.Stderr, "\nThe registry is %s.\n", filepath.Join(dir, "ownership.json"))
		fmt.Fprintln(os.Stderr, "cux refuses to guess: a registry it cannot read may already name an owner.")
		os.Exit(1)
	}

	if *asJSON {
		b, err := json.MarshalIndent(struct {
			Domain    string            `json:"domain"`
			Scope     string            `json:"scope"`
			Guarantee string            `json:"guarantee"`
			Claims    []ownership.Claim `json:"claims"`
		}{dir, scope.String(), scope.Guarantee(), claims}, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex ownership: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		return
	}

	if len(claims) == 0 {
		fmt.Println("No account is owned by any cux installation in this domain.")
	} else {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "PROVIDER\tACCOUNT\tWORKSPACE\tSLOT\tOWNING CUX ROOT\tHOST")
		for _, c := range claims {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n",
				safe(string(c.Provider)), safe(c.AccountID), safe(dashIfEmpty(c.WorkspaceID)),
				c.Slot, safe(c.Root), safe(c.Host))
		}
		_ = w.Flush()
	}
	fmt.Printf("\ncux cannot see another OS user's domain, another machine, or a cux tree\ncopied to one. Ownership does not travel inside ~/.cux.\n")
}

// forceRelease is the way out of a state cux refuses to resolve itself.
//
// Every other refusal here is fail-closed on purpose: an owner cux
// cannot read is an owner, not an absence, because the alternative is
// that an unmounted volume silently frees somebody else's credential.
// The cost of that choice is that a user CAN reach a claim nothing will
// clear — an owning root on a volume that is never coming back — and
// review found no escape hatch at all. This is it.
//
// Loud, explicit, and never automatic. It prints what it removed and
// what that now permits, because the whole point of the claim was to
// stop two installations holding one rotating token, and overriding it
// is the user taking that risk knowingly.
func forceRelease(dir, accountID string) {
	c := ownership.Claim{Provider: provider.Codex, AccountID: accountID}
	removed, found, dropped, err := ownership.ForceRelease(c)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex ownership: %v\n", safe(err.Error()))
		fmt.Fprintf(os.Stderr, "\nThe registry is %s. If it cannot be read, no claim can be\nreleased through cux; inspect that file directly.\n",
			filepath.Join(dir, "ownership.json"))
		os.Exit(1)
	}
	if !found {
		if dropped > 0 {
			fmt.Printf("Dropped %d unreadable claim(s). No claim on account %s.\n", dropped, safe(accountID))
			return
		}
		fmt.Fprintf(os.Stderr, "cux codex ownership: no claim on account %s\n", safe(accountID))
		os.Exit(1)
	}
	if dropped > 0 {
		fmt.Printf("Dropped %d claim(s) cux could not parse; a claim it cannot read is one\nit could never honour either.\n\n", dropped)
	}
	fmt.Printf("Released the claim on %s, held by %s.\n",
		safe(removed.AccountID), safe(removed.Root))
	fmt.Printf("\nIf that installation still holds a copy of this login, TWO copies of one\n")
	fmt.Printf("rotating token now exist. Whichever refreshes first signs the other out,\n")
	fmt.Printf("and your native ~/.codex login with it. Remove the slot there if it is\nstill reachable.\n")
}

// cmdCodexSessions lists a managed slot's Codex sessions.
//
// # Why this reads files instead of asking a server
//
// 8G established that thread/list and thread/loaded/list answer
// different questions: one is what a running app-server holds in
// memory, the other is what is on disk. This reads the disk, and the
// choice is a safety one, not a convenience one.
//
// Starting an app-server against a home that holds a REAL credential
// has not been shown to leave that credential alone. Codex's refresh
// tokens rotate and are single-use, so a server that refreshed on
// startup would invalidate the token the native ~/.codex still holds --
// logging the user out of their own Codex, with cux's copy the only
// survivor. Proving it does not happen means doing it once against a
// real credential, which is the experiment that causes the harm it is
// testing for.
//
// So there is no --live flag, and there is no `cux codex run`. What
// cux can do safely with a managed home today is read what Codex
// already wrote there.
func cmdCodexSessions(args []string) {
	fs := flag.NewFlagSet("cux codex sessions", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	slot := fs.Int("slot", 0, "which managed slot to read")
	_ = fs.Parse(args)

	if *slot <= 0 {
		fmt.Fprint(os.Stderr, "usage: cux codex sessions --slot <n> [--json]\n\n"+
			"There is no default. cux reads the home of the slot you name and never\n"+
			"the native ~/.codex, which is not cux's to enumerate.\n")
		os.Exit(2)
	}

	entries, err := codexslots.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex sessions: %v\n", err)
		os.Exit(1)
	}
	var home string
	for _, e := range entries {
		if e.Slot.Slot == *slot {
			if !e.Present {
				fmt.Fprintf(os.Stderr, "cux codex sessions: slot %d has no home on disk\n", *slot)
				os.Exit(1)
			}
			home = e.Home
		}
	}
	if home == "" {
		fmt.Fprintf(os.Stderr, "cux codex sessions: there is no slot %d\n", *slot)
		os.Exit(1)
	}

	rollouts, readErr := codexthreads.Rollouts(home)
	// A partial answer is printed AND reported. Printing nothing because
	// one file is corrupt loses the other four hundred; printing them
	// silently tells the reader a number that is not the truth.
	if readErr != nil {
		fmt.Fprintf(os.Stderr, "cux codex sessions: %v\n", readErr)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		out := make([]map[string]any, 0, len(rollouts))
		for _, r := range rollouts {
			out = append(out, map[string]any{
				"id": r.ID, "path": r.Path, "cwd": r.CWD,
				"originator": r.Originator, "cliVersion": r.CLIVersion,
				"startedAt": r.Started.Format(time.RFC3339),
			})
		}
		if err := enc.Encode(map[string]any{"slot": *slot, "source": "rollouts-on-disk", "sessions": out}); err != nil {
			fmt.Fprintf(os.Stderr, "cux codex sessions: %v\n", err)
			os.Exit(1)
		}
		if readErr != nil {
			os.Exit(1)
		}
		return
	}

	if len(rollouts) == 0 {
		fmt.Printf("slot %d has no Codex sessions on disk\n", *slot)
		if readErr != nil {
			os.Exit(1)
		}
		return
	}
	for _, r := range rollouts {
		when := "unknown time"
		if !r.Started.IsZero() {
			when = r.Started.Local().Format("2006-01-02 15:04")
		}
		fmt.Printf("%s  %s  %s  %s\n", r.ID, when, r.Originator, r.CWD)
	}
	// Said every time, because the number above is the on-disk count and
	// a reader has no way to know that a live app-server would answer a
	// different question.
	fmt.Printf("\n%d session(s) Codex wrote under slot %d. These are rollouts on disk;\n"+
		"a running Codex may hold threads that have not been written yet.\n", len(rollouts), *slot)
	if readErr != nil {
		os.Exit(1)
	}
}

// cmdCodexLogin runs the official Codex login against a slot's own home.
//
// # Why this is a login and not a promotion
//
// `cux codex add` copies the machine's native auth.json. That copy is a
// SECOND holder of a rotating, single-use refresh token whose owner is
// the native home; Codex rotates whichever home refreshes first and
// writes the new token only there. Promoting the copy to "active" would
// authorise authenticated work on a credential that can sign the user
// out of their own Codex.
//
// So activation issues a NEW grant. cux sets CODEX_HOME and runs the
// official `codex login`; Codex performs the authorization_code
// exchange, writes the result into that home, and owns its rotation
// from then on. cux implements no OAuth and never holds a refresh
// token. See docs/adr/codex-refresh-custody.md.
func cmdCodexLogin(args []string) {
	fs := flag.NewFlagSet("cux codex login", flag.ExitOnError)
	slot := fs.Int("slot", 0, "which managed slot to log in")
	device := fs.Bool("device-auth", false, "use the device-code flow instead of a browser")
	_ = fs.Parse(args)

	if *slot <= 0 {
		fmt.Fprint(os.Stderr, "usage: cux codex login --slot <n> [--device-auth]\n\n"+
			"There is no default. cux logs in to the home of the slot you name and\n"+
			"never the native ~/.codex, which is not cux's to log in or out.\n")
		os.Exit(2)
	}

	entries, err := codexslots.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex login: %v\n", err)
		os.Exit(1)
	}
	var found bool
	for _, e := range entries {
		if e.Slot.Slot == *slot {
			found = true
			// Said BEFORE the browser opens, because afterwards the
			// user has already decided. The account name is the thing
			// they need to check: logging in as somebody else is
			// refused, and a refusal after an interactive login is a
			// wasted trip.
			fmt.Printf("Logging Codex in to slot %d (%s).\n", *slot, safe(describeSlot(e.Slot)))
			fmt.Printf("Codex writes the login into %s and owns it from then on.\n", safe(e.Home))
			fmt.Print("Your ~/.codex is not read, written or logged out.\n\n")
		}
	}
	if !found {
		fmt.Fprintf(os.Stderr, "cux codex login: there is no slot %d\n", *slot)
		os.Exit(1)
	}

	res, err := codexactivate.Activate(context.Background(), codexactivate.Options{
		Slot: *slot, DeviceCode: *device,
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	})
	switch {
	case errors.Is(err, codexactivate.ErrAlreadyActive):
		fmt.Fprintf(os.Stderr, "cux codex login: slot %d is already active.\n"+
			"Logging in again would issue a second grant and orphan the first.\n", *slot)
		os.Exit(1)
	case errors.Is(err, codexactivate.ErrIdentityChanged):
		fmt.Fprintf(os.Stderr, "cux codex login: %v\n\n"+
			"Nothing was changed. cux will not quietly repoint a slot at a different\n"+
			"account: every session, usage reading and ownership claim recorded for\n"+
			"this slot names the old one.\n", err)
		os.Exit(1)
	case err != nil:
		fmt.Fprintf(os.Stderr, "cux codex login: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("\nSlot %d is active. Codex owns this login and its refresh; cux owns the directory.\n",
		res.Slot.Slot)
}

// describeSlot names a slot for a human without printing anything
// secret. Alias, email and account id are identifiers, not credentials.
func describeSlot(s codexstore.Slot) string {
	switch {
	case s.Alias != "":
		return s.Alias
	case s.Email != "":
		return s.Email
	default:
		return s.AccountID
	}
}

// reasonText renders why a candidate was not selected.
func reasonText(c codexselect.Considered) string {
	if c.CollapsedInto != 0 {
		return fmt.Sprintf("same account as slot %d, so the same quota", c.CollapsedInto)
	}
	if c.Eligible == codexselect.EligibleYes {
		return "eligible"
	}
	return string(c.Eligible)
}

// cmdCodexWatch runs a cux-owned Codex app-server against an active
// slot and publishes what it is doing.
//
// # Why this exists and status does not do it
//
// Phase 10 needed a real production consumer of the event and watchdog
// state, and the registry is one: `cux sessions` reads it, and so does
// `cux attach`. But something has to CREATE the runtime whose state
// gets published, and it must not be a read command — a status that
// silently started a process, authenticated, or spent quota would be a
// status nobody could trust to be free.
//
// So the operation is explicit and it is the one the user asked for.
// It starts the runtime, observes it, and stops on interrupt. It sends
// no turn: there is no `cux codex run`, and this is not one.
func cmdCodexWatch(args []string) {
	fs := flag.NewFlagSet("cux codex watch", flag.ExitOnError)
	slot := fs.Int("slot", 0, "which active slot to run; omitted means cux chooses")
	_ = fs.Parse(args)

	// No --slot means cux chooses. This is the production consumer of
	// the selector: the decision is made here, printed, and acted on.
	chosen := *slot
	if chosen <= 0 {
		cands, err := codexsupervisor.Candidates()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex watch: %v\n", err)
			os.Exit(1)
		}
		d := codexselect.Select(cands, codexselect.Options{})
		if d.Selected == 0 {
			fmt.Fprintf(os.Stderr, "cux codex watch: %v\n\n", d.Err)
			// Every candidate and why, because "no eligible slot" on
			// its own is unactionable and the reasons differ per slot.
			for _, c := range d.Considered {
				fmt.Fprintf(os.Stderr, "  slot %d: %s\n", c.Slot, safe(reasonText(c)))
			}
			fmt.Fprint(os.Stderr, "\nName one explicitly with --slot <n>.\n")
			os.Exit(1)
		}
		chosen = d.Selected
		fmt.Printf("Selected slot %d (%s): %s.\n", d.Selected, safe(d.Pool.String()), d.Reason)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sup, err := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: chosen})
	switch {
	case errors.Is(err, codexsupervisor.ErrSlotNotActive):
		fmt.Fprintf(os.Stderr, "cux codex watch: %v\n\n"+
			"Only a slot Codex logged into may run authenticated work. Make one with\n"+
			"`cux codex login --slot %d`.\n", err, chosen)
		os.Exit(1)
	case errors.Is(err, codexsupervisor.ErrSlotBusy):
		fmt.Fprintf(os.Stderr, "cux codex watch: %v\n\n"+
			"One authenticated Codex per slot: two would be two writers of one rotating\n"+
			"credential. Stop the other one, or watch a different slot.\n", err)
		os.Exit(1)
	case err != nil:
		fmt.Fprintf(os.Stderr, "cux codex watch: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Watching slot %d (%s). It appears in `cux sessions` while this runs.\n",
		sup.Slot().Slot, safe(describeSlot(sup.Slot())))
	fmt.Print("Nothing is sent to the model. Press Ctrl-C to stop.\n\n")

	// A slow tick, because nothing here needs to be quick: the
	// supervisor publishes on its own, and this loop exists to show the
	// user that something is happening.
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Println("\nStopping.")
			if err := sup.Stop(); err != nil {
				fmt.Fprintf(os.Stderr, "cux codex watch: stopping: %v\n", err)
				os.Exit(1)
			}
			return
		case <-tick.C:
			h := sup.Health()
			line := string(h.Health)
			if h.Reason != "" {
				line += " — " + h.Reason
			}
			fmt.Printf("%s\n", safe(line))
		}
	}
}
