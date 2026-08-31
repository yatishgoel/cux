package handoff_test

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
	"github.com/yatishgoel/cux/internal/handoff"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// The first live cross-provider handoff.
//
// # Three switches, and the third is the point
//
//	CUX_TEST_CODEX_BIN            the real binary
//	CUX_TEST_HANDOFF_SLOT         which active slot receives it
//	CUX_TEST_HANDOFF_I_APPROVE    exactly "yes"
//
// It sends an envelope to a destination provider and spends a turn.
// Phase 10's Level-4 approval covered one turn on one account and says
// nothing about moving context between vendors, which is a different
// question with a different answer.
//
// # Synthetic on purpose
//
// The workspace is a throwaway git repository created by this test, so
// the machine-captured half is real -- a real branch, a real HEAD, real
// changed paths -- while describing nothing about any actual project.
// The point is to prove the mechanism, not to move information.
const (
	envHandoffSlot    = "CUX_TEST_HANDOFF_SLOT"
	envHandoffApprove = "CUX_TEST_HANDOFF_I_APPROVE"
)

func TestTheFirstLiveCrossProviderHandoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	exe := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if exe == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	slotEnv := os.Getenv(envHandoffSlot)
	if strings.TrimSpace(slotEnv) == "" {
		t.Skipf("set %s to the destination slot", envHandoffSlot)
	}
	if os.Getenv(envHandoffApprove) != "yes" {
		t.Skipf("%s must be exactly \"yes\": this sends context to another vendor and spends a turn", envHandoffApprove)
	}
	var slot int
	if _, err := fmt.Sscanf(slotEnv, "%d", &slot); err != nil || slot <= 0 {
		t.Fatalf("%s=%q is not a slot", envHandoffSlot, slotEnv)
	}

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
	git("init", "-q", "-b", "handoff-demo")
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("# synthetic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "README.md")
	git("commit", "-q", "-m", "synthetic base")
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// --- Build the envelope ----------------------------------------------
	source := handoff.Source{
		Provider: provider.Claude,
		Session:  provider.SessionRef{Provider: provider.Claude, ID: "synthetic-source-session"},
		Account:  provider.AccountRef{Provider: provider.Claude, AccountID: "synthetic-account"},
	}
	verified := handoff.Capture(ws, source)
	asserted := handoff.Asserted{
		Objective: "Prove that a cux handoff envelope can carry an objective across providers.",
		Decisions: []string{
			"The envelope carries file paths only, never file contents.",
			"Verified and asserted context are kept separate.",
		},
		NegativeKnowledge: []string{
			"Native cross-account Codex thread continuity is unproven, so this is a handoff and not a resume.",
		},
		OpenQuestions: []string{"None; this is a mechanism test."},
		NextActions:   []string{"Reply with the objective and this next action, and create no files."},
	}
	env, err := handoff.Build("synthetic-work-1", verified, asserted)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	// --- Stop conditions, checked before anything is sent -----------------
	if !env.Matches() {
		t.Fatal("the envelope does not match its own content hash")
	}
	if env.Redactions != 0 {
		t.Fatalf("%d redactions in a synthetic envelope; the content is not what this test wrote", env.Redactions)
	}
	preview := env.Summary()
	t.Logf("ENVELOPE %s\n%s", env.ID, preview)
	for _, forbidden := range []string{"BEGIN", "Bearer", "token", "secret", "password"} {
		if strings.Contains(strings.ToLower(preview), strings.ToLower(forbidden)) {
			t.Fatalf("the preview contains %q; refusing to send", forbidden)
		}
	}

	// --- The destination --------------------------------------------------
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sup, err := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: slot, Exe: exe, WorkDir: ws})
	if err != nil {
		t.Fatalf("destination supervisor: %v", err)
	}
	defer sup.Stop() //nolint:errcheck

	// The envelope must not have changed between preview and execution.
	if !env.Matches() {
		t.Fatal("the envelope changed after the preview; the approval no longer applies")
	}

	src := codexevents.NewSource(sup.Client(), 4096)
	defer src.Close()

	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := sup.Client().Call(ctx, "thread/start", map[string]any{}, &started); err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	threadID := started.Thread.ID
	t.Logf("destination thread %s", threadID)

	res, err := sup.StartTurn(ctx, threadID, []map[string]any{
		{"type": "text", "text": prompt(env)},
	})
	if err != nil {
		t.Fatalf("turn/start: %v", err)
	}
	turnID := res.Turn.ID
	t.Logf("destination turn %s", turnID)

	// --- Wait for the terminal event --------------------------------------
	var sequence []string
	deadline := time.After(8 * time.Minute)
	for {
		select {
		case e, open := <-src.Events():
			if !open {
				t.Fatalf("the connection ended first. sequence:\n%s", strings.Join(sequence, "\n"))
			}
			line := e.Method
			if e.Status != "" {
				line += " status=" + string(e.Status)
			}
			sequence = append(sequence, line)
			if e.Method == "account/chatgptAuthTokens/refresh" {
				t.Errorf("the server asked cux to refresh; cux refuses that by design")
			}
			if e.Terminal && (e.TurnID == turnID || (e.TurnID == "" && e.ThreadID == threadID)) {
				t.Logf("SEQUENCE (%d):\n%s", len(sequence), strings.Join(sequence, "\n"))
				if e.Status != codexevents.StatusCompleted {
					t.Fatalf("the destination turn ended %s", e.Status)
				}
				goto done
			}
		case <-deadline:
			t.Fatalf("the destination turn did not finish. sequence:\n%s", strings.Join(sequence, "\n"))
		}
	}
done:

	// --- What the destination made of it ----------------------------------
	var read json.RawMessage
	if err := sup.Client().Call(ctx, "thread/read", map[string]any{"threadId": threadID}, &read); err != nil {
		t.Fatalf("thread/read: %v", err)
	}
	body := string(read)
	if !strings.Contains(body, "Prove that a cux handoff envelope") {
		t.Errorf("the destination did not reflect the objective back")
	}

	// The lineage: a handoff, and NOT a native continuation.
	item, _ := work.New("synthetic-work-1", verified.Workspace, asserted.Objective)
	item.Record(work.Transition{
		Kind: work.Handoff, EnvelopeID: env.ID,
		From: source.Session,
		To:   provider.SessionRef{Provider: provider.Codex, ID: threadID},
	})
	if item.Lineage[0].Kind.ContinuesNativeSession() {
		t.Fatal("the recorded transition claims native continuity")
	}
	t.Logf("work lineage: %s -> %s (%s)",
		source.Session.ID, threadID, item.Lineage[0].Kind.Describe())

	// No file was created in the synthetic workspace beyond what this
	// test wrote.
	entries, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name() {
		case ".git", "README.md", "notes.txt":
		default:
			t.Errorf("the destination created %s despite being told not to", e.Name())
		}
	}
}

// prompt renders the envelope as the destination's opening context.
//
// Explicitly labelled as a handoff, so the destination is not told it
// is continuing a conversation it has never seen.
func prompt(e handoff.Envelope) string {
	return "You are receiving a cux HANDOFF. You did not participate in the earlier session; " +
		"what follows is a structured summary of it.\n\n" + e.Summary() +
		"\nCreate no files and run no commands. Reply with the objective and the next action, and nothing else."
}
