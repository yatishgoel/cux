package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/work"
)

// `cux remember` and `cux memory` -- the production consumers of
// internal/memory.
//
// # Why these exist rather than an integration point alone
//
// §42: a real production consumer must exist, and §60 requires the
// chain workspace -> store -> pack -> consumer to be reachable from a
// command rather than only from a test. Phase 10 ended NOT READY for
// exactly the opposite condition, and the 13A audit found Phase 12's
// handoff in the same state -- complete, tested, and called by nothing.
//
// # Why the surface is this small
//
// §39 wants list, show, remember, forget/invalidate, supersede, and
// says not to add twenty commands. Everything here answers a question a
// user actually has: what does cux remember, where did that come from,
// that is wrong, that changed, and what would you tell a session.

func cmdRemember(args []string) {
	fs := flag.NewFlagSet("remember", flag.ExitOnError)
	kind := fs.String("kind", "decision", "decision, constraint, fact, negative, question or action")
	because := fs.String("because", "", "the short reason: why, or what was observed")
	paths := fs.String("paths", "", "comma-separated files this depends on, so staleness is detectable")
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: cux remember [flags] <what to remember>\n\n"+
			"Records something about this project that should outlive the session\n"+
			"that learned it. Stored under the workspace, not the account.\n\n")
		fs.PrintDefaults()
	}
	rest := parseInterspersed(fs, args)

	text := strings.TrimSpace(strings.Join(rest, " "))
	if text == "" {
		fs.Usage()
		os.Exit(2)
	}
	k, err := parseKind(*kind)
	if err != nil {
		fail(err)
	}

	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	s, err := memory.OpenFor(cwd)
	if err != nil {
		fail(err)
	}
	e := memory.Entry{
		Kind: k, Text: text, Because: *because,
		// A person typed this. Asserted, never verified -- the highest
		// trust cux extends to something it did not check itself, and
		// still not the same as having checked it.
		Provenance: memory.Provenance{Source: memory.SourceHuman},
	}
	if *paths != "" {
		head, branch := work.Head(s.Workspace().Root)
		e.Anchor = memory.Anchor{Head: head, Branch: branch,
			Paths: memory.NormalisePaths(strings.Split(*paths, ","))}
	}
	stored, err := s.Remember(e)
	if err != nil {
		fail(err)
	}
	fmt.Printf("remembered %s  %s\n", stored.ID, stored.Kind.Describe())
	fmt.Printf("  %s\n", stored.Text)
	fmt.Printf("\nworkspace: %s\n", s.Workspace().Describe())
}

func cmdMemory(args []string) {
	if len(args) == 0 {
		memorySummary()
		return
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list", "ls":
		memoryList(rest)
	case "show":
		memoryShow(rest)
	case "pack":
		memoryPack(rest)
	case "accept":
		memoryAccept(rest)
	case "reject":
		memoryReject(rest)
	case "supersede":
		memorySupersede(rest)
	case "invalidate":
		memoryInvalidate(rest)
	case "done":
		memoryDone(rest)
	case "forget":
		memoryForget(rest)
	case "export":
		memoryExport(rest)
	case "help", "-h", "--help":
		printMemoryHelp()
	default:
		fmt.Fprintf(os.Stderr, "cux memory: unknown subcommand %q\n\n", sub)
		printMemoryHelp()
		os.Exit(2)
	}
}

func printMemoryHelp() {
	fmt.Print(`usage: cux memory [subcommand]

What cux remembers about this workspace. Project knowledge, not a
transcript: decisions, constraints, what does not work, and what to do
next. It belongs to the project, so switching account or provider does
not change it.

  cux memory                    a summary
  cux memory list [--kind K] [--all]
  cux memory show <id>          one entry, with where it came from
  cux memory pack               what cux would tell a new session
  cux memory accept <id>        adopt a model's proposal
  cux memory reject <id>        discard a model's proposal
  cux memory supersede <id> <new text>
  cux memory invalidate <id> <reason>
  cux memory done <id>          a next action was completed
  cux memory forget <id>        delete permanently, leaving no trace
  cux memory export             the whole store as JSON

  cux remember "..."            record something

Superseding keeps the old belief and links the two, so a reader can see
why the current answer is what it is. Forget is the only operation that
destroys anything, and exists for data that should never have been
stored.
`)
}

// storeHere opens the memory of the workspace the user is standing in.
func storeHere() (*memory.Store, memory.RepoState) {
	cwd, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	s, err := memory.OpenFor(cwd)
	if err != nil {
		fail(err)
	}
	return s, repoStateFor(s.Workspace())
}

// repoStateFor builds the staleness judge for a workspace.
//
// ChangedSince is left nil when there is no git: an entry is then
// current rather than doubtful, because marking knowledge stale on the
// strength of an unanswerable question is how a staleness marker
// becomes noise.
func repoStateFor(ws work.WorkspaceRef) memory.RepoState {
	if !ws.Git {
		return memory.RepoState{}
	}
	head, _ := work.Head(ws.Root)
	return memory.RepoState{
		Head:     head,
		Worktree: ws.Worktree,
		ChangedSince: func(since string, paths []string) []string {
			return work.ChangedSince(ws.Root, since, paths)
		},
	}
}

// §43: counts first, detail on request. A store with two hundred
// entries printed in full is a store nobody reads.
func memorySummary() {
	s, repo := storeHere()
	entries, err := s.Entries()
	if err != nil {
		fail(err)
	}
	ws := s.Workspace()
	fmt.Printf("%s\n", ws.Describe())
	if !ws.Git {
		// Stated, not hidden. A non-git workspace has a weaker identity
		// -- a canonical path rather than a remote -- and a user moving
		// the directory should not be surprised when the memory does
		// not follow.
		fmt.Printf("  (not a git repository; identity is this directory's path)\n")
	}
	if len(entries) == 0 {
		fmt.Printf("\nNothing remembered yet.\n\n  cux remember \"we chose X over Y because Z\"\n")
		return
	}

	counts := map[memory.Kind]int{}
	var proposals, stale int
	for _, e := range entries {
		switch e.Freshness(repo) {
		case memory.FreshProposed:
			proposals++
		case memory.FreshPossiblyStale:
			stale++
			counts[e.Kind]++
		case memory.FreshCurrent:
			counts[e.Kind]++
		}
	}
	fmt.Println()
	for _, k := range memory.Kinds {
		if counts[k] > 0 {
			fmt.Printf("  %-16s %d\n", k.Describe()+":", counts[k])
		}
	}
	if proposals > 0 {
		fmt.Printf("\n  %d proposal(s) await review — cux memory list --all\n", proposals)
	}
	if stale > 0 {
		if stale == 1 {
			fmt.Printf("  1 entry is possibly stale; the code it was observed against has changed\n")
		} else {
			fmt.Printf("  %d entries are possibly stale; the code they were observed against has changed\n", stale)
		}
	}
	fmt.Printf("\n  cux memory list      everything current\n")
	fmt.Printf("  cux memory pack      what a new session would be told\n")
}

func memoryList(args []string) {
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	kind := fs.String("kind", "", "only this kind")
	all := fs.Bool("all", false, "include proposals, superseded and invalidated entries")
	_ = fs.Parse(args)

	s, repo := storeHere()
	entries, err := s.Entries()
	if err != nil {
		fail(err)
	}
	var want memory.Kind
	if *kind != "" {
		k, err := parseKind(*kind)
		if err != nil {
			fail(err)
		}
		want = k
	}

	byKind := map[memory.Kind][]memory.Entry{}
	for _, e := range entries {
		if want != "" && e.Kind != want {
			continue
		}
		if !*all && !e.Status.Current() {
			continue
		}
		byKind[e.Kind] = append(byKind[e.Kind], e)
	}
	var shown int
	for _, k := range memory.Kinds {
		list := byKind[k]
		if len(list) == 0 {
			continue
		}
		fmt.Printf("\n%s\n", strings.ToUpper(k.Describe()))
		for _, e := range list {
			shown++
			f := e.Freshness(repo)
			fmt.Printf("  %s  %s\n", e.ID, e.Text)
			note := entryNote(e, f, repo)
			if note != "" {
				fmt.Printf("            %s\n", note)
			}
		}
	}
	if shown == 0 {
		fmt.Println("Nothing to show.")
		return
	}
	fmt.Println()
}

// entryNote is the one-line qualifier under an entry.
//
// Empty for something current and unremarkable, so the qualifiers that
// do appear stand out. A note on every line is a note nobody reads.
func entryNote(e memory.Entry, f memory.Freshness, repo memory.RepoState) string {
	var parts []string
	if f != memory.FreshCurrent {
		parts = append(parts, f.Describe())
	}
	if f == memory.FreshPossiblyStale {
		if p := e.StalePaths(repo); len(p) > 0 {
			parts = append(parts, "changed: "+strings.Join(p, ", "))
		}
	}
	if e.Provenance.Verified {
		parts = append(parts, "verified by cux")
	} else if e.Provenance.Source.Model() {
		parts = append(parts, "asserted by "+string(e.Provenance.Source))
	}
	return strings.Join(parts, " · ")
}

func memoryShow(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux memory show <id>"))
	}
	s, repo := storeHere()
	e, err := s.Get(args[0])
	if err != nil {
		fail(err)
	}
	f := e.Freshness(repo)

	fmt.Printf("%s\n\n", e.Text)
	if e.Because != "" {
		fmt.Printf("  because   %s\n\n", e.Because)
	}
	fmt.Printf("  kind      %s\n", e.Kind.Describe())
	fmt.Printf("  status    %s\n", f.Describe())
	// Verified and asserted are printed as different things, always.
	if e.Provenance.Verified {
		fmt.Printf("  evidence  cux established this from the machine\n")
	} else {
		fmt.Printf("  evidence  asserted, not checked by cux\n")
	}
	fmt.Printf("  from      %s\n", describeSource(e.Provenance))
	fmt.Printf("  learned   %s\n", e.Provenance.At.Local().Format("2006-01-02 15:04"))
	if e.Provenance.WorkID != "" {
		fmt.Printf("  work      %s\n", e.Provenance.WorkID)
	}
	if e.Provenance.EnvelopeID != "" {
		fmt.Printf("  handoff   %s\n", e.Provenance.EnvelopeID)
	}
	if !e.Anchor.Empty() {
		if e.Anchor.Head != "" {
			fmt.Printf("  observed  at %s", short12(e.Anchor.Head))
			if e.Anchor.Branch != "" {
				fmt.Printf(" on %s", e.Anchor.Branch)
			}
			fmt.Println()
		}
		if len(e.Anchor.Paths) > 0 {
			fmt.Printf("  depends   %s\n", strings.Join(e.Anchor.Paths, ", "))
		}
		if p := e.StalePaths(repo); len(p) > 0 {
			fmt.Printf("  changed   %s\n", strings.Join(p, ", "))
		}
	}
	if e.Supersedes != "" {
		fmt.Printf("  replaces  %s\n", e.Supersedes)
	}
	if e.SupersededBy != "" {
		fmt.Printf("  replaced  by %s\n", e.SupersededBy)
	}
}

// describeSource says where an entry came from in words, including when
// the session it names can no longer be resolved.
func describeSource(p memory.Provenance) string {
	switch p.Source {
	case memory.SourceHuman:
		return "you"
	case memory.SourceMachine:
		return "cux itself"
	case memory.SourceHandoff:
		return "a handoff envelope"
	case memory.SourceImported:
		return "imported"
	}
	if p.Session.ID != "" {
		return fmt.Sprintf("a %s session (%s)", p.Session.Provider, short12(p.Session.ID))
	}
	return string(p.Source)
}

func memoryPack(args []string) {
	fs := flag.NewFlagSet("pack", flag.ExitOnError)
	stale := fs.Bool("include-stale", false, "include entries whose code has changed since")
	asJSON := fs.Bool("json", false, "print the pack as JSON")
	_ = fs.Parse(args)

	s, repo := storeHere()
	p, err := s.BuildPack(memory.PackQuery{Repo: repo, IncludeStale: *stale})
	if err != nil {
		fail(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(p); err != nil {
			fail(err)
		}
		return
	}
	if p.Empty() {
		fmt.Println("Nothing to tell a new session yet.")
		return
	}
	fmt.Print(p.Render())
	if n := p.Len(); n == 1 {
		fmt.Printf("\n1 entry, pack %s\n", p.ID)
	} else {
		fmt.Printf("\n%d entries, pack %s\n", n, p.ID)
	}
}

func memoryAccept(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux memory accept <id>"))
	}
	s, _ := storeHere()
	e, err := s.Accept(args[0])
	if err != nil {
		fail(err)
	}
	fmt.Printf("accepted %s\n  %s\n", e.ID, e.Text)
	// The provenance is not laundered by acceptance, and saying so
	// keeps a reader from later mistaking it for something a person
	// thought of.
	fmt.Printf("\nStill recorded as proposed by %s.\n", e.Provenance.Source)
}

func memoryReject(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux memory reject <id>"))
	}
	s, _ := storeHere()
	if err := s.Reject(args[0]); err != nil {
		fail(err)
	}
	fmt.Printf("rejected %s\n", args[0])
}

func memorySupersede(args []string) {
	if len(args) < 2 {
		fail(errors.New("usage: cux memory supersede <id> <what is true now>"))
	}
	s, _ := storeHere()
	old, err := s.Get(args[0])
	if err != nil {
		fail(err)
	}
	e, err := s.Supersede(args[0], memory.Entry{
		Kind: old.Kind, Text: strings.Join(args[1:], " "),
		Provenance: memory.Provenance{Source: memory.SourceHuman},
	})
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s is now superseded by %s\n\n  was:  %s\n  now:  %s\n",
		old.ID, e.ID, old.Text, e.Text)
}

func memoryInvalidate(args []string) {
	if len(args) < 2 {
		fail(errors.New("usage: cux memory invalidate <id> <why it no longer holds>"))
	}
	s, _ := storeHere()
	e, err := s.Invalidate(args[0], strings.Join(args[1:], " "))
	if err != nil {
		fail(err)
	}
	fmt.Printf("%s no longer holds\n  %s\n", e.ID, e.Text)
}

func memoryDone(args []string) {
	if len(args) != 1 {
		fail(errors.New("usage: cux memory done <id>"))
	}
	s, _ := storeHere()
	e, err := s.Complete(args[0])
	if err != nil {
		fail(err)
	}
	fmt.Printf("done: %s\n", e.Text)
}

func memoryForget(args []string) {
	fs := flag.NewFlagSet("forget", flag.ExitOnError)
	yes := fs.Bool("yes", false, "do not ask")
	rest := parseInterspersed(fs, args)
	if len(rest) != 1 {
		fail(errors.New("usage: cux memory forget [--yes] <id>"))
	}
	id := rest[0]
	s, _ := storeHere()
	e, err := s.Get(id)
	if err != nil {
		fail(err)
	}
	if !*yes {
		// Forget destroys; supersede and invalidate do not. A user who
		// meant one of those should be told they exist before the only
		// copy is gone.
		fmt.Printf("Permanently delete this? It cannot be recovered.\n\n  %s\n\n", e.Text)
		fmt.Printf("If it is merely out of date, `cux memory supersede` or\n" +
			"`cux memory invalidate` keep the record of what changed.\n\n")
		fmt.Fprint(os.Stderr, "Delete? [y/N]: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			fmt.Println("Left alone.")
			return
		}
	}
	if err := s.Forget(id); err != nil {
		fail(err)
	}
	fmt.Printf("deleted %s\n", id)
}

func memoryExport(args []string) {
	_ = args
	s, _ := storeHere()
	d, err := s.Read()
	if err != nil {
		fail(err)
	}
	sort.SliceStable(d.Entries, func(i, j int) bool {
		return d.Entries[i].CreatedAt.Before(d.Entries[j].CreatedAt)
	})
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil {
		fail(err)
	}
}

// parseInterspersed parses flags that appear ANYWHERE in args and
// returns the positional words.
//
// # Why not just fs.Parse
//
// Because Go's flag package stops at the first non-flag argument, and
// the natural way to type this command puts the text first:
//
//	cux remember "we chose SQLite" --because "one file, no server"
//
// fs.Parse hands that back with --because and its value as part of the
// TEXT. Not an error -- a silently mangled entry, stored, with the
// reason welded onto the end of the statement. Caught by running the
// command rather than by reading it, which is the argument for running
// it.
//
// So flags are parsed in passes: parse, take the first positional, parse
// what is left, repeat. That is the standard idiom for interspersed
// flags and it accepts both orders.
func parseInterspersed(fs *flag.FlagSet, args []string) []string {
	// A literal "--" ends flag parsing, as it does everywhere else.
	//
	// Without this the re-parsing loop below treats what follows as
	// more flags -- so `cux review verify <cand> --name gofmt -- gofmt
	// -l .` had the -l eaten by the verify command instead of being
	// passed to gofmt. In a command whose entire job is running
	// somebody else's command line, that is not a small bug.
	if i := indexOf(args, "--"); i >= 0 {
		rest := append([]string(nil), args[i+1:]...)
		head := args[:i]
		var positional []string
		for {
			if err := fs.Parse(head); err != nil || fs.NArg() == 0 {
				break
			}
			positional = append(positional, fs.Arg(0))
			head = fs.Args()[1:]
		}
		return append(positional, rest...)
	}
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return positional
		}
		if fs.NArg() == 0 {
			return positional
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func indexOf(args []string, want string) int {
	for i, a := range args {
		if a == want {
			return i
		}
	}
	return -1
}

// parseKind accepts the short names a user would type.
func parseKind(s string) (memory.Kind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "decision", "d":
		return memory.KindDecision, nil
	case "constraint", "c":
		return memory.KindConstraint, nil
	case "fact", "f":
		return memory.KindFact, nil
	case "negative", "negative-knowledge", "n", "failed":
		return memory.KindNegative, nil
	case "question", "open-question", "q":
		return memory.KindOpenQuestion, nil
	case "action", "next-action", "a", "next":
		return memory.KindNextAction, nil
	}
	return "", fmt.Errorf("%q is not a kind of knowledge cux stores; "+
		"use decision, constraint, fact, negative, question or action", s)
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
