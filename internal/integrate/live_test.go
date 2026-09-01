package integrate_test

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
	"github.com/yatishgoel/cux/internal/integrate"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// The first live cross-provider code review.
//
// # Why this needs its own approval
//
// §20. Every earlier live boundary moved cux's OWN records: a summary,
// a memory pack, a task instruction. This one sends SOURCE CODE -- a
// diff -- from work one vendor authored to a different vendor to read.
// That is a data boundary none of the earlier approvals covered, and
// treating them as if they did is the drift the gate exists to stop.
//
//	CUX_TEST_REVIEW_I_APPROVE   exactly "yes"
//	CUX_TEST_CODEX_BIN          the real Codex binary
//	CUX_TEST_REVIEW_SLOT        the Codex slot that will REVIEW
//
// # Synthetic code, deliberately
//
// §53: no proprietary cux source crosses providers for the first proof.
// The repository is six lines of Go with one obvious bug, created by
// this test. What is being proved is that the binding, the isolation
// and the findings work -- not that a model can spot a bug.
const (
	envReviewApprove = "CUX_TEST_REVIEW_I_APPROVE"
	envReviewSlot    = "CUX_TEST_REVIEW_SLOT"
)

func TestTheFirstLiveCrossProviderReview(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	if os.Getenv(envReviewApprove) != "yes" {
		t.Skipf("%s must be exactly \"yes\": this sends a source diff to a different "+
			"vendor than the one that authored it", envReviewApprove)
	}
	codexBin := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if codexBin == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	slotEnv := strings.TrimSpace(os.Getenv(envReviewSlot))
	if slotEnv == "" {
		t.Skipf("set %s to the reviewing Codex slot", envReviewSlot)
	}
	var slot int
	if _, err := fmt.Sscanf(slotEnv, "%d", &slot); err != nil || slot <= 0 {
		t.Fatalf("%s=%q is not a slot", envReviewSlot, slotEnv)
	}

	// --- A synthetic repository with an obvious bug ----------------------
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
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("calc.go", "package calc\n\n// Average returns the mean of xs.\nfunc Average(xs []int) int {\n\tsum := 0\n\tfor _, x := range xs {\n\t\tsum += x\n\t}\n\treturn sum / len(xs)\n}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")

	// The "author" introduces an off-by-one that is easy to see and
	// impossible to mistake for style.
	git("checkout", "-q", "-b", "feature")
	write("calc.go", "package calc\n\n// Average returns the mean of xs.\nfunc Average(xs []int) int {\n\tsum := 0\n\tfor i := 0; i < len(xs)-1; i++ {\n\t\tsum += xs[i]\n\t}\n\treturn sum / len(xs)\n}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "rewrite the loop")

	// --- Capture, in the real cux root under a throwaway project ---------
	is, err := integrate.OpenFor(ws)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := paths.WorkspaceMemoryDir(is.Project())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("%s already exists; this test refuses to write into an existing project", dir)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	authorSession := provider.SessionRef{Provider: provider.Claude, ID: "synthetic-author"}
	c, err := is.Capture(integrate.CaptureOptions{
		TaskID: "synthetic-review-task", Author: authorSession, Dir: ws, Target: "main",
		Summary: "Rewrote the loop. Behaviour unchanged.",
	})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}

	// --- The pack, and the stop conditions -------------------------------
	pack, err := integrate.BuildReviewPack(ws, c, "keep Average correct", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !pack.Matches() {
		t.Fatal("the review pack does not match its own hash")
	}
	if pack.Diff == "" {
		t.Fatal("the pack carries no diff; there would be nothing to review")
	}
	if pack.DiffTruncated {
		t.Fatal("a six-line diff was truncated; something is wrong with the bounds")
	}
	rendered := pack.Render()
	t.Logf("PACK %s — %d bytes would leave cux\n%s", pack.ID, pack.Bytes(), rendered)
	for _, forbidden := range []string{"bearer", "authorization", "refresh_token", "api_key", "BEGIN"} {
		if strings.Contains(strings.ToLower(rendered), forbidden) {
			t.Fatalf("the pack contains %q; refusing to send", forbidden)
		}
	}
	if !strings.Contains(rendered, "READ-ONLY") {
		t.Fatal("the pack does not tell the reviewer it may not change anything")
	}

	// --- The reviewer, in its own detached checkout ----------------------
	//
	// Never the author's. The reviewer's runtime gets a directory this
	// test will delete, so the worst a confused reviewer can do is
	// dirty something disposable.
	co, err := integrate.CheckoutAt(ws, c.Facts.Head)
	if err != nil {
		t.Fatalf("review checkout: %v", err)
	}
	defer co.Close()
	if co.Dir == ws {
		t.Fatal("the reviewer was pointed at the author's checkout")
	}

	authorFileBefore, err := os.ReadFile(filepath.Join(ws, "calc.go"))
	if err != nil {
		t.Fatal(err)
	}

	prompt := rendered + "\n\nAnswer in this exact shape and nothing else:\n" +
		"VERDICT: approve|request-changes\n" +
		"FINDING: <one line naming the file and what is wrong, or 'none'>\n"

	answer, threadID := runCodexReview(t, codexBin, slot, co.Dir, prompt)
	t.Logf("reviewer thread %s said:\n%s", threadID, answer)

	// --- What the reviewer made of it ------------------------------------
	low := strings.ToLower(answer)
	if !strings.Contains(low, "request-changes") {
		t.Errorf("the reviewer approved a loop that drops the last element:\n%s", answer)
	}
	if !strings.Contains(low, "calc.go") {
		t.Errorf("the finding does not name the file:\n%s", answer)
	}

	// --- Record it, and check the binding --------------------------------
	got, err := is.AttachReview(c.ID, integrate.Review{
		Head:    c.Facts.Head,
		Verdict: integrate.RequestChanges,
		Reviewer: integrate.Reviewer{Kind: integrate.ReviewerModel,
			Session: provider.SessionRef{Provider: provider.Codex, ID: threadID}},
		Summary: "the reviewer reported the loop drops the last element",
		Scope:   "the diff, read in an isolated checkout",
		Findings: []integrate.Finding{{Severity: integrate.SeverityBlocking,
			Path: "calc.go", Summary: "the loop stops one element early", Checkable: true}},
	})
	if err != nil {
		t.Fatalf("AttachReview: %v", err)
	}
	if got.Stage != integrate.StageChangesRequested {
		t.Errorf("stage = %s", got.Stage)
	}
	rs := got.Reviewed()
	if len(rs.Blocking) != 1 {
		t.Errorf("%d blocking reviews", len(rs.Blocking))
	}
	if rs.Independent() != 0 {
		t.Error("a request-changes counted as an approval")
	}
	d := integrate.Decide(got, integrate.DefaultPolicy(), integrate.DriftReport{Drift: integrate.DriftNone})
	if d.Ready {
		t.Error("a candidate with changes requested was declared ready")
	}

	// --- §21: the reviewer changed nothing --------------------------------
	authorFileAfter, err := os.ReadFile(filepath.Join(ws, "calc.go"))
	if err != nil {
		t.Fatal(err)
	}
	if string(authorFileAfter) != string(authorFileBefore) {
		t.Error("the reviewer modified the author's file")
	}
	cmd := exec.Command("git", "status", "--porcelain=v1", "-uall")
	cmd.Dir = ws
	if out, _ := cmd.Output(); strings.TrimSpace(string(out)) != "" {
		t.Errorf("the author's worktree is dirty after the review:\n%s", out)
	}
	if work.RevParse(ws, "HEAD") != c.Facts.Head {
		t.Error("the author's HEAD moved during the review")
	}
}

// runCodexReview spends one read-only turn and returns what it said.
func runCodexReview(t *testing.T, exe string, slot int, dir, prompt string) (answer, threadID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sup, err := codexsupervisor.Start(ctx, codexsupervisor.Options{Slot: slot, Exe: exe, WorkDir: dir})
	if err != nil {
		t.Fatalf("supervisor: %v", err)
	}
	defer sup.Stop() //nolint:errcheck

	src := codexevents.NewSource(sup.Client(), 4096)
	defer src.Close()

	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	// read-only sandbox, so the reviewer is prevented from writing by
	// the runtime as well as by the prompt and the disposable checkout.
	if err := sup.Client().Call(ctx, "thread/start", map[string]any{
		"approvalPolicy": "never", "sandbox": "read-only",
	}, &started); err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	threadID = started.Thread.ID

	res, err := sup.StartTurn(ctx, threadID, []map[string]any{{"type": "text", "text": prompt}})
	if err != nil {
		t.Fatalf("turn/start: %v", err)
	}
	turnID := res.Turn.ID

	var seq []string
	deadline := time.After(8 * time.Minute)
	for {
		select {
		case e, open := <-src.Events():
			if !open {
				t.Fatalf("the connection ended first:\n%s", strings.Join(seq, "\n"))
			}
			line := e.Method
			if e.Status != "" {
				line += " status=" + string(e.Status)
			}
			seq = append(seq, line)
			if e.AwaitingHuman {
				t.Fatalf("the review stopped for %s and nobody is here:\n%s",
					e.HumanReason, strings.Join(seq, "\n"))
			}
			if e.Terminal && (e.TurnID == turnID || (e.TurnID == "" && e.ThreadID == threadID)) {
				if e.Status != codexevents.StatusCompleted {
					t.Fatalf("the review turn ended %s:\n%s", e.Status, strings.Join(seq, "\n"))
				}
				goto done
			}
		case <-deadline:
			t.Fatalf("the review did not finish:\n%s", strings.Join(seq, "\n"))
		}
	}
done:
	var read json.RawMessage
	if err := sup.Client().Call(ctx, "thread/read", map[string]any{"threadId": threadID}, &read); err != nil {
		t.Fatalf("thread/read: %v", err)
	}
	return string(read), threadID
}
