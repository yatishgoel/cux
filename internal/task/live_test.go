package task_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/codexsupervisor"
	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/task"
	"github.com/yatishgoel/cux/internal/work"
)

// The first live dual-provider coordination test.
//
// # Why this needs its own approval
//
// §51. Every earlier approval was for ONE runtime at a time: Phase 10's
// managed turn, Phase 12's one envelope to one vendor, Phase 13's one
// pack to two vendors in sequence. This runs Claude and Codex
// CONCURRENTLY under cux's coordination, and concurrency is the thing
// being tested rather than an implementation detail of it.
//
//	CUX_TEST_COORD_I_APPROVE   exactly "yes"
//	CUX_TEST_CODEX_BIN         the real Codex binary
//	CUX_TEST_COORD_SLOT        the Codex slot to use
//	CUX_TEST_CLAUDE_BIN        the Claude binary (default: claude)
//
// # What it does NOT test
//
// Concurrent WRITING. §52 makes that a separate boundary with a
// separate approval, and both synthetic tasks here are read-only and
// are told to create no files. Nothing in this test touches a
// repository beyond reading it.
const (
	envCoordApprove = "CUX_TEST_COORD_I_APPROVE"
	envCoordSlot    = "CUX_TEST_COORD_SLOT"
)

// The two synthetic tasks, from §50.
const (
	claudePhrase = "CLAUDE_TASK_DONE"
	codexPhrase  = "CODEX_TASK_DONE"
)

func TestBothProvidersCoordinateOnSeparateTasks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	if os.Getenv(envCoordApprove) != "yes" {
		t.Skipf("%s must be exactly \"yes\": this runs Claude AND Codex concurrently "+
			"under cux coordination and spends a turn on each", envCoordApprove)
	}
	codexBin := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if codexBin == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	slotEnv := strings.TrimSpace(os.Getenv(envCoordSlot))
	if slotEnv == "" {
		t.Skipf("set %s to the Codex slot", envCoordSlot)
	}
	var slot int
	if _, err := fmt.Sscanf(slotEnv, "%d", &slot); err != nil || slot <= 0 {
		t.Fatalf("%s=%q is not a slot", envCoordSlot, slotEnv)
	}
	claudeBin := strings.TrimSpace(os.Getenv("CUX_TEST_CLAUDE_BIN"))
	if claudeBin == "" {
		claudeBin = "claude"
	}

	// --- A throwaway project, in the REAL cux root -----------------------
	//
	// Real, so this exercises the path a user's `cux tasks` takes rather
	// than a redirected copy — the lesson from Phase 13's harness, which
	// isolated $HOME and thereby hid the Codex slot store it needed.
	// Safety comes from the workspace: a repository with no remote keys
	// on its own path, so nothing can collide with it.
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
	git("init", "-q", "-b", "coordination-demo")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# synthetic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("commit", "-q", "-m", "synthetic base")

	ts, err := task.OpenFor(ws)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := memory.OpenFor(ws)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := paths.WorkspaceMemoryDir(ts.Project())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("%s already exists; this test refuses to write into an existing project", dir)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Logf("synthetic project %s at %s", ts.Project(), dir)

	// --- Shared project memory, seen by both -----------------------------
	if _, err := ms.Remember(memory.Entry{
		Kind: memory.KindConstraint, Text: "Reply with the exact phrase and nothing else.",
		Provenance: memory.Provenance{Source: memory.SourceHuman},
	}); err != nil {
		t.Fatal(err)
	}
	pack, err := ms.BuildPack(memory.PackQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !pack.Matches() || pack.Empty() {
		t.Fatal("the shared pack is empty or does not match its own hash")
	}

	// --- Two tasks, one work objective -----------------------------------
	const workID = "synthetic-coordination"
	taskA, err := ts.Create(task.Task{
		Title: "Reply exactly: " + claudePhrase, WorkID: workID, Intent: task.IntentReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := ts.Create(task.Task{
		Title: "Reply exactly: " + codexPhrase, WorkID: workID, Intent: task.IntentReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	if taskA.ID == taskB.ID {
		t.Fatal("the two tasks share an id")
	}

	// --- Stop conditions, before anything leaves the machine -------------
	rendered := pack.Render()
	t.Logf("PACK %s\n%s", pack.ID, rendered)
	for _, forbidden := range []string{"bearer", "authorization", "refresh_token", "api_key", "BEGIN"} {
		if strings.Contains(strings.ToLower(rendered), forbidden) {
			t.Fatalf("the shared pack contains %q; refusing to send", forbidden)
		}
	}

	prompt := func(phrase string) string {
		return "You are receiving PROJECT CONTEXT that cux assembled. You did not " +
			"participate in any earlier session and there is nothing to recall.\n\n" +
			rendered + "\n\nYour task: reply with exactly " + phrase +
			" and nothing else. Create no files and run no commands."
	}

	// --- Both providers, concurrently ------------------------------------
	claudeSession := provider.SessionRef{Provider: provider.Claude, ID: "synthetic-claude-print"}

	var wg sync.WaitGroup
	var claudeOut, codexOut, codexThread string
	var claudeErr, codexErr error

	wg.Add(2)
	go func() {
		defer wg.Done()
		// Claude claims A only.
		cur, err := ts.Get(taskA.ID)
		if err != nil {
			claudeErr = err
			return
		}
		if _, err := ts.Claim(taskA.ID, cur.Version, task.Owner{
			Session: claudeSession, Workspace: ws,
		}); err != nil {
			claudeErr = fmt.Errorf("claude could not claim A: %w", err)
			return
		}
		claudeOut, claudeErr = runClaudePrint(claudeBin, ws, prompt(claudePhrase))
	}()
	go func() {
		defer wg.Done()
		codexOut, codexThread, codexErr = runCodexTurn(t, codexBin, slot, ws, prompt(codexPhrase),
			func(threadID string) error {
				cur, err := ts.Get(taskB.ID)
				if err != nil {
					return err
				}
				_, err = ts.Claim(taskB.ID, cur.Version, task.Owner{
					Session:   provider.SessionRef{Provider: provider.Codex, ID: threadID},
					Workspace: ws,
				})
				return err
			})
	}()
	wg.Wait()

	if claudeErr != nil {
		t.Fatalf("claude: %v", claudeErr)
	}
	if codexErr != nil {
		t.Fatalf("codex: %v", codexErr)
	}

	// --- Ownership: one each, and never crossed --------------------------
	a, err := ts.Get(taskA.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ts.Get(taskB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Owner.Session != claudeSession {
		t.Errorf("task A is owned by %v, want the Claude session", a.Owner.Session)
	}
	if b.Owner.Session.Provider != provider.Codex || b.Owner.Session.ID != codexThread {
		t.Errorf("task B is owned by %v, want codex %s", b.Owner.Session, codexThread)
	}
	if a.Owner.Session == b.Owner.Session {
		t.Fatal("one session owns both tasks")
	}
	// Both leases live at once. That is the claim of this test.
	if !a.Owner.Held() || !b.Owner.Held() {
		t.Fatal("the two claims did not coexist")
	}
	t.Logf("claude owns %s, codex owns %s — concurrently", a.ID, b.ID)

	// --- Each did its own task, not the other's --------------------------
	if !strings.Contains(claudeOut, claudePhrase) {
		t.Errorf("claude did not complete its task:\n%s", claudeOut)
	}
	if strings.Contains(claudeOut, codexPhrase) {
		t.Errorf("claude produced the OTHER task's phrase:\n%s", claudeOut)
	}
	if !strings.Contains(codexOut, codexPhrase) {
		t.Errorf("codex did not complete its task:\n%s", codexOut)
	}
	if strings.Contains(codexOut, claudePhrase) {
		t.Errorf("codex produced the OTHER task's phrase:\n%s", codexOut)
	}

	// --- Completion updates the right task only --------------------------
	doneA, err := ts.Finish(a.ID, a.Version, claudeSession, true, task.Result{
		Verified: true, Summary: "replied with the requested phrase",
	})
	if err != nil {
		t.Fatal(err)
	}
	stillB, err := ts.Get(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillB.State.Terminal() {
		t.Errorf("finishing task A finished task B as well: B is %s", stillB.State)
	}
	if doneA.State != task.StateDone {
		t.Errorf("task A is %s", doneA.State)
	}

	// --- No files created ------------------------------------------------
	entries, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case ".git", "README.md":
		default:
			t.Errorf("a provider created %s despite being told not to", e.Name())
		}
	}
}

func runClaudePrint(exe, dir, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-p", prompt)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("claude -p: %w\n%s", err, out)
	}
	return string(out), nil
}

// runCodexTurn spends one managed turn, calling claim once the thread
// id exists.
//
// The claim happens AFTER the thread is started, because the thread id
// IS the session identity -- there is nothing to claim with before it.
func runCodexTurn(t *testing.T, exe string, slot int, dir, prompt string, claim func(string) error) (out, threadID string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sup, serr := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: slot, Exe: exe, WorkDir: dir})
	if serr != nil {
		return "", "", fmt.Errorf("supervisor: %w", serr)
	}
	defer sup.Stop() //nolint:errcheck

	src := codexevents.NewSource(sup.Client(), 4096)
	defer src.Close()

	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := sup.Client().Call(ctx, "thread/start", map[string]any{
		"approvalPolicy": "never", "sandbox": "read-only",
	}, &started); err != nil {
		return "", "", fmt.Errorf("thread/start: %w", err)
	}
	threadID = started.Thread.ID
	if err := claim(threadID); err != nil {
		return "", threadID, fmt.Errorf("codex could not claim its task: %w", err)
	}

	res, terr := sup.StartTurn(ctx, threadID, []map[string]any{{"type": "text", "text": prompt}})
	if terr != nil {
		return "", threadID, fmt.Errorf("turn/start: %w", terr)
	}
	turnID := res.Turn.ID

	var seq []string
	deadline := time.After(8 * time.Minute)
	for {
		select {
		case e, open := <-src.Events():
			if !open {
				return "", threadID, fmt.Errorf("the connection ended first:\n%s", strings.Join(seq, "\n"))
			}
			line := e.Method
			if e.Status != "" {
				line += " status=" + string(e.Status)
			}
			if e.AwaitingHuman {
				return "", threadID, fmt.Errorf("the turn stopped for %s and nobody is here to answer:\n%s",
					e.HumanReason, strings.Join(seq, "\n"))
			}
			seq = append(seq, line)
			if e.Terminal && (e.TurnID == turnID || (e.TurnID == "" && e.ThreadID == threadID)) {
				if e.Status != codexevents.StatusCompleted {
					return "", threadID, fmt.Errorf("the turn ended %s:\n%s", e.Status, strings.Join(seq, "\n"))
				}
				goto done
			}
		case <-deadline:
			return "", threadID, fmt.Errorf("the turn did not finish:\n%s", strings.Join(seq, "\n"))
		}
	}
done:
	var read json.RawMessage
	if err := sup.Client().Call(ctx, "thread/read", map[string]any{"threadId": threadID}, &read); err != nil {
		return "", threadID, fmt.Errorf("thread/read: %w", err)
	}
	return string(read), threadID, nil
}

var _ = work.Workspace
