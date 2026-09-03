package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/registry"
	"github.com/yatishgoel/cux/internal/task"
	"github.com/yatishgoel/cux/internal/work"
)

// `cux tasks` -- what needs doing, who owns it, and what is stuck.
//
// §35: the questions a user actually has, and a command for each.
// Deliberately not a command per store operation: claiming, blocking
// and heartbeating are things a SESSION does through the library, not
// things a person types.
//
// §37 keeps this separate from `cux memory`. Memory is what the project
// knows; tasks are what is happening. Cross-linked by `cux tasks add
// --from <memory-id>`, and by nothing implicit.

func cmdTasks(args []string) {
	if len(args) == 0 {
		tasksOverview()
		return
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list", "ls":
		tasksList(rest)
	case "show":
		tasksShow(rest)
	case "add":
		tasksAdd(rest)
	case "assign":
		tasksAssign(rest)
	case "release":
		tasksRelease(rest)
	case "cancel":
		tasksCancel(rest)
	case "help", "-h", "--help":
		printTasksHelp()
	default:
		fmt.Fprintf(os.Stderr, "cux tasks: unknown subcommand %q\n\n", sub)
		printTasksHelp()
		os.Exit(2)
	}
}

func printTasksHelp() {
	fmt.Print(`usage: cux tasks [subcommand]

What needs doing in this project, who owns it, and what is stuck.
Tasks belong to the project. In a repository with a remote that means
every worktree sees the same list. A repository with NO remote is
identified by where it sits, so a linked worktree of one is a separate
project (#183).

  cux tasks                     what exists and who owns it
  cux tasks list [--all]        include finished tasks
  cux tasks show <id>           one task, with its history
  cux tasks add "<title>"       create a task
  cux tasks add --from <mem-id> promote a remembered next action
  cux tasks assign <id>         ask cux who should take it
  cux tasks release <id>        give up a stale claim, with a reason
  cux tasks cancel <id>         abandon a task

Ownership is taken by SESSIONS, not by people: a claim identifies the
native Claude session or Codex thread doing the work. ` + "`assign`" + ` recommends
an account; it does not start anything and does not take ownership.

  cux memory                    what the project KNOWS
`)
}

func taskStores() (*task.Store, *memory.Store, work.WorkspaceRef) {
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	ws := work.Workspace(cwd)
	ts, err := task.Open(ws)
	if err != nil {
		fail(err)
	}
	ms, err := memory.Open(ws)
	if err != nil {
		fail(err)
	}
	return ts, ms, ws
}

// reality is what is running on this machine right now.
func reality() task.Reality { return task.RealityFromRegistry(registry.List()) }

// §36: one view, no provider-specific protocol noise.
func tasksOverview() {
	ts, _, ws := taskStores()
	tasks, err := ts.List()
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s\n", ws.Describe())
	if len(tasks) == 0 {
		fmt.Printf("\nNo tasks yet.\n\n  cux tasks add \"fix the retry path\"\n")
		return
	}
	r := reality()

	var finished int
	for _, t := range tasks {
		if t.State.Terminal() {
			finished++
		}
	}

	fmt.Println()
	fmt.Printf("  %-22s %-11s %-9s %s\n", "TASK", "OWNER", "PROVIDER", "STATE")
	for _, t := range tasks {
		if t.State.Terminal() {
			continue
		}
		printTaskRow(t, r)
	}

	if loose := task.UnassignedSessions(tasks, r); len(loose) > 0 {
		// §40: shown, never attached.
		fmt.Println()
		for _, s := range loose {
			fmt.Printf("  %-22s %-11s %-9s %s\n", "—", shortID(s.Session.ID),
				s.Session.Provider, "unassigned session")
		}
	}
	if finished > 0 {
		fmt.Printf("\n  %d finished — cux tasks list --all\n", finished)
	}
	if stale := task.Reconcile(tasks, r); len(stale) > 0 {
		fmt.Println()
		for _, s := range stale {
			fmt.Printf("  %s: %s\n", s.Task.ID, s.Health.Describe())
		}
		fmt.Printf("  Nothing was reassigned. `cux tasks release <id>` if you are sure.\n")
	}
}

func printTaskRow(t task.Task, r task.Reality) {
	owner, prov := "—", "—"
	if t.Owner.Held() {
		owner = shortID(t.Owner.Session.ID)
		prov = string(t.Owner.Session.Provider)
	}
	state := t.State.Describe()
	if t.State == task.StateBlocked {
		state = t.Blocker.Describe()
	}
	if t.Owner.Held() {
		if h := t.OwnerHealth(r); h != task.OwnerHealthy {
			state = h.Describe()
		}
	}
	fmt.Printf("  %-22s %-11s %-9s %s\n", truncate(t.Title, 22), owner, prov, state)
	fmt.Printf("    %s\n", t.ID)
}

// truncate shortens by RUNE, not by byte.
//
// The same trap providers.go's shortID documents: slicing bytes can cut
// a multi-byte rune in half and print a replacement character in the
// middle of a task title.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

func tasksList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	all := fs.Bool("all", false, "include finished tasks")
	asJSON := fs.Bool("json", false, "print as JSON")
	_ = parseInterspersed(fs, args)

	ts, _, _ := taskStores()
	tasks, err := ts.List()
	if err != nil {
		fail(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(tasks); err != nil {
			fail(err)
		}
		return
	}
	r := reality()
	var shown int
	for _, t := range tasks {
		if t.State.Terminal() && !*all {
			continue
		}
		shown++
		printTaskRow(t, r)
	}
	if shown == 0 {
		fmt.Println("Nothing to show.")
	}
}

func tasksShow(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux tasks show <id>"))
	}
	ts, _, _ := taskStores()
	t, err := ts.Get(args[0])
	if err != nil {
		fail(err)
	}
	r := reality()

	fmt.Printf("%s\n\n", t.Title)
	if t.Detail != "" {
		fmt.Printf("  %s\n\n", t.Detail)
	}
	fmt.Printf("  state     %s\n", t.State.Describe())
	if t.Blocker != task.BlockNone {
		fmt.Printf("  blocked   %s", t.Blocker.Describe())
		if t.BlockerDetail != "" {
			fmt.Printf(" — %s", t.BlockerDetail)
		}
		fmt.Println()
	}
	fmt.Printf("  owner     %s\n", t.Owner.Describe())
	if t.Owner.Held() {
		h := t.OwnerHealth(r)
		fmt.Printf("  health    %s\n", h.Describe())
		if !t.Owner.LeaseUntil.IsZero() {
			fmt.Printf("  lease     until %s\n", t.Owner.LeaseUntil.Local().Format("15:04:05"))
		}
		if t.Owner.Account.Email != "" {
			fmt.Printf("  account   %s\n", t.Owner.Account.Email)
		}
	}
	if t.Workspace != "" {
		fmt.Printf("  workspace %s (%s)\n", t.Workspace, intentWord(t.Intent))
	} else {
		fmt.Printf("  workspace unpinned (%s)\n", intentWord(t.Intent))
	}
	if t.WorkID != "" {
		fmt.Printf("  work      %s\n", t.WorkID)
	}
	if t.FromMemory != "" {
		fmt.Printf("  from      remembered next action %s\n", t.FromMemory)
	}
	if len(t.DependsOn) > 0 {
		fmt.Printf("  depends   %s\n", strings.Join(t.DependsOn, ", "))
	}
	if t.Suggested != nil {
		fmt.Printf("\n  suggested %s", t.Suggested.Provider)
		if t.Suggested.Account.Email != "" {
			fmt.Printf(" (%s)", t.Suggested.Account.Email)
		}
		fmt.Printf("\n            %s\n", t.Suggested.Reason)
		fmt.Printf("            a suggestion, not an owner — nothing has been started\n")
	}
	if t.Result != nil {
		fmt.Printf("\n  result    %s\n", resultWord(*t.Result))
		if t.Result.Summary != "" {
			fmt.Printf("            %s\n", t.Result.Summary)
		}
		if t.Result.Head != "" {
			fmt.Printf("            at %s on %s\n", shortID(t.Result.Head), t.Result.Branch)
		}
		if n := len(t.Result.ChangedFiles); n > 0 {
			fmt.Printf("            %d changed file(s), paths only\n", n)
		}
	}
	if len(t.Lineage) > 0 {
		fmt.Printf("\n  sessions\n")
		for _, tr := range t.Lineage {
			fmt.Printf("    %s → %s: %s\n",
				shortID(tr.From.ID), shortID(tr.To.ID), tr.Kind.Describe())
		}
	}
	if len(t.Events) > 0 {
		fmt.Printf("\n  history\n")
		for _, e := range t.Events {
			line := fmt.Sprintf("    %s  %s", e.At.Local().Format("15:04:05"), e.Kind)
			if e.Note != "" {
				line += " (" + e.Note + ")"
			}
			fmt.Println(line)
		}
	}
}

// resultWord keeps §32's distinction visible in the UI. A user must be
// able to see whether cux checked or the agent said so.
func resultWord(r task.Result) string {
	if r.Verified {
		return "verified by cux"
	}
	return "reported by the agent, not verified"
}

func intentWord(i task.Intent) string {
	if i.Writes() {
		return "may write"
	}
	return "read-only"
}

func tasksAdd(args []string) {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	from := fs.String("from", "", "promote this remembered next action into a task")
	workID := fs.String("work", "", "group with other tasks serving one objective")
	workspace := fs.String("workspace", "", "pin to one checkout")
	readOnly := fs.Bool("read-only", false, "this task will not modify the workspace")
	detail := fs.String("detail", "", "optional context")
	rest := parseInterspersed(fs, args)

	ts, ms, _ := taskStores()
	intent := task.IntentWrite
	if *readOnly {
		intent = task.IntentReadOnly
	}

	if *from != "" {
		if len(rest) > 0 {
			fail(errors.New("give a title or --from, not both: a promoted task takes " +
				"its title from the remembered action"))
		}
		t, err := task.Promote(ts, ms, *from, task.PromoteOptions{
			WorkID: *workID, Intent: intent, Workspace: *workspace,
		})
		if err != nil {
			fail(err)
		}
		fmt.Printf("created %s from %s\n  %s\n", t.ID, *from, t.Title)
		fmt.Printf("\nThe remembered action stays open until the task finishes.\n")
		return
	}

	title := strings.TrimSpace(strings.Join(rest, " "))
	if title == "" {
		fail(errors.New("usage: cux tasks add \"<title>\"  |  cux tasks add --from <memory-id>"))
	}
	t, err := ts.Create(task.Task{
		Title: title, Detail: *detail, WorkID: *workID,
		Intent: intent, Workspace: *workspace,
	})
	if err != nil {
		fail(err)
	}
	fmt.Printf("created %s\n  %s\n", t.ID, t.Title)
	if intent.Writes() {
		fmt.Printf("\nMarked as possibly writing. Only one writing task may hold a\ncheckout at a time; use --read-only for an inspection task.\n")
	}
}

// tasksAssign asks policy who should take a task. It starts nothing.
func tasksAssign(args []string) {
	fs := flag.NewFlagSet("assign", flag.ExitOnError)
	pin := fs.String("provider", "", "require this provider")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux tasks assign [--provider claude|codex] <id>"))
	}
	ts, _, _ := taskStores()
	t, err := ts.Get(rest[0])
	if err != nil {
		fail(err)
	}
	all, err := ts.List()
	if err != nil {
		fail(err)
	}
	doc, err := ts.Read()
	if err != nil {
		fail(err)
	}

	in := task.Inputs{Task: t, Tasks: all, Workspaces: doc.Workspaces, Candidates: assignmentCandidates()}
	if *pin != "" {
		id := provider.ID(strings.ToLower(*pin))
		if !id.Known() {
			fail(fmt.Errorf("%q is not a provider cux knows", *pin))
		}
		in.PinnedProvider = id
	}
	d := task.Decide(in)
	fmt.Println(d.Describe())

	if !d.Recommends() {
		return
	}
	if _, err := ts.Suggest(t.ID, task.Suggestion{
		Provider: d.Provider, Account: d.Account, Reason: d.Reason,
		RequiresApproval: d.RequiresApproval,
	}); err != nil {
		fail(err)
	}
	// Said plainly, because the gap between a suggestion and a running
	// session is exactly where a user would otherwise assume cux acted.
	fmt.Printf("\nRecorded as a suggestion. Nothing has been started and nobody owns\n" +
		"the task: a session claims it when it begins work.\n")
}

func tasksRelease(args []string) {
	fs := flag.NewFlagSet("release", flag.ExitOnError)
	reason := fs.String("reason", "", "why (recorded in the task's history)")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux tasks release [--reason ...] <id>"))
	}
	ts, _, _ := taskStores()
	t, err := ts.Get(rest[0])
	if err != nil {
		fail(err)
	}
	if !t.Owner.Held() {
		fail(fmt.Errorf("%s is not owned by anybody", t.ID))
	}
	h := t.OwnerHealth(reality())
	if h.Live() {
		// Refusing rather than warning: the owner is demonstrably there,
		// and releasing would let a second agent start on work that is
		// actively in progress.
		fail(fmt.Errorf("%s is held by %s, which is %s. Releasing it would let another "+
			"session start on work that is in progress", t.ID, t.Owner.Describe(), h.Describe()))
	}
	note := *reason
	if note == "" {
		note = "released by hand; owner was " + string(h)
	}
	got, err := ts.Release(t.ID, t.Version, t.Owner.Session, note)
	if err != nil {
		fail(err)
	}
	fmt.Printf("released %s\n  %s\n\nIt is ready for another session to claim.\n", got.ID, got.Title)
}

func tasksCancel(args []string) {
	fs := flag.NewFlagSet("cancel", flag.ExitOnError)
	reason := fs.String("reason", "", "why")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux tasks cancel [--reason ...] <id>"))
	}
	ts, _, _ := taskStores()
	t, err := ts.Get(rest[0])
	if err != nil {
		fail(err)
	}
	got, err := ts.Cancel(t.ID, t.Version, *reason)
	if err != nil {
		fail(err)
	}
	fmt.Printf("cancelled %s\n  %s\n", got.ID, got.Title)
}

// assignmentCandidates is what policy weighs.
//
// Deliberately conservative for now: cux knows which providers are
// configured, and reports quota as UNKNOWN rather than inventing a
// reading. §22 forbids hidden intuition, and a fabricated quota number
// would be exactly that dressed as a fact.
func assignmentCandidates() []task.Candidate {
	var out []task.Candidate
	for _, id := range provider.All() {
		out = append(out, task.Candidate{
			Provider:  id,
			Available: true,
			Remaining: -1,
			Note:      "quota not consulted by `tasks assign` yet",
		})
	}
	return out
}
