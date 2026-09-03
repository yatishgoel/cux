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
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/yatishgoel/cux/internal/codexlive"
	"github.com/yatishgoel/cux/internal/codexselect"
	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/codexsupervisor"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/task"
)

// `cux codex run` — the command that makes Codex take a turn.
//
// # Why this exists
//
// Until V1 closure cux could enumerate Codex slots, log into them, read
// the threads Codex had written, and start an app-server to watch one.
// It could not ask Codex to do anything. `cux codex` said so plainly:
// "There is no command that makes Codex take a turn." A product whose
// name is Claude AND Codex could only run Claude.
//
// # Why `cux codex run` and not `cux run --provider codex`
//
// `cux run` already means something: run Claude under the wrapper, with
// every unrecognised argument forwarded to the claude binary. Adding a
// --provider flag there would change how an existing command parses its
// arguments, on the path every current user's muscle memory goes
// through, to reach a provider whose runtime is newer and narrower.
//
// So V1 puts the turn where the rest of the Codex vocabulary already
// lives. `cux codex run` is discoverable from `cux codex`, it cannot
// change how `cux` itself behaves, and the two providers stay legible
// as two providers rather than one flag apart. A unified surface is a
// real design question -- what a provider-neutral "run" means when the
// two runtimes differ this much -- and it deserves deciding rather than
// defaulting.
//
// # What it does not do
//
// It does not resume a Codex thread across accounts (#19, UNRUN), does
// not claim any relationship to a Claude session, and reaches the model
// only through the supervisor's typed StartTurn. Raw RPC, login, logout
// and token refresh are not reachable from here.

func cmdCodexRun(args []string) {
	fs := flag.NewFlagSet("cux codex run", flag.ExitOnError)
	slot := fs.Int("slot", 0, "run on this slot; omitted means cux chooses by quota")
	taskID := fs.String("task", "", "record the turn against this task")
	timeout := fs.Duration("timeout", 10*time.Minute, "give up if the turn has not finished")
	quiet := fs.Bool("quiet", false, "print only the model's reply")
	_ = fs.Parse(args)

	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		fmt.Fprint(os.Stderr, "usage: cux codex run [--slot N] [--task <id>] \"<prompt>\"\n\n"+
			"Sends one turn to Codex on a slot cux owns, and prints what it said.\n"+
			"Use -- before a prompt that starts with a dash.\n")
		os.Exit(2)
	}

	// --- which slot -------------------------------------------------------
	//
	// An explicit --slot is obeyed or refused. It is never quietly
	// replaced by another slot: a person who named an account meant that
	// account, and substituting a different one would spend the wrong
	// quota under the wrong identity.
	chosen := *slot
	if chosen <= 0 {
		cands, err := codexsupervisor.Candidates()
		if err != nil {
			fmt.Fprintf(os.Stderr, "cux codex run: %v\n", err)
			os.Exit(1)
		}
		d := codexselect.Select(cands, codexselect.Options{})
		if d.Selected == 0 {
			fmt.Fprintf(os.Stderr, "cux codex run: %v\n\n", d.Err)
			for _, c := range d.Considered {
				fmt.Fprintf(os.Stderr, "  slot %d: %s\n", c.Slot, safe(reasonText(c)))
			}
			fmt.Fprint(os.Stderr, "\nName one explicitly with --slot <n>.\n")
			os.Exit(1)
		}
		chosen = d.Selected
		if !*quiet {
			fmt.Printf("Selected slot %d (%s): %s.\n", d.Selected, safe(d.Pool.String()), d.Reason)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	cwd, _ := os.Getwd()
	sup, err := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: chosen, WorkDir: cwd})
	switch {
	case errors.Is(err, codexsupervisor.ErrSlotNotActive):
		fmt.Fprintf(os.Stderr, "cux codex run: %v\n\n"+
			"Only a slot Codex logged into may run authenticated work. A slot added with\n"+
			"`cux codex add` holds a copy of a login and is never used to authenticate.\n"+
			"Make this one active with `cux codex login --slot %d`.\n", err, chosen)
		os.Exit(1)
	case errors.Is(err, codexsupervisor.ErrSlotBusy):
		fmt.Fprintf(os.Stderr, "cux codex run: %v\n\n"+
			"One authenticated Codex per slot: two would be two writers of one rotating\n"+
			"credential. Stop the other one, or name a different slot.\n", err)
		os.Exit(1)
	case err != nil:
		fmt.Fprintf(os.Stderr, "cux codex run: %v\n", err)
		os.Exit(1)
	}
	defer sup.Stop() //nolint:errcheck

	// --- one thread, one turn --------------------------------------------
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := sup.Client().Call(ctx, "thread/start", map[string]any{}, &started); err != nil {
		fmt.Fprintf(os.Stderr, "cux codex run: starting a thread: %v\n", err)
		os.Exit(1)
	}
	threadID := started.Thread.ID

	if !*quiet {
		fmt.Printf("Codex thread %s on slot %d. This is a new Codex conversation;\n"+
			"no earlier session's memory is in it.\n\n", safe(threadID), sup.Slot().Slot)
	}
	// A task is claimed by the SESSION doing the work, which is why this
	// happens here and not before the thread exists: until Codex has
	// given cux a thread id there is no session to name as the owner.
	//
	// Ownership is compare-and-swap on the version the claim read, so two
	// `cux codex run --task X` racing for one task produce exactly one
	// owner and one clear refusal.
	if *taskID != "" {
		if err := claimForSession(*taskID, threadID); err != nil {
			fmt.Fprintf(os.Stderr, "cux codex run: %v\n", err)
			_ = sup.Stop()
			os.Exit(1)
		}
		if !*quiet {
			fmt.Printf("Claimed task %s for this Codex thread.\n\n", safe(*taskID))
		}
	}

	res, err := sup.StartTurn(ctx, threadID, []map[string]any{{"type": "text", "text": prompt}})
	if err != nil {
		fmt.Fprintf(os.Stderr, "cux codex run: %v\n", err)
		os.Exit(1)
	}
	turnID := res.Turn.ID

	// --- wait for the terminal event -------------------------------------
	//
	// turn/completed is the TERMINAL notification, not the success one:
	// the status carried with it says which. Treating arrival as success
	// would report a refused or errored turn as done.
	status, awaiting := waitForTurn(ctx, sup, turnID)
	if status == "" {
		if awaiting != "" {
			// Codex says so itself, in thread/status/changed. Reporting
			// a timeout instead would send the user looking for a hang
			// that is not there: the turn is waiting for a person.
			//
			// Found by running this command in a directory Codex had not
			// been trusted in: it sat until the timeout with no reason
			// given, while the same command one directory over finished
			// in thirty seconds.
			fmt.Fprintf(os.Stderr, "cux codex run: Codex is waiting for you (%s).\n\n"+
				"It is not stuck. Codex asks before acting in a directory it has not\n"+
				"been trusted in, and cux does not answer for you. Run `codex` here\n"+
				"once and approve, then try again.\n", safe(awaiting))
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "cux codex run: the turn did not finish within %s\n", *timeout)
		os.Exit(1)
	}

	// --- what it said ----------------------------------------------------
	//
	// From the rollout's agent_message records, not from thread/read:
	// a transcript contains cux's own prompt as well as the reply, and
	// printing that back would show the user their own words.
	reply := readAgentMessages(sup.Slot().Slot, threadID)
	if reply == "" {
		fmt.Fprintf(os.Stderr, "cux codex run: the turn ended %s but wrote no message\n", status)
		if status != string(codexlive.PhaseCompleted) {
			os.Exit(1)
		}
		os.Exit(1)
	}
	fmt.Println(strings.TrimSpace(reply))

	if status != string(codexlive.PhaseCompleted) {
		fmt.Fprintf(os.Stderr, "\ncux codex run: the turn ended %s\n", status)
		os.Exit(1)
	}
	if !*quiet {
		fmt.Fprintf(os.Stderr, "\nturn %s %s on slot %d, thread %s\n",
			safe(turnID), status, sup.Slot().Slot, safe(threadID))
	}
}

// claimForSession takes ownership of a task for a Codex thread.
func claimForSession(id, threadID string) error {
	cwd, _ := os.Getwd()
	ts, err := task.OpenFor(cwd)
	if err != nil {
		return err
	}
	t, err := ts.Get(id)
	if err != nil {
		return err
	}
	_, err = ts.Claim(t.ID, t.Version, task.Owner{
		Session: provider.SessionRef{Provider: provider.Codex, ID: threadID},
	})
	return err
}

// waitForTurn blocks until the supervisor's live state says the turn
// reached a terminal phase.
//
// It asks the SUPERVISOR rather than opening its own event source, and
// that is the whole point. The supervisor already consumes the app-server
// stream in its observe loop; a second codexevents.Source on the same
// client is a second consumer of one channel, so each event reaches
// exactly one of them. A turn would then finish, its terminal event would
// go to the supervisor, and this loop would wait until its timeout for
// something it could never see.
//
// That is not hypothetical -- it is how this command was written first,
// and it produced the worst possible failure: `cux codex run` reported
// "the turn did not finish", while the rollout on disk showed the turn
// completed and the model had answered correctly. cux was calling a
// success a timeout, intermittently, depending on which consumer won the
// race.
//
// Returns the phase it ended in, and -- when it never ended -- the reason
// Codex last gave for waiting on a human, if any.
func waitForTurn(ctx context.Context, sup *codexsupervisor.Supervisor, turnID string) (string, string) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var awaiting string
	for {
		if t, ok := sup.Live().Turn(turnID); ok {
			if t.HumanReason != "" {
				awaiting = t.HumanReason
			}
			if t.Phase == codexlive.PhaseAwaitingHuman && awaiting == "" {
				awaiting = "waiting for a person"
			}
			if t.Phase.Terminal() {
				return string(t.Phase), awaiting
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return "", awaiting
		}
	}
}

// readAgentMessages returns what the model said in a thread, and nothing
// else that was written to the rollout.
func readAgentMessages(slot int, threadID string) string {
	entries, err := codexslots.List()
	if err != nil {
		return ""
	}
	var home string
	for _, e := range entries {
		if e.Slot.Slot == slot && e.Present {
			home = e.Home
		}
	}
	if home == "" {
		return ""
	}
	var files []string
	_ = filepath.Walk(filepath.Join(home, "sessions"), func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasSuffix(p, ".jsonl") {
			return nil
		}
		if strings.Contains(filepath.Base(p), threadID) {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	var out strings.Builder
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 0, 1<<20), 8<<20)
		for sc.Scan() {
			var rec struct {
				Type    string `json:"type"`
				Payload struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
				continue
			}
			if rec.Type == "event_msg" && rec.Payload.Type == "agent_message" {
				out.WriteString(rec.Payload.Message)
				out.WriteString("\n")
			}
		}
		fh.Close()
	}
	return out.String()
}
