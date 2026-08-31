package codexruntime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/codexlive"
	"github.com/yatishgoel/cux/internal/codexproto"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/provider"
)

// The first authenticated managed turn.
//
// # This does not run by accident
//
// Three things must all be true, and the third exists only so that
// setting the first two by habit is not enough:
//
//	CUX_TEST_CODEX_BIN   the real binary, as every Level 1 test needs
//	CUX_TEST_LEVEL4_SLOT the slot number, stated explicitly
//	CUX_TEST_LEVEL4_I_APPROVE=yes
//
// It spends the account's quota. It is the first operation in the
// project that makes the model work, and Phase 10's brief requires
// explicit user approval before it is ever run once.
//
// # What it proves and what it costs
//
// The prompt asks for a fixed string and nothing else: no tools, no
// shell, no repository access. The point is to characterise the EVENT
// SEQUENCE, not to get an answer, so the cheapest possible turn is the
// right turn.
//
// The native ~/.codex is fingerprinted around the whole thing AND its
// credential is exercised afterwards -- because Phase 9 learned that a
// fingerprint cannot detect server-side revocation, and the only real
// check is using the credential.
//
// The SLOT's auth.json may legitimately change: Codex owns that
// lifecycle and a turn is exactly when it would rotate. That is
// recorded, not failed.
const (
	envLevel4Slot    = "CUX_TEST_LEVEL4_SLOT"
	envLevel4Approve = "CUX_TEST_LEVEL4_I_APPROVE"

	// level4Prompt is deliberately the most boring possible turn.
	level4Prompt = "Reply with exactly this and nothing else: CUX_CODEX_LEVEL4_OK"
	level4Expect = "CUX_CODEX_LEVEL4_OK"
)

func TestTheFirstAuthenticatedManagedTurn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	exe := realBinary(t)
	slotNum := os.Getenv(envLevel4Slot)
	if strings.TrimSpace(slotNum) == "" {
		t.Skipf("set %s to the active slot to run the first managed turn", envLevel4Slot)
	}
	if os.Getenv(envLevel4Approve) != "yes" {
		t.Skipf("%s must be exactly \"yes\": this spends the account's quota", envLevel4Approve)
	}
	var slot int
	if _, err := fmt.Sscanf(slotNum, "%d", &slot); err != nil || slot <= 0 {
		t.Fatalf("%s=%q is not a slot number", envLevel4Slot, slotNum)
	}

	// --- BEFORE ---------------------------------------------------------
	st, err := codexstore.Load()
	if err != nil {
		t.Fatal(err)
	}
	sl, err := st.Get(slot)
	if err != nil {
		t.Fatal(err)
	}
	if !sl.Custody.Active() {
		t.Fatalf("slot %d is not active: %+v", slot, sl.Custody)
	}
	slotHome, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	nativeHome := nativeCodexHome(t)

	nativeBefore := hashFile(t, filepath.Join(nativeHome, "auth.json"))
	slotBefore := hashFile(t, filepath.Join(slotHome, "auth.json"))
	t.Logf("BEFORE native auth %s", nativeBefore)
	t.Logf("BEFORE slot   auth %s", slotBefore)
	t.Logf("BEFORE slot   identity account=%s workspace=%s", sl.AccountID, sl.WorkspaceID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	// Both credentials work before, so "still works after" means
	// something.
	assertCredentialWorks(t, ctx, exe, nativeHome, "native")
	assertCredentialWorks(t, ctx, exe, slotHome, "slot")

	// --- THE RUNTIME ----------------------------------------------------
	root, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	sock, err := SocketPath(root, "l4")
	if err != nil {
		t.Skipf("socket budget: %v", err)
	}

	rt, err := Start(ctx, Config{
		Exe: exe, Home: slotHome, HomeKind: ActiveSlotHome, Slot: slot,
		Transport: Unix, SocketPath: sock, RuntimeRoot: root,
		ClientName: "cux-level4",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = rt.Stop()
		}
	}()

	auth := rt.Client().Authority()
	if !auth.Valid() || auth.AccountID != sl.AccountID || auth.Slot != slot {
		t.Fatalf("the runtime authority does not match the slot: %+v", auth)
	}

	src := codexevents.NewSource(rt.Client(), 4096)
	defer src.Close()
	live := codexlive.New(provider.Codex, sock)

	// --- THE TURN -------------------------------------------------------
	var thread struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := rt.Client().Call(ctx, "thread/start", map[string]any{}, &thread); err != nil {
		t.Fatalf("thread/start: %v", err)
	}
	threadID := thread.Thread.ID
	t.Logf("thread %s", threadID)

	// The SHARED response type, not an inline struct.
	//
	// The first real run had its own inline struct here reading
	// "turnId", got an empty string, matched no terminal event and
	// waited out the deadline -- while the turn completed perfectly. A
	// shape used in two places gets misread in one of them, so there is
	// one now, and codexevents' fixture test decodes the same type.
	var startRes codexevents.TurnStartResponse
	turnErr := rt.Client().CallRuntime(ctx, appserver.RuntimeRequest{
		Op: appserver.OpTurnStart, ForAccount: sl.AccountID, ForSlot: slot,
		Params: map[string]any{
			"threadId": threadID,
			"input":    []map[string]any{{"type": "text", "text": level4Prompt}},
		},
	}, &startRes)
	if turnErr != nil {
		t.Fatalf("turn/start: %v", turnErr)
	}
	turnID := startRes.Turn.ID
	if turnID == "" {
		t.Fatalf("turn/start named no turn: %+v", startRes)
	}
	t.Logf("turn %s (status %s)", turnID, startRes.Turn.Status)
	live.TurnRequested(threadID, turnID, time.Now())

	// --- THE EVENT SEQUENCE ---------------------------------------------
	var sequence []string
	var sawRefreshRequest bool
	var reply string
	deadline := time.After(8 * time.Minute)
	done := false
	for !done {
		select {
		case e, open := <-src.Events():
			if !open {
				t.Fatal("the connection ended before the turn did")
			}
			now := time.Now()
			live.Apply(e, now)
			// The sequence records METHOD and shape, never content.
			line := e.Method
			if e.Status != "" {
				line += " status=" + string(e.Status)
			}
			if e.ErrClass != "" {
				line += " err=" + string(e.ErrClass)
			}
			if e.WillRetry {
				line += " willRetry"
			}
			if e.AwaitingHuman {
				line += " awaitingHuman=" + e.HumanReason
			}
			if e.Tokens != nil {
				line += fmt.Sprintf(" tokens=%d", e.Tokens.Total)
			}
			sequence = append(sequence, line)

			if e.Method == codexproto.AuthTokensRefresh {
				sawRefreshRequest = true
			}
			// Matched on the turn id, and ALSO on a terminal event for
			// this thread whose turn id is empty: a terminal event cux
			// cannot attribute is still a terminal event, and waiting
			// out an eight-minute deadline for a turn that finished is
			// worse than attributing it by thread.
			if e.Terminal && (e.TurnID == turnID || (e.TurnID == "" && e.ThreadID == threadID)) {
				done = true
			}
		case <-deadline:
			t.Fatalf("the turn did not finish. sequence so far:\n%s", strings.Join(sequence, "\n"))
		}
	}

	t.Logf("EVENT SEQUENCE (%d):\n%s", len(sequence), strings.Join(sequence, "\n"))
	if d := src.Drops(); d > 0 {
		t.Errorf("%d events were dropped during a single turn; the buffer is too small", d)
	}

	turn, ok := live.Turn(turnID)
	if !ok {
		t.Fatal("the live state never saw the turn")
	}
	t.Logf("turn phase=%s tokens=%d err=%s", turn.Phase, turn.Tokens.Total.TotalTokens, turn.ErrClass)
	if turn.Phase != codexlive.PhaseCompleted {
		t.Errorf("the turn ended %s", turn.Phase)
	}

	// The reply, read from the thread rather than from the deltas: the
	// event stream deliberately drops content.
	var read json.RawMessage
	if err := rt.Client().Call(ctx, codexproto.ThreadRead, map[string]any{"threadId": threadID}, &read); err == nil {
		if strings.Contains(string(read), level4Expect) {
			reply = level4Expect
		}
	}
	if reply != level4Expect {
		t.Errorf("the model did not reply with the expected sentinel; the turn ran regardless")
	}

	// --- REFRESH BOUNDARY ------------------------------------------------
	if sawRefreshRequest {
		t.Errorf("the server asked cux to refresh. cux refuses that by design; if the turn could not "+
			"continue because of it, that is architectural evidence and Phase 10 must stop and report. "+
			"sequence:\n%s", strings.Join(sequence, "\n"))
	}

	if err := rt.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	stopped = true
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("the socket survived Stop: %v", err)
	}

	// --- AFTER ----------------------------------------------------------
	nativeAfter := hashFile(t, filepath.Join(nativeHome, "auth.json"))
	slotAfter := hashFile(t, filepath.Join(slotHome, "auth.json"))
	t.Logf("AFTER native auth %s", nativeAfter)
	t.Logf("AFTER slot   auth %s (rotation here is legitimate: Codex owns this lifecycle)", slotAfter)

	if nativeAfter != nativeBefore {
		t.Errorf("the native auth.json changed: %s -> %s", nativeBefore, nativeAfter)
	}
	// A fingerprint cannot see revocation. Phase 9 learned that the
	// expensive way, so the credential is USED.
	assertCredentialWorks(t, ctx, exe, nativeHome, "native (after)")
	assertCredentialWorks(t, ctx, exe, slotHome, "slot (after)")
}

// assertCredentialWorks asks a real server for rate limits, which needs
// a credential and spends no quota.
func assertCredentialWorks(t *testing.T, ctx context.Context, exe, home, label string) {
	t.Helper()
	root, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)

	rt, err := Start(ctx, Config{
		Exe: exe, Home: home, HomeKind: FixtureHome,
		Transport: Stdio, ClientName: "cux-credcheck",
	})
	if err != nil {
		t.Fatalf("%s: could not start a server: %v", label, err)
	}
	defer rt.Stop() //nolint:errcheck

	var res json.RawMessage
	if err := rt.Client().Call(ctx, codexproto.AccountRateRead, map[string]any{}, &res); err != nil {
		t.Fatalf("%s credential does not work: %v", label, err)
	}
	t.Logf("%s credential authenticates", label)
}

func nativeCodexHome(t *testing.T) string {
	t.Helper()
	h, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(h, ".codex")
}

func hashFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "absent"
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))[:16]
}
