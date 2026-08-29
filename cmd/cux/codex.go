package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/codexstore"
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
	case "list", "ls":
		cmdCodexList(rest)
	case "alias":
		cmdCodexAlias(rest)
	case "remove", "rm":
		cmdCodexRemove(rest)
	case "help", "--help", "-h":
		fmt.Print(codexUsage)
	default:
		fmt.Fprintf(os.Stderr, "cux codex: unknown subcommand %q\n\n%s", args[0], codexUsage)
		os.Exit(2)
	}
}

const codexUsage = `usage: cux codex <command>

  list [--json]        show every managed Codex slot, including broken ones
  alias <slot> [name]  name a slot, or clear its name when name is omitted
  remove <slot>        delete cux's copy of a slot's login

Removing a slot deletes only the directory cux created for it. It never
touches ~/.codex and never logs you out of native Codex.
`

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
	Captured          bool `json:"captured"`
	IdentityVerified  bool `json:"identityVerified"`
	AccessTokenUsable bool `json:"accessTokenUsable"`
	RefreshOwned      bool `json:"refreshOwned"`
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
					RefreshOwned:      e.Slot.Custody.RefreshOwned,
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
			e.Slot.Slot, dashIfEmpty(e.Slot.Alias), dashIfEmpty(e.Slot.Email),
			homeCell(e), custodyCell(e.Slot.Custody))
	}
	_ = w.Flush()

	// Problems go after the table, one line each, naming their slot.
	// Folding them into a column would truncate the only text that says
	// what to do about them.
	for _, e := range entries {
		for _, p := range e.Problems {
			fmt.Fprintf(os.Stderr, "slot %d: %v\n", e.Slot.Slot, p)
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
// not tried the token and has not established that it is the owner —
// and a column that said "ok" would be claiming both.
func custodyCell(c codexstore.Custody) string {
	switch {
	case !c.Captured:
		return "not captured"
	case c.RefreshOwned:
		return "owned"
	case c.AccessTokenUsable:
		return "held, token works"
	case c.IdentityVerified:
		return "held, identity verified"
	default:
		return "held"
	}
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

	// What is about to be destroyed, before it is destroyed. cux's copy
	// of a login is not recoverable from cux, and after the native token
	// has rotated it may not be recoverable at all.
	if !*yes {
		entries, err := codexslots.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex remove: %v\n", err)
			os.Exit(1)
		}
		var found bool
		for _, e := range entries {
			if e.Slot.Slot == slot {
				found = true
				fmt.Printf("This deletes cux's copy of %s (slot %d).\n", dashIfEmpty(e.Slot.Email), slot)
				fmt.Printf("Your own ~/.codex login is not touched.\n")
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "cux codex remove: there is no slot %d\n", slot)
			os.Exit(1)
		}
		fmt.Fprint(os.Stderr, "Remove it? [y/N]: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Println("Nothing was removed.")
			return
		}
	}

	sl, err := codexslots.Remove(slot)
	if err != nil {
		if errors.Is(err, codexslots.ErrHomeNotOurs) {
			// The loud refusal #115 asks for. Nothing was deleted, and
			// the message has to be enough to act on.
			fmt.Fprintf(os.Stderr, "cux codex remove: %v\n", err)
			fmt.Fprintf(os.Stderr, "Nothing was deleted. Inspect the home recorded for slot %d before retrying.\n", slot)
			os.Exit(1)
		}
		if errors.Is(err, codexstore.ErrSlotMissing) {
			fmt.Fprintf(os.Stderr, "cux codex remove: there is no slot %d\n", slot)
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cux codex remove: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Removed slot %d (%s). Your ~/.codex login is unchanged.\n", sl.Slot, dashIfEmpty(sl.Email))
}
