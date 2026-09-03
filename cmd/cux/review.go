package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/integrate"
	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/task"
	"github.com/yatishgoel/cux/internal/work"
)

// `cux review` -- is this work ready to propose, and why not?
//
// §50 asks for a workflow-oriented surface rather than one command per
// noun. The workflow is: capture what an agent produced, run the
// checks, get somebody to look at it, then ask whether it may be
// proposed. Each of those is a subcommand and nothing else is.
//
// §51: "not ready" is never the answer on its own. Every refusal here
// names what is missing and, where cux knows, what would fix it.

func cmdReview(args []string) {
	if len(args) == 0 {
		reviewOverview()
		return
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list", "ls":
		reviewList(rest)
	case "show":
		reviewShow(rest)
	case "capture":
		reviewCapture(rest)
	case "verify":
		reviewVerify(rest)
	case "pack":
		reviewPack(rest)
	case "approve", "request-changes", "reject", "comment":
		reviewRecord(sub, rest)
	case "status":
		reviewStatus(rest)
	case "help", "-h", "--help":
		printReviewHelp()
	default:
		fmt.Fprintf(os.Stderr, "cux review: unknown subcommand %q\n\n", sub)
		printReviewHelp()
		os.Exit(2)
	}
}

func printReviewHelp() {
	fmt.Print(`usage: cux review [subcommand]

Turning finished work into something reviewable — and refusing to turn it
into a merge. A task being done is not the same as its code being ready.

  cux review                         what is waiting, and what is blocking it
  cux review list [--all]
  cux review show <candidate>        one candidate, with its evidence
  cux review capture --task <id> --target main
                                     record what an agent produced, from git
  cux review verify <candidate>      run this project's checks against it
  cux review pack <candidate>        what a reviewer would be shown
  cux review approve <candidate> [--as <name>]
  cux review request-changes <candidate> --note "..."
  cux review reject <candidate> --note "..."
  cux review status <candidate>      may this be proposed, and why not

A candidate is identified by its COMMIT, not its branch. If the work
moves on, verification and review of the old commit stop counting —
they were of different code.

Nothing here pushes, merges or rebases.
`)
}

func reviewStores() (*integrate.Store, *task.Store, *memory.Store, work.WorkspaceRef) {
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	ws := work.Workspace(cwd)
	is, err := integrate.Open(ws)
	if err != nil {
		fail(err)
	}
	ts, err := task.Open(ws)
	if err != nil {
		fail(err)
	}
	ms, err := memory.Open(ws)
	if err != nil {
		fail(err)
	}
	return is, ts, ms, ws
}

// reviewPolicy is what this project requires.
//
// §11: the checks are data, and cux does not invent them. Until a
// project says otherwise there are none, which means `cux review
// status` reports "no required checks configured" rather than silently
// approving on the strength of nothing.
func reviewPolicy() integrate.Policy {
	p := integrate.DefaultPolicy()
	p.ProtectedPaths = []string{
		"internal/creds/", "internal/codexstore/", "internal/codexactivate/",
		"internal/ownership/", "internal/redact/", "scripts/sabotage",
	}
	p.ProtectedApprovals = 2
	return p
}

func reviewOverview() {
	is, ts, _, ws := reviewStores()
	cands, err := is.List()
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s\n", ws.Describe())
	if len(cands) == 0 {
		fmt.Printf("\nNothing captured yet.\n\n  cux review capture --task <id> --target main\n")
		return
	}
	fmt.Println()
	for _, c := range cands {
		if c.Stage.Closed() && c.Stage != integrate.StageIntegrated {
			continue
		}
		printCandidateRow(c, ts)
	}
}

func printCandidateRow(c integrate.Candidate, ts *task.Store) {
	title := c.TaskID
	if t, err := ts.Get(c.TaskID); err == nil {
		title = truncate(t.Title, 30)
	}
	fmt.Printf("  %-30s %-14s %s\n", title, shortSHA(c.Facts.Head), c.Stage.Describe())
	fmt.Printf("    %s  gen %d\n", c.ID, c.Generation)
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	if s == "" {
		return "(none)"
	}
	return s
}

func reviewList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	all := fs.Bool("all", false, "include closed candidates")
	asJSON := fs.Bool("json", false, "print as JSON")
	_ = parseInterspersed(fs, args)

	is, ts, _, _ := reviewStores()
	cands, err := is.List()
	if err != nil {
		fail(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(cands); err != nil {
			fail(err)
		}
		return
	}
	var shown int
	for _, c := range cands {
		if c.Stage.Closed() && !*all {
			continue
		}
		shown++
		printCandidateRow(c, ts)
	}
	if shown == 0 {
		fmt.Println("Nothing to show.")
	}
}

func reviewCapture(args []string) {
	fs := flag.NewFlagSet("capture", flag.ExitOnError)
	taskID := fs.String("task", "", "the task whose work this is")
	target := fs.String("target", "", "the branch this is meant to land on")
	base := fs.String("base", "", "the commit it started from (default: the merge base)")
	summary := fs.String("summary", "", "the author's own account of the change")
	session := fs.String("session", "", "the session that produced it, as provider:id")
	_ = parseInterspersed(fs, args)

	if *taskID == "" || *target == "" {
		fail(errors.New("usage: cux review capture --task <id> --target <branch>"))
	}
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	is, ts, _, _ := reviewStores()
	if _, err := ts.Get(*taskID); err != nil {
		fail(fmt.Errorf("%w — capture names the task whose work this is", err))
	}
	c, err := is.Capture(integrate.CaptureOptions{
		TaskID: *taskID, Author: parseSession(*session), Dir: cwd,
		Target: *target, Base: *base, Summary: *summary,
	})
	if err != nil {
		fail(err)
	}
	fmt.Printf("captured %s  (generation %d)\n\n", c.ID, c.Generation)
	fmt.Printf("  commit    %s\n", shortSHA(c.Facts.Head))
	fmt.Printf("  against   %s (%s)\n", shortSHA(c.Facts.MergeBase), c.Facts.Target)
	fmt.Printf("  files     %d changed\n", len(c.Facts.ChangedFiles))
	if c.Facts.Dirty {
		fmt.Printf("  worktree  %d uncommitted change(s) — commit them before proposing\n",
			len(c.Facts.DirtyPaths))
	}
	if c.Supersedes != "" {
		fmt.Printf("\nThis supersedes %s, which keeps its own reviews as history.\n", c.Supersedes)
	}
	fmt.Printf("\nEverything above cux read from git. Nothing has been checked or reviewed.\n")
}

// parseSession reads a provider:id pair.
//
// Both halves or nothing: a bare id is not an identity, since two
// providers mint them independently.
func parseSession(s string) provider.SessionRef {
	s = strings.TrimSpace(s)
	if s == "" {
		return provider.SessionRef{}
	}
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		fail(fmt.Errorf("--session must be provider:id, e.g. codex:thread-9"))
	}
	id := provider.ID(strings.ToLower(parts[0]))
	if !id.Known() {
		fail(fmt.Errorf("%q is not a provider cux knows", parts[0]))
	}
	return provider.SessionRef{Provider: id, ID: parts[1]}
}

func reviewVerify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	name := fs.String("name", "", "name this check")
	rest := parseInterspersed(fs, args)
	if len(rest) < 2 {
		fail(errors.New("usage: cux review verify <candidate> -- <command> [args...]\n" +
			"  e.g. cux review verify cand-abc --name tests -- go test ./..."))
	}
	id, argv := rest[0], rest[1:]
	if *name == "" {
		*name = argv[0]
	}
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	is, _, _, _ := reviewStores()
	c, err := is.Get(id)
	if err != nil {
		fail(err)
	}
	// The check runs in a checkout of the candidate's own commit, not
	// wherever the user happens to be standing. A result from a
	// different tree would be evidence about different code.
	co, err := integrate.CheckoutAt(cwd, c.Facts.Head)
	if err != nil {
		fail(err)
	}
	defer co.Close()

	fmt.Printf("running %s against %s\n", *name, shortSHA(c.Facts.Head))
	v, err := integrate.Run(context.Background(), co.Dir,
		integrate.Check{Name: *name, Argv: argv, Importance: integrate.Required}, c.ID, c.Facts.Head)
	if err != nil {
		fail(err)
	}
	if _, err := is.AttachVerification(c.ID, v); err != nil {
		fail(err)
	}
	fmt.Println(v.Describe())
	if !v.Passed && v.Excerpt != "" {
		fmt.Printf("\n%s\n", v.Excerpt)
	}
}

func reviewPack(args []string) {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print as JSON")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux review pack <candidate>"))
	}
	is, ts, ms, _ := reviewStores()
	c, err := is.Get(rest[0])
	if err != nil {
		fail(err)
	}
	cwd, _ := os.Getwd()

	objective := ""
	if t, err := ts.Get(c.TaskID); err == nil {
		objective = t.Title
	}
	// Constraints and negative knowledge: a reviewer that does not know
	// the project decided against an approach will approve it.
	pack, err := ms.BuildPack(memory.PackQuery{
		Kinds: []memory.Kind{memory.KindConstraint, memory.KindNegative, memory.KindDecision},
	})
	if err != nil {
		fail(err)
	}
	rp, err := integrate.BuildReviewPack(cwd, c, objective, &pack, c.Verified(reviewPolicy().Checks).Fresh)
	if err != nil {
		fail(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rp); err != nil {
			fail(err)
		}
		return
	}
	fmt.Print(rp.Render())
	fmt.Printf("\n---\npack %s, %d bytes would leave cux if this is sent to a reviewer.\n",
		rp.ID, rp.Bytes())
}

func reviewRecord(kind string, args []string) {
	fs := flag.NewFlagSet(kind, flag.ExitOnError)
	as := fs.String("as", "", "your name (recorded as a human review)")
	session := fs.String("session", "", "a model reviewer, as provider:id")
	note := fs.String("note", "", "what you found")
	scope := fs.String("scope", "", "what you actually looked at")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(fmt.Errorf("usage: cux review %s <candidate> [--as <name> | --session provider:id]", kind))
	}
	is, _, _, _ := reviewStores()
	c, err := is.Get(rest[0])
	if err != nil {
		fail(err)
	}

	r := integrate.Review{
		Head: c.Facts.Head, Summary: *note, Scope: *scope, At: time.Now().UTC(),
	}
	switch kind {
	case "approve":
		r.Verdict = integrate.Approve
	case "request-changes":
		r.Verdict = integrate.RequestChanges
	case "reject":
		r.Verdict = integrate.Reject
	default:
		r.Verdict = integrate.Comment
	}
	if r.Verdict.Blocking() && strings.TrimSpace(*note) == "" {
		fail(errors.New("a blocking review needs --note: an author cannot act on a " +
			"verdict with no reason"))
	}
	if *session != "" {
		r.Reviewer = integrate.Reviewer{Kind: integrate.ReviewerModel, Session: parseSession(*session)}
	} else {
		name := *as
		if name == "" {
			name = "you"
		}
		r.Reviewer = integrate.Reviewer{Kind: integrate.ReviewerHuman, Name: name}
	}
	got, err := is.AttachReview(c.ID, r)
	if err != nil {
		fail(err)
	}
	fmt.Printf("recorded: %s\n", r.Describe())
	fmt.Printf("\ncandidate %s is now %s\n", got.ID, got.Stage.Describe())
	if r.Verdict == integrate.Approve {
		// §26, said out loud where somebody will read it.
		fmt.Printf("\nAn approval says you see no blocking issue. It does not mean merge:\n" +
			"`cux review status` also weighs the checks, drift and conflicts.\n")
	}
}

func reviewShow(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux review show <candidate>"))
	}
	is, ts, _, _ := reviewStores()
	c, err := is.Get(args[0])
	if err != nil {
		fail(err)
	}
	if t, err := ts.Get(c.TaskID); err == nil {
		fmt.Printf("%s\n\n", t.Title)
	}
	fmt.Printf("  candidate %s (generation %d)\n", c.ID, c.Generation)
	fmt.Printf("  stage     %s\n", c.Stage.Describe())
	fmt.Printf("  commit    %s\n", shortSHA(c.Facts.Head))
	fmt.Printf("  against   %s (%s)\n", shortSHA(c.Facts.MergeBase), c.Facts.Target)
	if c.Facts.Branch != "" {
		fmt.Printf("  branch    %s (recorded, never used as identity)\n", c.Facts.Branch)
	}
	fmt.Printf("  author    %s\n", describeSessionRef(c.Author))
	if c.Facts.Dirty {
		fmt.Printf("  worktree  %d uncommitted change(s)\n", len(c.Facts.DirtyPaths))
	}
	if len(c.Facts.ChangedFiles) > 0 {
		fmt.Printf("\n  changed files\n")
		for _, f := range c.Facts.ChangedFiles {
			fmt.Printf("    %s\n", f)
		}
	}
	if c.Summary != "" {
		fmt.Printf("\n  the author says (asserted, not verified)\n    %s\n", c.Summary)
	}

	vs := c.Verified(reviewPolicy().Checks)
	if len(vs.Fresh)+len(vs.Stale) > 0 {
		fmt.Printf("\n  checks against %s\n", shortSHA(c.Facts.Head))
		for _, v := range vs.Fresh {
			fmt.Printf("    %s\n", v.Describe())
		}
		for _, v := range vs.Stale {
			fmt.Printf("    (from %s, does not count) %s\n", shortSHA(v.Head), v.Name)
		}
	}
	rs := c.Reviewed()
	if len(rs.Fresh)+len(rs.Stale) > 0 {
		fmt.Printf("\n  reviews\n")
		for _, r := range rs.Fresh {
			for _, line := range strings.Split(r.Describe(), "\n") {
				fmt.Printf("    %s\n", line)
			}
		}
		for _, r := range rs.Stale {
			fmt.Printf("    (of %s, does not count) %s: %s\n",
				shortSHA(r.Head), r.Reviewer.Describe(), r.Verdict)
		}
	}
	if c.Remote != nil {
		fmt.Printf("\n  remote    %s\n", c.Remote.Describe())
	}
	if len(c.Events) > 0 {
		fmt.Printf("\n  history\n")
		for _, e := range c.Events {
			line := fmt.Sprintf("    %s  %s", e.At.Local().Format("15:04:05"), e.Kind)
			if e.Note != "" {
				line += " (" + e.Note + ")"
			}
			fmt.Println(line)
		}
	}
}

func describeSessionRef(r provider.SessionRef) string {
	if r.ID == "" {
		return "unrecorded"
	}
	return fmt.Sprintf("%s %s", r.Provider, shortSHA(r.ID))
}

func reviewStatus(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux review status <candidate>"))
	}
	is, _, _, _ := reviewStores()
	c, err := is.Get(args[0])
	if err != nil {
		fail(err)
	}
	cwd, _ := os.Getwd()

	p := reviewPolicy()
	if len(p.Checks) == 0 {
		// Said plainly rather than passing silently: a project with no
		// configured checks has not proved anything, and a "ready" that
		// rested on zero checks would be the worst kind of green.
		//
		// But only when nothing has actually been run. This used to fire
		// on the policy alone, so a candidate with a FAILING check was
		// told "no required checks are configured" immediately above
		// "required check ... failed" -- two true sentences that
		// contradict each other, leaving a reader unable to tell which
		// to believe.
		if v := c.Verified(p.Checks); len(v.Fresh) == 0 {
			fmt.Printf("No required checks are configured for this project, and none have\n" +
				"been run, so nothing has been proved about whether it builds.\n" +
				"Run one with `cux review verify`.\n\n")
		} else {
			fmt.Printf("No required checks are configured for this project. The results\n" +
				"below are the checks that were actually run against this commit.\n\n")
		}
	}
	drift := integrate.CheckDrift(cwd, c, integrate.Mergeable(cwd, c))
	d := integrate.Decide(c, p, drift)
	fmt.Print(d.Describe())

	if d.Ready {
		if _, err := is.ApplyDecision(c.ID, c.Version, d); err != nil {
			fail(err)
		}
	}
}
