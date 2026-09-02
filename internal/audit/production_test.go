package audit_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/buildinfo"
)

// A note on the git-grep guards below.
//
// Every one passes --untracked, and that is not a detail. `git grep`
// searches TRACKED files by default, so a guard without it answers
// differently before and after `git add` -- a new file that violates
// the rule is invisible to a pre-commit run and fails in CI once
// committed.
//
// That is not hypothetical: internal/task/memory_test.go was written,
// the full suite was run and passed, and the same suite failed on the
// next commit because the file had become tracked in between. A check
// whose answer depends on the index is a check that reports green on
// exactly the change it exists to catch.

// Packages that exist for production, not only for their own tests.
//
// # Why this is an audit and not a style rule
//
// Phase 10 ended NOT READY for exactly this: codexlive and codexevents
// were complete, tested and consumed by nothing. A library whose only
// callers are its own tests is a library that has never been wrong in
// the way that matters, because nothing depends on it being right.
//
// The check is deliberately crude -- it asks whether any NON-test file
// outside the package imports it -- because the sophisticated version
// would be a dependency graph nobody maintains.
func TestTheCodexRuntimeStackHasProductionCallers(t *testing.T) {
	root := repoRootFor(t)
	for _, pkg := range []string{
		"internal/codexevents",
		"internal/codexlive",
		"internal/codexsupervisor",
		"internal/codexruntime",
		"internal/codexthreads",
		"internal/codexactivate",
	} {
		importPath := "github.com/yatishgoel/cux/" + pkg
		importers := productionImporters(t, root, importPath, pkg)
		if len(importers) == 0 {
			t.Errorf("%s has no production importer: its only callers are tests, so nothing depends on it being right", pkg)
			continue
		}
		t.Logf("%s ← %s", pkg, strings.Join(importers, ", "))
	}
}

// And the chain reaches a user-visible command.
//
// A supervisor imported only by another library is the same problem one
// layer down.
func TestTheSupervisorIsReachableFromACommand(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/codexsupervisor", "internal/codexsupervisor")
	var fromCmd bool
	for _, p := range importers {
		if strings.HasPrefix(p, "cmd/") {
			fromCmd = true
		}
	}
	if !fromCmd {
		t.Errorf("no command imports codexsupervisor; it is reachable from %v and from no user operation", importers)
	}
}

// productionImporters lists non-test files outside pkg that import it.
func productionImporters(t *testing.T, root, importPath, pkg string) []string {
	t.Helper()
	out, err := exec.Command("grep", "-rl", "--include=*.go", importPath, root).Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var dirs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		rel, err := filepath.Rel(root, line)
		if err != nil {
			continue
		}
		if strings.HasSuffix(rel, "_test.go") {
			continue
		}
		dir := filepath.Dir(rel)
		if dir == pkg || seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	return dirs
}

func repoRootFor(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatal("no repo root")
	return ""
}

// Reading status never starts a runtime, authenticates, or spends
// quota.
//
// Asserted by SOURCE INSPECTION of the read paths, because the
// behavioural version -- run status and see whether a process appeared
// -- passes on a machine where the thing it would start is missing.
// The point is that the code has no route to it at all.
func TestStatusStartsNothing(t *testing.T) {
	root := repoRootFor(t)
	// The read-only surfaces: the status reporter, the session list and
	// the slot list.
	for _, file := range []string{
		"internal/status/codex.go",
		"internal/status/status.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, forbidden := range []string{
			"codexruntime.Start",
			"codexsupervisor.Start",
			"CallRuntime",
			"OpTurnStart",
			"turn/start",
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s references %s; reading status must not start a runtime, authenticate or spend quota",
					file, forbidden)
			}
		}
	}
}

// The selector has a production caller.
//
// Phase 10 ended NOT READY because codexlive was consumed by nothing.
// A selector nothing calls is the same mistake, and it is easier to
// make: selection logic is satisfying to write and needs no runtime.
func TestTheSelectorHasProductionCallers(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/codexselect", "internal/codexselect")
	if len(importers) == 0 {
		t.Error("internal/codexselect has no production importer")
	} else {
		t.Logf("internal/codexselect ← %s", strings.Join(importers, ", "))
	}
}

// codexmigrate is deliberately unconsumed, and stays that way until
// #19 answers.
//
// Named rather than quietly omitted from the check above. Thread
// migration is mechanically trivial and completely useless until
// somebody establishes that the destination ACCOUNT may continue the
// conversation -- and wiring it up beforehand is how a package that
// moves a user's work between accounts acquires a caller nobody
// decided on.
//
// This test fails the day it gets one, which is when #19's result and
// this comment both need revisiting rather than the code.
func TestThreadMigrationHasNoProductionCallerYet(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/codexmigrate", "internal/codexmigrate")
	if len(importers) != 0 {
		t.Errorf("codexmigrate is now called from %v. Thread migration is only safe once #19 has "+
			"established that the destination account may continue the thread; if it has, update "+
			"this test and docs/phase11-19-experiment.md rather than deleting the check.",
			importers)
	}
}

// The Codex access token stays inside one package.
//
// # Why this is an audit
//
// Phase 11's custody audit found that cux DOES read a Codex
// access_token: the usage source borrows it for one request. That is
// safe -- it is short-lived, never written, never refreshed, and never
// the refresh token -- and it is safe *because it is confined*. The
// moment a selector, an orchestrator, a registry entry, a status line
// or a handoff envelope can see it, "cux does not handle Codex
// credentials" stops being true in the way that matters.
//
// So the boundary is asserted rather than assumed. Only the Codex
// provider package may name the field.
func TestTheCodexAccessTokenStaysInOnePackage(t *testing.T) {
	root := repoRootFor(t)

	// The packages allowed to name a credential field, and why.
	//
	// Two, not one, and the second is not a loophole: internal/creds is
	// CLAUDE's credential handling, where `access_token` is the
	// standard OAuth response field. It is a different provider's
	// boundary with its own rules, and lumping it in here would either
	// force a false failure or force the check to be loosened until it
	// caught nothing.
	//
	// What the check is actually for is everything else: a selector, an
	// orchestrator, a registry entry, a status line, a handoff envelope.
	// None of those may name a credential field at all.
	allowed := map[string]bool{
		"internal/providers/codex": true, // borrows a short-lived access token for one usage request
		"internal/creds":           true, // Claude's own OAuth handling
	}
	// CODEX-specific spellings only, and only ones that carry the value
	// itself.
	//
	// Precision is the point. `bearer(` would match anything; Claude's
	// own credential handling legitimately reads a camelCase
	// `accessToken` and is a different provider's boundary; and
	// `accessTokenUsable` is a BOOLEAN ABOUT a token that carries
	// nothing. A check that flags those is noise, and noisy checks get
	// deleted -- which is how the real boundary ends up unguarded.
	out, err := exec.Command("grep", "-rn", "--include=*.go",
		"-e", `"access_token"`, "-e", "Tokens.AccessToken", "-e", "bearerIn(", root).Output()
	if err != nil && len(out) == 0 {
		t.Skip("nothing matched; the boundary check found no code to check")
	}

	var offenders []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		file := strings.SplitN(line, ":", 2)[0]
		rel, relErr := filepath.Rel(root, file)
		if relErr != nil || strings.HasSuffix(rel, "_test.go") {
			continue
		}
		dir := filepath.Dir(rel)
		if allowed[dir] {
			continue
		}
		offenders = append(offenders, rel)
	}
	if len(offenders) > 0 {
		t.Errorf("the Codex access token is reachable from %v.\n"+
			"Only internal/providers/codex may read it. If a new consumer genuinely needs quota "+
			"information, it should receive PERCENTAGES from the usage source, never the credential.",
			offenders)
	}
}

// Nothing that leaves cux carries a credential-shaped field.
//
// The complement of the check above: that one guards where the token is
// READ, this guards where things are WRITTEN OUT. A struct that
// serialises to disk, to the registry, or into a handoff must not have
// a field that could hold one.
func TestSerialisedStateHasNoCredentialFields(t *testing.T) {
	root := repoRootFor(t)
	for _, file := range []string{
		"internal/registry/registry.go",
		"internal/codexstore/codexstore.go",
		"internal/codexselect/select.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		// Fields that would hold a credential. `accessTokenUsable` is
		// excluded by construction -- it is a boolean saying a token
		// once worked, and it carries no token.
		for _, forbidden := range []string{
			`json:"access_token"`, `json:"accessToken"`,
			`json:"refresh_token"`, `json:"refreshToken"`,
			`json:"id_token"`, `json:"idToken"`,
			`json:"authorization"`, `json:"bearer"`,
		} {
			if strings.Contains(src, forbidden) {
				t.Errorf("%s serialises %s", file, forbidden)
			}
		}
	}
}

// The orchestration packages do not claim native continuity.
//
// Phase 12's core rule, checked in the one place a violation would be
// invisible in review: the word "resume" appearing where cux in fact
// starts a new session. A grep is crude, and it is exactly right for a
// vocabulary rule -- the failure mode is somebody writing the wrong
// word, and the fix is being told.
func TestHandoffIsNeverDescribedAsResume(t *testing.T) {
	root := repoRootFor(t)
	for _, file := range []string{
		"internal/work/work.go",
		"internal/handoff/envelope.go",
		"internal/handoff/capture.go",
	} {
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			l := strings.ToLower(line)
			if !strings.Contains(l, "resum") {
				continue
			}
			// A line may say resume when it is DENYING it -- "not a
			// resume", "never resume". Those are the sentences that
			// keep the rule, not break it.
			if strings.Contains(l, "not a resume") || strings.Contains(l, "never") ||
				strings.Contains(l, "does not") || strings.Contains(l, "is not") ||
				strings.Contains(l, "unproven") || strings.Contains(l, "//") {
				continue
			}
			t.Errorf("%s says %q outside a denial; a handoff is not a resume", file, strings.TrimSpace(line))
		}
	}
}

// Phase 12's handoff is still a library nothing calls.
//
// # What this recorded, and what changed
//
// The 13A durable-state audit found that internal/handoff was imported
// by exactly one file and that file was a test, and that internal/work
// was imported only by handoff. Phase 12's live proof was real -- one
// cross-provider handoff was performed with approval and completed --
// but it was driven by a harness, not by a command.
//
// internal/work has since gained a real caller: `cux memory` and
// `cux remember` use work.Workspace for identity and work.Head /
// work.ChangedSince to judge staleness. That is the check working as
// intended -- it failed the moment the sentence stopped being true, and
// docs/phase13-durable-state-audit.md Finding 1 was updated rather than
// the test being deleted.
//
// internal/handoff is still unwired. It stays named here rather than
// quietly dropped, so "Phase 12 is complete" keeps meaning something
// weaker than it does for the Codex runtime stack until 13G changes
// that.
//
// Note what did NOT change: memory anchors on work.WorkspaceRef, not on
// a work.Item. There is still no work store, so a WorkID remains
// provenance ON an entry rather than the thing entries hang from.
func TestTheHandoffEnvelopeIsNotYetWiredToACommand(t *testing.T) {
	root := repoRootFor(t)
	const pkg = "internal/handoff"
	var fromCmd []string
	for _, p := range productionImporters(t, root, "github.com/yatishgoel/cux/"+pkg, pkg) {
		if strings.HasPrefix(p, "cmd/") {
			fromCmd = append(fromCmd, p)
		}
	}
	if len(fromCmd) != 0 {
		t.Errorf("%s is now reachable from %v. Phase 12's envelope has a production caller, so "+
			"docs/phase13-durable-state-audit.md Finding 1 and this check are both out of "+
			"date -- update them rather than deleting the test.", pkg, fromCmd)
	}
}

// The memory chain is reachable from a command.
//
// §60: workspace -> store -> pack -> consumer, with a production caller
// at every hop. Phase 10 ended NOT READY because codexlive and
// codexevents were complete, tested, and consumed by nothing, and the
// 13A audit found Phase 12's handoff in the same state. Durable memory
// is the third opportunity to make that mistake and the first one where
// the check exists before the code does.
func TestTheMemoryChainReachesACommand(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/memory", "internal/memory")
	if len(importers) == 0 {
		t.Fatal("internal/memory has no production importer: durable project knowledge " +
			"that only a test can reach is not durable project knowledge")
	}
	var fromCmd bool
	for _, p := range importers {
		if strings.HasPrefix(p, "cmd/") {
			fromCmd = true
		}
	}
	if !fromCmd {
		t.Errorf("no command imports internal/memory; it is reachable from %v and from "+
			"no user operation", importers)
	}
	t.Logf("internal/memory ← %s", strings.Join(importers, ", "))
}

// Nothing writes to the memory store except through the neutral layer.
//
// §60's second half. A provider package that opened the store file
// itself would bypass the credential screen, the bounds, the status
// rule that keeps a model from adopting its own proposal, and the lock
// -- every guarantee this phase rests on, all of them enforced in one
// package and none of them in the file format.
//
// So the file is named in exactly one place. paths.WorkspaceMemoryFile
// is the only constructor for it, and only internal/memory may call it.
func TestOnlyTheMemoryPackageOpensTheMemoryStore(t *testing.T) {
	root := repoRootFor(t)
	// Non-test files only. A test naming the symbol proves nothing
	// about what ships -- and this very file names it, in the message
	// below, which is how the first version failed on itself.
	out, err := exec.Command("git", "-C", root, "grep", "--untracked", "-l", "-e",
		"WorkspaceMemoryFile", "--", "*.go", ":!*_test.go").Output()
	if err != nil && len(out) == 0 {
		t.Fatalf("git grep: %v", err)
	}
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f == "" {
			continue
		}
		switch {
		case strings.HasPrefix(f, "internal/memory/"),
			strings.HasPrefix(f, "internal/paths/"):
			continue
		}
		t.Errorf("%s names the memory store file directly. Every write must go through "+
			"internal/memory, which is where the credential screen, the bounds, the "+
			"proposal rule and the lock live -- none of them are enforced by the file "+
			"format.", f)
	}
}

// A model-derived entry cannot be born active.
//
// The rule §46 rests on, asserted at the architecture level as well as
// in the memory package's own tests, because it is the one an
// integration would be most tempted to work around: an extraction
// pipeline that wanted its entries usable immediately would only have
// to pass a status.
//
// # Why the pattern is qualified
//
// The first version grepped for StatusActive and failed on three
// unrelated constants -- codexthreads has one, work has one, and
// neither has anything to do with project knowledge. A check that fires
// on the wrong thing is worse than no check: whoever meets it learns to
// skim past it, and the day it is right they skim past that too. So it
// matches the QUALIFIED name, which can only be this package's.
func TestNoCallerCanMakeAModelProposalActive(t *testing.T) {
	root := repoRootFor(t)
	// Non-test files only, like every other guard here. A test that
	// ASSERTS an entry came back proposed is doing the opposite of
	// setting a status, and failing on it is the cry-wolf shape this
	// file is careful about elsewhere.
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-n", "-e",
		"memory\\.Status", "--", "*.go", ":!internal/memory/*", ":!*_test.go").Output()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" || strings.Contains(line, "memory.Status()") {
			continue
		}
		t.Errorf("a caller outside internal/memory sets a memory status: %s\n"+
			"Status is decided by the source, not by the caller — entryStatus is what "+
			"stops an autonomous session adopting its own architectural decision by "+
			"passing one field.", line)
	}
}

// No production path sends a context pack to a provider runtime.
//
// # §52, and why this is not a grep any more
//
// Durable memory introduced an egress cux did not have: the same stored
// knowledge can be injected into two vendors, repeatedly, from a store
// that outlives every session. §51 requires explicit approval before
// the first such injection and §52 requires this phase to stay
// conservative.
//
// The first version grepped for `.Render()` outside a list of exempt
// files. It had to be exempted three times in two phases -- handoff
// embedding a pack in an envelope, integrate embedding one in a review
// pack, a command printing one to the terminal -- and every one of
// those was legitimate code. A guard whose exemption list grows each
// time somebody writes something correct is matching the wrong thing,
// and the next exemption is the one that should have failed.
//
// So it matches the actual shape: a file that BUILDS a context pack and
// also STARTS a provider runtime. Building is fine, printing is fine,
// previewing is fine. Handing one to a runtime is the egress, and no
// file has a legitimate reason to do both today.
func TestNoProductionCodeSendsAPackToARuntime(t *testing.T) {
	root := repoRootFor(t)
	out, err := exec.Command("git", "-C", root, "grep", "--untracked", "-l", "-e",
		"BuildPack(", "-e", "BuildReviewPack(", "--", "*.go", ":!*_test.go").Output()
	if err != nil && len(out) == 0 {
		t.Fatal("no pack builders found; this guard is matching nothing and would not " +
			"notice a new egress path")
	}
	var checked int
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f == "" {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join(root, f))
		if rerr != nil {
			t.Fatal(rerr)
		}
		src := string(b)
		checked++
		for _, starter := range []string{"codexsupervisor.Start(", ".StartTurn(", "turn/start"} {
			if strings.Contains(src, starter) {
				t.Errorf("%s builds a context pack and also starts a provider runtime "+
					"(%s). That is an automatic egress path, and §52's LocalOnly / "+
					"ProviderAllowed / CrossProviderAllowed policy has to exist first.",
					f, starter)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no file was inspected")
	}
	t.Logf("%d pack-building file(s) inspected", checked)
}

// The memory path is a function of the PROJECT and of nothing else.
//
//	MemoryPath = f(ProjectKey)
//
// not
//
//	MemoryPath = f(ProjectKey, ProviderID, AccountRef, Slot)
//
// # Why this is asserted three ways
//
// Phase 13 reported this guarantee as resting on structure: account and
// provider do not appear in the memory path, so switching either cannot
// fork a project's knowledge. That was true, and it was also the
// weakest kind of true -- a property of what the code happened to say,
// which any later caller could change without anybody noticing, because
// every identifier in cux is a string and one string goes where another
// does.
//
// It is now enforced by the compiler: paths.WorkspaceMemoryDir takes a
// work.ProjectKey, and an AccountRef key or a provider id is not one.
// This test closes the remaining door -- an explicit conversion.
func TestOnlyWorkMintsAProjectKey(t *testing.T) {
	root := repoRootFor(t)
	// Non-test files only: a test naming the type proves nothing about
	// what ships, and this very file names it twice in the message
	// below -- which is how the first version failed on itself.
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-n", "-e",
		"ProjectKey(", "--", "*.go", ":!*_test.go").Output()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		file := line[:strings.Index(line, ":")]
		// work mints them; paths and memory only receive them, and
		// name the type in signatures rather than converting.
		if strings.HasPrefix(file, "internal/work/") {
			continue
		}
		// A signature or a declaration is not a conversion.
		if strings.Contains(line, "work.ProjectKey)") || strings.Contains(line, "(k ProjectKey)") {
			continue
		}
		t.Errorf("a project key is minted outside internal/work: %s\n"+
			"Only work.ProjectID may produce one, and its whole input is a WorkspaceRef. "+
			"A conversion here is how an account or a provider gets into the memory path "+
			"and forks one project's knowledge across accounts.", line)
	}
}

// The file that derives memory paths does not know what a provider is.
//
// Complementary to the type check and cheaper to reason about: if the
// words never appear, the path cannot depend on them.
func TestTheMemoryPathDerivationNamesNoAccountOrProvider(t *testing.T) {
	root := repoRootFor(t)
	b, err := os.ReadFile(filepath.Join(root, "internal", "paths", "memory.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, forbidden := range []string{
		"AccountRef", "AccountID", "provider.ID", "ProviderRoot", "Slot", "slot",
		"email", "Email",
	} {
		if strings.Contains(src, forbidden) {
			t.Errorf("internal/paths/memory.go names %q. The memory path must be a "+
				"function of the project and nothing else -- a provider or account "+
				"switch must not fork what a project knows.", forbidden)
		}
	}
}

// The task chain is reachable from a command.
//
// §63's bar includes "production orchestration consumes task state",
// and the failure mode is the one Phase 10 ended NOT READY for: a
// complete, tested package nothing calls.
func TestTheTaskChainReachesACommand(t *testing.T) {
	root := repoRootFor(t)
	importers := productionImporters(t, root, "github.com/yatishgoel/cux/internal/task", "internal/task")
	if len(importers) == 0 {
		t.Fatal("internal/task has no production importer: coordination only a test can " +
			"reach does not coordinate anything")
	}
	var fromCmd bool
	for _, p := range importers {
		if strings.HasPrefix(p, "cmd/") {
			fromCmd = true
		}
	}
	if !fromCmd {
		t.Errorf("no command imports internal/task; it is reachable from %v", importers)
	}
	t.Logf("internal/task ← %s", strings.Join(importers, ", "))
}

// Only internal/task names the task store file.
//
// The compare-and-swap, the credential screen, the bounds, the
// workspace lease and the lock all live in one package, and none of
// them are enforced by the file format. A second writer of tasks.json
// would bypass every one.
func TestOnlyTheTaskPackageOpensTheTaskStore(t *testing.T) {
	root := repoRootFor(t)
	out, err := exec.Command("git", "-C", root, "grep", "--untracked", "-l", "-e",
		"WorkspaceTaskFile", "--", "*.go", ":!*_test.go").Output()
	if err != nil && len(out) == 0 {
		t.Fatalf("git grep: %v", err)
	}
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f == "" {
			continue
		}
		if strings.HasPrefix(f, "internal/task/") || strings.HasPrefix(f, "internal/paths/") {
			continue
		}
		t.Errorf("%s names the task store file directly, bypassing the compare-and-swap "+
			"claim, the credential screen and the workspace lease", f)
	}
}

// Nothing outside internal/task writes an owner.
//
// The rule the whole phase rests on: ownership is taken by Claim, which
// is a compare-and-swap. A caller that could construct a Task with an
// Owner and store it would have last-write-wins ownership with extra
// steps, which is what every duplicated-owner bug looks like.
func TestNoCallerOutsideTaskAssignsAnOwner(t *testing.T) {
	root := repoRootFor(t)
	// Non-test files only: this file names the pattern in its own
	// query, which is how the first version failed on itself.
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-n", "-e",
		"\\.Owner = ", "--", "*.go", ":!internal/task/*", ":!*_test.go").Output()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		t.Errorf("an owner is assigned outside internal/task: %s\n"+
			"Ownership is taken by Claim, Transfer or Reclaim, each of which is a "+
			"compare-and-swap inside the project lock. Anything else is "+
			"last-write-wins, which resolves a race by giving the task to everybody.", line)
	}
}

// Task ownership is not stored as remembered knowledge.
//
// §13. A memory entry saying "Claude owns task X" is something anything
// may write, with no compare-and-swap behind it and no way to fail a
// racing writer -- and it would be believed, because it looks like
// every other fact in the store.
func TestOwnershipIsNotWrittenIntoMemory(t *testing.T) {
	root := repoRootFor(t)
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-ln", "-e",
		"internal/memory", "--", "internal/task/*.go", ":!*_test.go").Output()
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f == "" {
			continue
		}
		// One file may bridge them, and only for promotion and context.
		if f == "internal/task/memory.go" {
			continue
		}
		t.Errorf("%s reaches into internal/memory. Ownership is operational truth and "+
			"lives in the task store; only internal/task/memory.go bridges the two, "+
			"and it moves next actions and context, never owners.", f)
	}
}

// Ownership cannot be taken away anonymously.
//
// # The property, and why a grep will not express it
//
// §41: detecting a stale owner is not deciding to displace it. cux has
// exactly four ways ownership may end, and every one of them names
// somebody accountable:
//
//	Release   the owner's own session
//	Transfer  the source session, plus a destination that already exists
//	Reclaim   an observed Health, and only OwnerLost is accepted
//	Cancel    a deliberate human act
//
// The function that must never exist is the fifth: something that
// clears an owner because a heuristic said the session looked gone. It
// would be four lines, it would look like a tidy-up, and it would evict
// a live agent the first time a laptop slept.
//
// Grepping for a name cannot catch that -- the name is whatever its
// author picks. So this reads the AST: any method on *Store that CLEARS
// an owner must take either a session (saying who is acting) or a
// Health (saying what was observed). A method that takes neither is
// deciding on its own.
func TestOwnershipCannotBeEndedWithoutSayingWhoOrWhy(t *testing.T) {
	root := repoRootFor(t)
	dir := filepath.Join(root, "internal", "task")
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parsing internal/task: %v", err)
	}

	var checked int
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil || fn.Body == nil {
					continue
				}
				if !clearsAnOwner(fn.Body) {
					continue
				}
				checked++
				if !namesSomebodyAccountable(fn.Type) {
					t.Errorf("%s clears a task's owner but takes neither a session nor "+
						"an observed Health.\n"+
						"Ownership may only end when somebody is named: the owner "+
						"releasing it, a source handing it over, a human cancelling, or "+
						"a caller stating it observed OwnerLost. A function that decides "+
						"on its own evicts a live agent the first time a laptop sleeps.",
						fn.Name.Name)
				}
			}
		}
	}
	// If nothing was inspected the check is vacuous, and a refactor that
	// renamed the field would silently disarm it.
	if checked == 0 {
		t.Fatal("no method in internal/task was found clearing an owner; this guard is " +
			"matching nothing and would not notice if one appeared")
	}
	t.Logf("%d ownership-ending methods inspected", checked)
}

// clearsAnOwner reports whether a body clears an EXISTING owner.
//
// # Why only inside a closure counts
//
// Create also writes `t.Owner = Owner{}`, and it must: a task arrives
// unowned, and letting a caller mint ownership outside the atomic path
// is exactly what this file forbids elsewhere. But that is
// INITIALISING a value the method just built, not taking a task away
// from somebody.
//
// The structural difference is real rather than a convenience: every
// operation that touches a STORED task does it inside the callback
// passed to mutate, under the project lock. An assignment at the top
// level of a method body is operating on a local; one inside a function
// literal is operating on the store's copy. So the guard looks only
// inside closures, and Create is out of scope by construction rather
// than by being named.
func clearsAnOwner(body *ast.BlockStmt) bool {
	found := false
	var inClosure int
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			inClosure++
			// Depth is not tracked back down, which is fine: once a
			// body contains a closure, everything after it in the walk
			// that matches is either inside one or is a second
			// initialisation Create-style, and Create has no closure at
			// all.
		}
		as, ok := n.(*ast.AssignStmt)
		if !ok || inClosure == 0 {
			return true
		}
		for i, lhs := range as.Lhs {
			sel, ok := lhs.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Owner" || i >= len(as.Rhs) {
				continue
			}
			lit, ok := as.Rhs[i].(*ast.CompositeLit)
			if !ok || len(lit.Elts) != 0 {
				continue // Owner{...} with fields is a claim, not a clear
			}
			if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "Owner" {
				found = true
			}
		}
		return true
	})
	return found
}

// namesSomebodyAccountable reports whether a signature carries a
// session or an observed health.
func namesSomebodyAccountable(ft *ast.FuncType) bool {
	if ft.Params == nil {
		return false
	}
	for _, p := range ft.Params.List {
		switch tp := p.Type.(type) {
		case *ast.Ident:
			if tp.Name == "Health" || tp.Name == "Owner" {
				return true
			}
		case *ast.SelectorExpr:
			if tp.Sel.Name == "SessionRef" {
				return true
			}
		}
	}
	return false
}

// GitHub stays out of everything that is not the remote adapter.
//
// §53: a code host is not an AI provider. If GitHub reached the
// provider packages, the Codex runtime or the Claude wrapper, then
// "which vendor are we talking to" and "where does the code live" would
// become one question -- and a repository with no remote would stop
// working.
//
// §54 is the other half: the candidate, review and verification
// vocabulary must not depend on a remote either, so internal/integrate
// is checked as well. It models RemoteState abstractly and must not
// learn where that comes from.
func TestGitHubStaysInTheRemoteAdapter(t *testing.T) {
	root := repoRootFor(t)
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-l", "-e",
		"github.com/cli", "-e", "\"gh\"", "-e", "api.github.com",
		"--", "internal/*.go", "internal/**/*.go", ":!*_test.go").Output()
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		switch {
		case f == "":
			continue
		case strings.HasPrefix(f, "internal/remote/"):
			continue
		case strings.HasPrefix(f, "internal/updater/"):
			// The release checker, and a different concern entirely.
			// §55: merging a pull request is not publishing a release,
			// and #86 is the issue that owns distribution. It reads
			// GitHub's releases API and knows nothing about branches,
			// pull requests or merges.
			continue
		}
		t.Errorf("%s reaches GitHub directly. Only internal/remote may; a code host "+
			"is not an AI provider, and a repository with no remote still has "+
			"candidates, reviews and an integration decision.", f)
	}

	// The import direction, checked separately: integrate must not know
	// remote exists.
	for _, pkg := range []string{"internal/integrate", "internal/task", "internal/work", "internal/memory"} {
		imps := productionImporters(t, root, "github.com/yatishgoel/cux/internal/remote", "internal/remote")
		for _, imp := range imps {
			if imp == pkg {
				t.Errorf("%s imports internal/remote; the local vocabulary must work "+
					"without a code host", pkg)
			}
		}
	}
}

// No provider package learns about pull requests.
func TestNoProviderPackageKnowsAboutPullRequests(t *testing.T) {
	root := repoRootFor(t)
	out, _ := exec.Command("git", "-C", root, "grep", "--untracked", "-l", "-e",
		"internal/remote", "-e", "internal/propose",
		"--", "internal/providers/*.go", "internal/providers/**/*.go",
		"internal/codex*/*.go", "internal/wrapper/*.go", ":!*_test.go").Output()
	for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f == "" {
			continue
		}
		t.Errorf("%s imports the remote integration layer. GitHub is not a provider "+
			"concern (§53).", f)
	}
}

// The working tree names no release.
//
// §4 wants one canonical release version, and the way this repository
// gets one is by having the checkout declare none at all: a release
// version exists only at a tag, stamped in by the release workflow. So
// the property to guard is not "the versions agree" — it is "nothing
// here is a version we could publish".
//
// The regression this exists for is specific. cmd/cux carried
// `var version = "0.3.11"` and npm/package.json declared "0.3.11", and
// v0.3.11 is a live published release of inulute/cux with the same five
// artefact names this repository builds. Every build from a checkout
// claimed to be a real binary that exists and is not it, and
// npm/install.js built its download URL — releases/download/v${version}
// — from that same borrowed identity.
//
// Anything that reintroduces a hard-coded release number in either place
// fails here rather than at the moment a user downloads the wrong thing.
func TestTheWorkingTreeDeclaresNoReleaseVersion(t *testing.T) {
	root := repoRootFor(t)

	// The Go side. Tests are never built with the release ldflags, so the
	// value observed here is exactly the compiled-in default.
	if got := buildinfo.Get(); got.Release {
		t.Errorf("the compiled-in version %q is a release version; an unstamped "+
			"build would claim to be a published release", got.Version)
	}
	if buildinfo.IsRelease(buildinfo.DevVersion) {
		t.Errorf("IsRelease accepts the dev default %q, so the guard above can "+
			"never fire", buildinfo.DevVersion)
	}

	// The npm side, which is a separate file in a separate language and
	// has no compiler keeping it honest.
	b, err := os.ReadFile(filepath.Join(root, "npm", "package.json"))
	if err != nil {
		t.Fatalf("reading npm/package.json: %v", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		t.Fatalf("parsing npm/package.json: %v", err)
	}
	if buildinfo.IsRelease(pkg.Version) {
		t.Errorf("npm/package.json declares version %q, a release version. "+
			"npm/install.js downloads releases/download/v%s, so this string "+
			"decides which repository's artefact a user gets.", pkg.Version, pkg.Version)
	}
	if pkg.Version != buildinfo.DevVersion {
		t.Errorf("npm/package.json version is %q; the Go default is %q. "+
			"They are the same fact and must not drift.", pkg.Version, buildinfo.DevVersion)
	}
}

// Installing or upgrading cux is not an AI operation, and must not be
// able to become one.
//
// §42 states the rule and §43 states why it matters: an upgrade must not
// modify Claude credentials, Codex auth, the active account, project
// memory or task ownership. The cheapest way to guarantee that is for
// the code that performs an upgrade to be structurally unable to reach
// any of it — no import, no call, no accident.
//
// Direct imports only. internal/paths legitimately pulls in the provider
// vocabulary, and a transitive check would forbid the updater from
// knowing where its own cache lives.
func TestTheUpdaterCannotReachCredentialsProvidersOrProjectState(t *testing.T) {
	root := repoRootFor(t)

	// Everything that owns something an upgrade must leave alone, plus
	// the two provider runtimes an upgrade has no business starting.
	forbidden := []string{
		"internal/creds",        // Claude credential custody
		"internal/codexstore",   // Codex slot custody
		"internal/codexruntime", // the Codex app-server
		"internal/codexsupervisor",
		"internal/store",     // active account and state
		"internal/switcher",  // account swapping
		"internal/memory",    // shared project memory
		"internal/task",      // task ownership
		"internal/ownership", // the ownership registry
		"internal/wrapper",   // the Claude run loop
		"internal/monitor",   // usage polling
		"internal/providers", // every provider adapter
		"internal/handoff",
		"internal/remote", // the code host is a separate concern from the release host
	}

	for _, pkg := range []string{"internal/updater", "scripts/relver"} {
		dir := filepath.Join(root, pkg)
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, dir, func(fi os.FileInfo) bool {
			return !strings.HasSuffix(fi.Name(), "_test.go")
		}, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parsing %s: %v", pkg, err)
		}
		for _, p := range pkgs {
			for name, f := range p.Files {
				for _, imp := range f.Imports {
					path := strings.Trim(imp.Path.Value, `"`)
					for _, bad := range forbidden {
						if strings.Contains(path, "github.com/yatishgoel/cux/"+bad) {
							t.Errorf("%s imports %s. Installing and upgrading cux must not "+
								"be able to touch credentials, provider runtimes or project "+
								"state (§42, §43).", filepath.Base(name), path)
						}
					}
				}
			}
		}
	}
}

// cux never holds a GitHub token.
//
// `gh auth token` prints one to stdout. The whole reason the release
// resolver shells out to gh — the same reason internal/remote does — is
// that authentication stays keyring-backed and the token never passes
// through cux. A call to that subcommand would undo it in one line, and
// whatever cux then did with the value (log it, cache it, put it in an
// error) is exactly what §25 forbids.
func TestNothingAsksGhForAToken(t *testing.T) {
	root := repoRootFor(t)

	// Match the invocation, not the words. A text search hits the comment
	// in source.go that explains this very rule, and a guard that needs an
	// exemption list is matching the wrong thing -- so this reads string
	// literals out of the syntax tree, where a comment cannot reach.
	err := filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/.git/") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if perr != nil {
			return nil // not our business to police unparseable files here
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var lits []string
			for _, a := range call.Args {
				if b, ok := a.(*ast.BasicLit); ok && b.Kind == token.STRING {
					lits = append(lits, strings.Trim(b.Value, `"`))
				}
			}
			for i := 0; i+1 < len(lits); i++ {
				if lits[i] == "auth" && lits[i+1] == "token" {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s calls `gh auth token`, which prints a GitHub token "+
						"to stdout. cux must never hold, print or persist one (§25).", rel)
				}
			}
			for _, l := range lits {
				if strings.Contains(l, "auth token") {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s passes %q to a command; `gh auth token` prints a "+
						"GitHub token (§25).", rel, l)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The shell installer has no syntax tree, so exclude comment lines by
	// hand -- a `#` line cannot invoke anything.
	for _, sh := range []string{"scripts/install.sh"} {
		b, err := os.ReadFile(filepath.Join(root, sh))
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if strings.Contains(trimmed, "auth token") {
				t.Errorf("%s:%d invokes `gh auth token`, which prints a GitHub "+
					"token (§25): %s", sh, i+1, trimmed)
			}
		}
	}
}
