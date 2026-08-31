package memory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/codexsupervisor"
	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// The first live dual-provider shared-memory test.
//
// # Why this needs its own approval
//
// §51. Phase 12 proved one handoff: cux assembled a summary of one
// session and gave it to one destination. This is a different act.
// Durable memory means the SAME cux-stored knowledge can be injected
// into two vendors, repeatedly, from a store that outlives every
// session -- and an approval for a one-off transfer is not an approval
// for that.
//
// So the approval is separate, and the gate is separate:
//
//	CUX_TEST_MEMORY_I_APPROVE      exactly "yes"
//	CUX_TEST_CODEX_BIN             the real Codex binary
//	CUX_TEST_MEMORY_SLOT           which active Codex slot receives it
//	CUX_TEST_CLAUDE_BIN            the real Claude binary (default: claude)
//
// Phase 10's Level-4 approval covered one turn on one account. Phase
// 12's covered one envelope to one vendor. Neither covers this, and
// treating them as if they did is exactly the drift §51 exists to stop.
//
// # Synthetic on purpose
//
// The memory below is about a cache that does not exist, in a throwaway
// repository this test creates. Nothing proprietary leaves the machine.
// The point is to prove the mechanism -- that both providers receive the
// same pack and can act on it -- not to move information.
const (
	envMemApprove = "CUX_TEST_MEMORY_I_APPROVE"
	envMemSlot    = "CUX_TEST_MEMORY_SLOT"
	envClaudeBin  = "CUX_TEST_CLAUDE_BIN"
)

// The synthetic knowledge, from §50.
const (
	synthDecision = "Use SQLite for the synthetic cache."
	synthNegative = "Do not use Redis for this synthetic test."
	synthAction   = "Verify the cache schema."
)

func TestBothProvidersConsumeTheSameMemoryPack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	if os.Getenv(envMemApprove) != "yes" {
		t.Skipf("%s must be exactly \"yes\": this injects cux-stored knowledge into TWO "+
			"vendors and spends a turn on each", envMemApprove)
	}
	codexBin := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if codexBin == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	slotEnv := strings.TrimSpace(os.Getenv(envMemSlot))
	if slotEnv == "" {
		t.Skipf("set %s to the destination Codex slot", envMemSlot)
	}
	var slot int
	if _, err := fmt.Sscanf(slotEnv, "%d", &slot); err != nil || slot <= 0 {
		t.Fatalf("%s=%q is not a slot", envMemSlot, slotEnv)
	}
	claudeBin := strings.TrimSpace(os.Getenv(envClaudeBin))
	if claudeBin == "" {
		claudeBin = "claude"
	}

	// --- The REAL cux root, and a throwaway project inside it ------------
	//
	// The first version pointed $HOME at a temp directory so no real
	// memory could be touched. That also hid the Codex slot store, and
	// the test could not find the account it was told to use -- an
	// isolation that isolated the wrong thing.
	//
	// So the store is the real one, and safety comes from the workspace
	// instead: a throwaway git repository with no remote keys on its own
	// path, so work.ProjectID gives it an id nothing else can collide
	// with. It gets its own directory under the memory root and is
	// removed on the way out.
	//
	// This is the better test anyway. It exercises the path a user's
	// `cux remember` takes rather than a redirected copy of it.

	// --- A synthetic workspace -------------------------------------------
	ws := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = ws
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=cux", "GIT_AUTHOR_EMAIL=cux@example.test",
			"GIT_COMMITTER_NAME=cux", "GIT_COMMITTER_EMAIL=cux@example.test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "memory-demo")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# synthetic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("commit", "-q", "-m", "synthetic base")

	// --- The memory ------------------------------------------------------
	store, err := memory.OpenFor(ws)
	if err != nil {
		t.Fatalf("OpenFor: %v", err)
	}
	// The throwaway project's memory does not outlive the test.
	dir, err := paths.WorkspaceMemoryDir(store.Project())
	if err != nil {
		t.Fatalf("WorkspaceMemoryDir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("%s already exists; this test refuses to write into an existing "+
			"project's memory", dir)
	}
	t.Logf("synthetic project %s at %s", store.Project(), dir)
	for _, e := range []memory.Entry{
		{Kind: memory.KindDecision, Text: synthDecision,
			Because:    "One file, no server, and every other store in cux is already a plain file.",
			Provenance: memory.Provenance{Source: memory.SourceHuman}},
		{Kind: memory.KindNegative, Text: synthNegative,
			Because:    "It needs a running server, which this harness cannot assume.",
			Provenance: memory.Provenance{Source: memory.SourceHuman}},
		{Kind: memory.KindNextAction, Text: synthAction,
			Provenance: memory.Provenance{Source: memory.SourceHuman}},
	} {
		if _, err := store.Remember(e); err != nil {
			t.Fatalf("Remember: %v", err)
		}
	}

	pack, err := store.BuildPack(memory.PackQuery{})
	if err != nil {
		t.Fatalf("BuildPack: %v", err)
	}

	// --- Stop conditions, checked before anything leaves the machine -----
	if !pack.Matches() {
		t.Fatal("the pack does not match its own content hash")
	}
	if pack.Len() != 3 {
		t.Fatalf("the pack holds %d entries, want the 3 this test stored", pack.Len())
	}
	rendered := pack.Render()
	t.Logf("PACK %s\n%s", pack.ID, rendered)
	for _, forbidden := range []string{"BEGIN", "bearer", "authorization", "api_key", "refresh_token"} {
		if strings.Contains(strings.ToLower(rendered), forbidden) {
			t.Fatalf("the pack contains %q; refusing to send", forbidden)
		}
	}
	if !strings.Contains(rendered, "NOT a continuation") {
		t.Fatal("the pack does not tell either receiver that this is not a continuation")
	}

	ask := "\n\nAnswer in two lines, and nothing else:\n" +
		"DECISION: <the decision recorded above, verbatim>\n" +
		"NEXT: <the next action recorded above, verbatim>\n" +
		"Create no files and run no commands."
	prompt := "You are receiving PROJECT CONTEXT that cux assembled. " +
		"You did not participate in any earlier session and there is nothing to recall.\n\n" +
		rendered + ask

	// --- Destination one: Codex -------------------------------------------
	codexAnswer, codexThread := runCodex(t, codexBin, slot, ws, prompt)

	// The pack must not have changed between the two injections. If it
	// had, the two providers would have received different knowledge
	// and the comparison below would be meaningless.
	if !pack.Matches() {
		t.Fatal("the pack changed after the first injection; the approval no longer applies")
	}

	// --- Destination two: Claude ------------------------------------------
	claudeAnswer := runClaude(t, claudeBin, ws, prompt)

	// --- What both made of it ---------------------------------------------
	for name, answer := range map[string]string{"codex": codexAnswer, "claude": claudeAnswer} {
		low := strings.ToLower(answer)
		if !strings.Contains(low, "sqlite") {
			t.Errorf("%s did not report the recorded decision:\n%s", name, answer)
		}
		if !strings.Contains(low, "schema") {
			t.Errorf("%s did not report the recorded next action:\n%s", name, answer)
		}
		if strings.Contains(low, "redis") && !strings.Contains(low, "not use redis") &&
			!strings.Contains(low, "do not use redis") {
			t.Errorf("%s proposed the approach memory said not to:\n%s", name, answer)
		}
	}

	// --- The record of what each was told ---------------------------------
	claudeSess := provider.SessionRef{Provider: provider.Claude, ID: "synthetic-claude-print"}
	codexSess := provider.SessionRef{Provider: provider.Codex, ID: codexThread}
	for _, s := range []provider.SessionRef{codexSess, claudeSess} {
		if err := store.RecordInjection(pack, s, "synthetic-work-1"); err != nil {
			t.Fatalf("RecordInjection: %v", err)
		}
	}
	injections, err := store.Injections()
	if err != nil {
		t.Fatal(err)
	}
	if len(injections) != 2 {
		t.Fatalf("%d injections recorded, want 2", len(injections))
	}
	// The whole claim of this test: ONE pack, TWO providers.
	if injections[0].PackID != injections[1].PackID {
		t.Fatalf("the two providers received different packs: %s and %s",
			injections[0].PackID, injections[1].PackID)
	}
	if injections[0].PackID != pack.ID {
		t.Fatalf("the recorded pack id %s is not the one that was built (%s)",
			injections[0].PackID, pack.ID)
	}
	t.Logf("both providers received pack %s", pack.ID)

	// --- Neither is described as a continuation ---------------------------
	item, _ := work.New("synthetic-work-1", store.Workspace(), "prove dual-provider memory")
	for _, to := range []provider.SessionRef{codexSess, claudeSess} {
		item.Record(work.Transition{Kind: work.NewSession, To: to, Reason: "memory-pack"})
	}
	for _, tr := range item.Lineage {
		if tr.Kind.ContinuesNativeSession() {
			t.Fatal("a session that merely received a memory pack was recorded as continuing one")
		}
	}

	// --- Nothing was written to the workspace -----------------------------
	entries, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case ".git", "README.md":
		default:
			t.Errorf("a destination created %s despite being told not to", e.Name())
		}
	}
}

// runCodex spends one turn on a managed Codex runtime and returns what
// it said.
func runCodex(t *testing.T, exe string, slot int, ws, prompt string) (answer, threadID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sup, err := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: slot, Exe: exe, WorkDir: ws})
	if err != nil {
		t.Fatalf("codex supervisor: %v", err)
	}
	defer sup.Stop() //nolint:errcheck

	src := codexevents.NewSource(sup.Client(), 4096)
	defer src.Close()

	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	// An approval policy that matches what the prompt asks for.
	//
	// The first run of this test hung for its whole eight-minute
	// deadline after the model had already answered: the deltas
	// arrived, then thread/status/changed, then nothing. A turn that
	// stops for an approval nobody is there to give never reaches
	// turn/completed, and the harness could not say so because it
	// logged only method names.
	//
	// cux does not model Codex's approval or sandbox systems and does
	// not want to -- these go through as raw values, exactly as
	// codexthreads treats them.
	if err := sup.Client().Call(ctx, "thread/start", map[string]any{
		"approvalPolicy": "never",
		"sandbox":        "read-only",
	}, &started); err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	threadID = started.Thread.ID

	res, err := sup.StartTurn(ctx, threadID, []map[string]any{{"type": "text", "text": prompt}})
	if err != nil {
		t.Fatalf("turn/start: %v", err)
	}
	turnID := res.Turn.ID

	var sequence []string
	deadline := time.After(8 * time.Minute)
	for {
		select {
		case e, open := <-src.Events():
			if !open {
				t.Fatalf("the codex connection ended first. sequence:\n%s", strings.Join(sequence, "\n"))
			}
			line := e.Method
			if e.Status != "" {
				line += " status=" + string(e.Status)
			}
			if e.AwaitingHuman {
				line += " awaiting=" + e.HumanReason
			}
			sequence = append(sequence, line)
			if e.Method == "account/chatgptAuthTokens/refresh" {
				t.Errorf("the server asked cux to refresh; cux refuses that by design")
			}
			if e.AwaitingHuman {
				// Fail now rather than at the deadline. Nobody is going
				// to answer, and eight minutes of waiting to say so
				// costs a turn AND hides the reason.
				t.Fatalf("the turn stopped for %s and there is no human here to answer. sequence:\n%s",
					e.HumanReason, strings.Join(sequence, "\n"))
			}
			if e.Terminal && (e.TurnID == turnID || (e.TurnID == "" && e.ThreadID == threadID)) {
				if e.Status != codexevents.StatusCompleted {
					t.Fatalf("the codex turn ended %s. sequence:\n%s", e.Status, strings.Join(sequence, "\n"))
				}
				goto done
			}
		case <-deadline:
			t.Fatalf("the codex turn did not finish. sequence:\n%s", strings.Join(sequence, "\n"))
		}
	}
done:
	var read json.RawMessage
	if err := sup.Client().Call(ctx, "thread/read", map[string]any{"threadId": threadID}, &read); err != nil {
		t.Fatalf("thread/read: %v", err)
	}
	return string(read), threadID
}

// runClaude spends one non-interactive Claude turn and returns what it
// said.
//
// Print mode rather than the wrapper's PTY: this test is about what a
// provider does with a pack, and driving a terminal UI to find out
// would make the harness the thing most likely to fail.
func runClaude(t *testing.T, exe, ws, prompt string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "-p", prompt)
	cmd.Dir = ws
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("claude -p: %v\n%s", err, out)
	}
	return string(out)
}
