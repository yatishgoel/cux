package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/yatishgoel/cux/internal/integrate"
	"github.com/yatishgoel/cux/internal/propose"
	"github.com/yatishgoel/cux/internal/remote"
	"github.com/yatishgoel/cux/internal/task"
	"github.com/yatishgoel/cux/internal/work"
)

// `cux integrate` — what would happen remotely, and one step at a time.
//
// §45: not a mini GitHub CLI. Four subcommands, and the default is a
// dry run, because the default for a command that can push and merge
// should be the one that does neither.
//
// §7, §12, §28: push, propose and merge are separate commands with
// separate confirmations. Nothing here chains them, and approving one
// is not approving the next.

func cmdIntegrate(args []string) {
	if len(args) == 0 {
		printIntegrateHelp()
		return
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "plan", "status":
		integratePlan(rest)
	case "push":
		integratePush(rest)
	case "pr", "propose":
		integrateOpenPR(rest)
	case "merge":
		integrateMerge(rest)
	case "help", "-h", "--help":
		printIntegrateHelp()
	default:
		fmt.Fprintf(os.Stderr, "cux integrate: unknown subcommand %q\n\n", sub)
		printIntegrateHelp()
		os.Exit(2)
	}
}

func printIntegrateHelp() {
	fmt.Print(`usage: cux integrate <subcommand> <candidate>

Moving a reviewed candidate onto the remote — one boundary at a time.

  cux integrate plan <candidate>     what would happen. Reads only.
  cux integrate push <candidate>     publish the commit to its own branch
  cux integrate pr <candidate>       open a pull request
  cux integrate merge <candidate>    merge it

Each of push, pr and merge is a separate remote mutation and asks
separately. Approving a push is not approving a pull request, and
approving a pull request is not approving a merge.

cux never pushes to the integration target. A candidate goes to its own
branch under ` + "`cux/candidate/`" + ` and reaches the target through a pull
request.

The commit reviewed, the commit pushed, the pull request's head and the
commit whose CI passed must all be the same. If any of them differs,
integration stops.
`)
}

func integrateStores() (*integrate.Store, *task.Store, work.WorkspaceRef, string) {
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
	return is, ts, ws, cwd
}

// repoSlug names the GitHub repository from the workspace's remote.
func repoSlug(ws work.WorkspaceRef) string {
	r := ws.Remote
	if r == "" {
		fail(errors.New("this workspace has no git remote, so there is nothing to integrate with"))
	}
	// work normalises to host/owner/name, lowercased.
	parts := strings.Split(r, "/")
	if len(parts) < 3 {
		fail(fmt.Errorf("cux does not recognise %q as a repository", r))
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1]
}

// plan assembles the read-only view every subcommand starts from.
func plan(candidateID string) (propose.Plan, integrate.Candidate, *integrate.Store, string, string) {
	is, ts, ws, cwd := integrateStores()
	c, err := is.Get(candidateID)
	if err != nil {
		fail(err)
	}
	objective := ""
	if t, terr := ts.Get(c.TaskID); terr == nil {
		objective = t.Title
	}
	slug := repoSlug(ws)

	p := reviewPolicy()
	drift := integrate.CheckDrift(cwd, c, integrate.Mergeable(cwd, c))
	d := integrate.Decide(c, p, drift)

	gh := remote.NewGH()
	pl, err := propose.Build(context.Background(), gh, slug, objective, c, p, d)
	if err != nil {
		fail(err)
	}
	return pl, c, is, slug, cwd
}

func integratePlan(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux integrate plan <candidate>"))
	}
	pl, _, _, _, _ := plan(args[0])
	fmt.Print(pl.Describe())
}

func integratePush(args []string) {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	yes := fs.Bool("yes", false, "do not ask")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux integrate push [--yes] <candidate>"))
	}
	pl, c, _, slug, cwd := plan(rest[0])

	if len(pl.Blockers) > 0 {
		fmt.Print(pl.Describe())
		fail(errors.New("nothing was pushed"))
	}
	if pl.NextStep == propose.StepDone {
		fmt.Println("already merged; nothing to push")
		return
	}
	if pl.NextStep != propose.StepPush {
		fmt.Printf("%s is already at %s; the next step is %s\n",
			pl.Branch, shortSHA(pl.BranchState.SHA), pl.NextStep)
		return
	}

	req := remote.PushRequest{
		Slug: slug, Dir: cwd, Branch: pl.Branch, SHA: c.Facts.Head,
		ExpectedOld: pl.BranchState.SHA,
	}
	// Refuse before asking, so a preview never shows something that
	// would then be rejected.
	if err := remote.GuardPush(req); err != nil {
		fail(err)
	}

	fmt.Printf("PUSH — a remote mutation\n\n")
	fmt.Printf("  repository %s\n", slug)
	fmt.Printf("  commit     %s\n", c.Facts.Head)
	fmt.Printf("  branch     %s\n", pl.Branch)
	if pl.BranchState.Exists() {
		fmt.Printf("  currently  %s (would be updated, with a lease on that value)\n",
			shortSHA(pl.BranchState.SHA))
	} else {
		fmt.Printf("  currently  does not exist (would be created)\n")
	}
	fmt.Printf("  target     %s — NOT pushed to\n", c.Facts.Target)
	fmt.Printf("  commits    %d\n", len(c.Facts.Commits))
	fmt.Printf("  files      %d\n\n", len(c.Facts.ChangedFiles))
	fmt.Printf("  This publishes the commit. It does not open a pull request and\n")
	fmt.Printf("  does not merge anything. Deleting the branch afterwards is manual.\n\n")

	if !*yes && !confirmRemote("Push") {
		fmt.Println("Nothing was pushed.")
		return
	}
	gh := remote.NewGH()
	out, err := remote.Push(context.Background(), gh, gh, req)
	if err != nil {
		fail(err)
	}
	verb := "updated"
	if out.Created {
		verb = "created"
	}
	fmt.Printf("\n%s %s at %s\n", verb, out.Branch.Name, shortSHA(out.Branch.SHA))
	fmt.Printf("verified by reading the ref back from the remote.\n")
}

func integrateOpenPR(args []string) {
	fs := flag.NewFlagSet("pr", flag.ExitOnError)
	yes := fs.Bool("yes", false, "do not ask")
	draft := fs.Bool("draft", false, "open it as a draft")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux integrate pr [--draft] [--yes] <candidate>"))
	}
	pl, c, is, slug, _ := plan(rest[0])

	if len(pl.Blockers) > 0 {
		fmt.Print(pl.Describe())
		fail(errors.New("no pull request was created"))
	}
	if pl.ExistingPR != nil {
		fmt.Printf("#%d already proposes %s → %s\n", pl.ExistingPR.Number,
			pl.Branch, pl.ExistingPR.BaseRef)
		return
	}
	if pl.NextStep != propose.StepOpenPR {
		fmt.Printf("the next step is %s, not a pull request\n", pl.NextStep)
		return
	}

	fmt.Printf("PULL REQUEST — a remote mutation\n\n")
	fmt.Printf("  repository %s\n", slug)
	fmt.Printf("  head       %s at %s\n", pl.Branch, shortSHA(c.Facts.Head))
	fmt.Printf("  base       %s\n", c.Facts.Target)
	fmt.Printf("  draft      %v\n", *draft)
	fmt.Printf("  title      %s\n\n", pl.Title)
	fmt.Printf("--- body ---\n%s\n--- end ---\n\n", pl.Body)
	fmt.Printf("  This opens a pull request. It does not merge anything.\n\n")

	if !*yes && !confirmRemote("Open the pull request") {
		fmt.Println("No pull request was created.")
		return
	}
	gh := remote.NewGH()
	pr, err := gh.CreatePullRequest(context.Background(), remote.PRRequest{
		Slug: slug, Title: pl.Title, Body: pl.Body,
		HeadRef: pl.Branch, BaseRef: c.Facts.Target, Draft: *draft,
	})
	if err != nil {
		fail(err)
	}
	// §13: bind immediately, from what the REMOTE says the head is.
	if pr.HeadSHA != c.Facts.Head {
		fail(fmt.Errorf("#%d was created but proposes %s, not the candidate's %s. "+
			"Integration stops here", pr.Number, shortSHA(pr.HeadSHA), shortSHA(c.Facts.Head)))
	}
	if _, err := is.SetRemote(c.ID, integrate.RemoteState{
		Stage: integrate.RemoteOpen, Number: pr.Number, URL: pr.URL,
		HeadSHA: pr.HeadSHA, BaseRef: pr.BaseRef, CI: integrate.CIUnknown,
	}); err != nil {
		fail(err)
	}
	fmt.Printf("\nopened #%d  %s\n", pr.Number, pr.URL)
	fmt.Printf("head verified as %s.\n", shortSHA(pr.HeadSHA))
}

func integrateMerge(args []string) {
	fs := flag.NewFlagSet("merge", flag.ExitOnError)
	yes := fs.Bool("yes", false, "do not ask")
	method := fs.String("method", "squash", "squash, merge or rebase")
	deleteBranch := fs.Bool("delete-branch", false, "delete the head branch afterwards")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux integrate merge [--method squash] [--yes] <candidate>"))
	}
	pl, c, is, slug, _ := plan(rest[0])

	if len(pl.Blockers) > 0 {
		fmt.Print(pl.Describe())
		fail(errors.New("nothing was merged"))
	}
	if pl.ExistingPR == nil {
		fail(errors.New("there is no pull request to merge"))
	}
	if pl.NextStep != propose.StepMerge {
		fmt.Print(pl.Describe())
		fail(fmt.Errorf("the next step is %s, not a merge", pl.NextStep))
	}
	m := remote.MergeMethod(*method)
	if !m.Valid() {
		fail(fmt.Errorf("%q is not a merge method", *method))
	}
	// §40: only a branch cux created may be deleted, and only on request.
	if *deleteBranch && !propose.OwnedByCux(pl.Branch) {
		fail(fmt.Errorf("cux did not create %s and will not delete it", pl.Branch))
	}

	gh := remote.NewGH()
	preview, err := remote.BuildMergePreview(context.Background(), gh, slug,
		pl.ExistingPR.Number, m, *deleteBranch)
	if err != nil {
		fail(err)
	}
	if preview.HeadSHA != c.Facts.Head {
		fail(fmt.Errorf("#%d proposes %s but the reviewed candidate is %s",
			pl.ExistingPR.Number, shortSHA(preview.HeadSHA), shortSHA(c.Facts.Head)))
	}

	fmt.Printf("MERGE — a destructive remote mutation\n\n")
	fmt.Print(preview.Describe())
	fmt.Printf("\n  candidate  %s\n", c.ID)
	fmt.Printf("  reviews    %d independent approval(s)\n", c.Reviewed().Independent())
	fmt.Printf("\n")

	if !*yes && !confirmRemote("Merge") {
		fmt.Println("Nothing was merged.")
		return
	}
	out, err := remote.Merge(context.Background(), gh, gh, preview)
	if err != nil {
		fail(err)
	}
	fmt.Printf("\nmerged #%d\n", out.Number)
	fmt.Printf("  %s → %s became %s\n", shortSHA(out.HeadSHA),
		preview.BaseRef, shortSHA(out.TargetAfter))
	if out.Method != remote.MergeCommit {
		fmt.Printf("  the %s produced a new commit; the candidate's own SHA is not on the target\n", out.Method)
	}
	fmt.Printf("  verified by re-reading %s from the remote.\n", preview.BaseRef)

	if _, err := is.MarkIntegrated(c.ID, 0, out.TargetAfter, true); err != nil {
		fail(err)
	}
	fmt.Printf("\ncandidate %s is integrated.\n", c.ID)
}

// confirmRemote asks before a remote mutation.
func confirmRemote(what string) bool {
	fmt.Fprintf(os.Stderr, "%s? [y/N]: ", what)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}
