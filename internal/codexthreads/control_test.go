package codexthreads

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/provider"
)

// controlClient may authenticate, because resume/fork/steer are not
// read-only and the policy correctly refuses them otherwise. A fixture
// holds no credential, which is exactly when they are safe to exercise.
func controlClient(t *testing.T) (*appserver.Fake, *appserver.Client) {
	t.Helper()
	f, tr := appserver.NewFake()
	c := appserver.New(tr, appserver.Options{
		Owner: appserver.NotOwned{}, MayAuthenticate: true,
		// A steer spends quota, so the fixture client carries the same
		// authority a real active-slot runtime would.
		Authority: appserver.RuntimeAuthority{Slot: 1, AccountID: "acct-1", Home: "/slot-1"},
	})
	t.Cleanup(func() { c.Close(); f.Close() })
	return f, c
}

func resumeReply(threadID string) map[string]any {
	return map[string]any{
		"thread":         oneThread(threadID),
		"model":          "gpt-5.6-sol",
		"modelProvider":  "openai",
		"cwd":            "/work/project",
		"approvalPolicy": "on-request",
		"sandbox":        map[string]any{"mode": "workspace-write"},
	}
}

// THE load-bearing one: resume must not start a turn.
//
// Phase 8's resume means "this thread becomes the runtime's business
// again", not "resume and continue generating". turn/start is a
// separate method, classified separately, and refused on any connection
// holding a credential cux does not own — so a resume that implicitly
// started one would route straight around the auth gate.
func TestResumeNeverStartsATurn(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/resume", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, resumeReply("t1"))
	})

	if _, err := Resume(testCtx(t), c, ref("t1")); err != nil {
		t.Fatal(err)
	}
	for _, fr := range f.Received() {
		switch strings.ToLower(fr.Method) {
		case "turn/start", "thread/start", "turn/steer", "review/start", "thread/compact/start":
			t.Fatalf("resume emitted %s", fr.Method)
		}
	}
	// Exactly one request went out, and it was the resume.
	var sent []string
	for _, fr := range f.Received() {
		if fr.Method != "" {
			sent = append(sent, fr.Method)
		}
	}
	if len(sent) != 1 || sent[0] != "thread/resume" {
		t.Errorf("resume sent %v, want exactly [thread/resume]", sent)
	}
}

// Fork is likewise a copy, not a continuation.
func TestForkNeverStartsATurn(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/fork", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, resumeReply("child"))
	})

	child, parent, err := Fork(testCtx(t), c, ref("parent"))
	if err != nil {
		t.Fatal(err)
	}
	if child.Thread.Ref.Provider != provider.Codex {
		t.Errorf("the child is not provider-qualified: %+v", child.Thread.Ref)
	}
	if child.Thread.Ref.ID != "child" {
		t.Errorf("child id = %q", child.Thread.Ref.ID)
	}
	if parent.ID != "parent" || parent.Provider != provider.Codex {
		t.Errorf("the parent relation was lost: %+v", parent)
	}
	for _, fr := range f.Received() {
		if strings.EqualFold(fr.Method, "turn/start") {
			t.Fatal("fork emitted turn/start")
		}
	}
}

// A fork that hands back the parent's own id is not a fork.
func TestAForkThatReturnsTheParentIsRefused(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/fork", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, resumeReply("same"))
	})
	if _, _, err := Fork(testCtx(t), c, ref("same")); err == nil {
		t.Fatal("a fork that returned the parent's id was accepted")
	}
}

// Resume and fork carry Codex's settings without reinterpreting them.
func TestResumeCarriesCodexsSettingsVerbatim(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/resume", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, resumeReply("t1"))
	})
	got, err := Resume(testCtx(t), c, ref("t1"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "gpt-5.6-sol" || got.ModelProvider != "openai" || got.Cwd != "/work/project" {
		t.Errorf("settings dropped: %+v", got)
	}
	if got.ApprovalPolicy != "on-request" {
		t.Errorf("approvalPolicy = %q", got.ApprovalPolicy)
	}
	// A structured value is carried as its own JSON rather than parsed
	// into an enum cux would have to maintain across versions.
	if !strings.Contains(got.Sandbox, "workspace-write") {
		t.Errorf("sandbox = %q", got.Sandbox)
	}
}

// Bad references and bad answers are refused rather than guessed at.
func TestControlRefusesBadReferencesAndBadAnswers(t *testing.T) {
	f, c := controlClient(t)
	f.HandleDefault(func(req appserver.Frame) []appserver.Frame {
		// A response with no thread at all.
		return appserver.Reply(req, map[string]any{"model": "m"})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	for _, bad := range []provider.SessionRef{
		{Provider: provider.Claude, ID: "x"},
		{Provider: provider.Codex, ID: ""},
		{},
	} {
		if _, err := Resume(ctx, c, bad); err == nil {
			t.Errorf("Resume(%+v) succeeded", bad)
		} else if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Resume(%+v) reached the wire instead of refusing", bad)
		}
		if _, _, err := Fork(ctx, c, bad); err == nil {
			t.Errorf("Fork(%+v) succeeded", bad)
		}
	}
	// A malformed answer: no thread id.
	if _, err := Resume(ctx, c, ref("t1")); err == nil {
		t.Error("a resume answer with no thread was accepted")
	}
}

// A server that refuses a resume is reported, not swallowed.
func TestAServerRefusalReachesTheCaller(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/resume", func(req appserver.Frame) []appserver.Frame {
		return appserver.Fail(req, -32602, "no such thread")
	})
	_, err := Resume(testCtx(t), c, ref("gone"))
	if err == nil {
		t.Fatal("a refused resume was reported as success")
	}
	if !strings.Contains(err.Error(), "no such thread") {
		t.Errorf("err = %v, want the server's reason", err)
	}
}

// A disconnect during a resume releases the caller.
func TestADisconnectDuringResumeReleasesTheCaller(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("thread/resume", func(appserver.Frame) []appserver.Frame { return nil })

	done := make(chan error, 1)
	go func() { _, err := Resume(testCtx(t), c, ref("t1")); done <- err }()
	time.Sleep(50 * time.Millisecond)
	f.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a resume returned success after a disconnect")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a resume was left blocked by a disconnect")
	}
}

// Interrupt names a TURN, not a process, and will not guess which.
//
// Claude interrupts a process — a signal that stops whatever it was
// doing. Codex ends a turn identified by thread AND turn while the
// runtime carries on. A caller that does not know which turn is running
// does not know what it is stopping.
func TestInterruptRequiresBothThreadAndTurn(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("turn/interrupt", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := Interrupt(ctx, c, ref("t1"), ""); err == nil {
		t.Error("interrupt with no turn id was accepted")
	}
	if err := Interrupt(ctx, c, provider.SessionRef{Provider: provider.Codex}, "turn-1"); err == nil {
		t.Error("interrupt with no thread id was accepted")
	}
	if err := Interrupt(ctx, c, ref("t1"), "turn-1"); err != nil {
		t.Fatalf("a well-formed interrupt failed: %v", err)
	}

	var sent map[string]any
	for _, fr := range f.Received() {
		if fr.Method == "turn/interrupt" {
			_ = json.Unmarshal(fr.Params, &sent)
		}
	}
	if sent["threadId"] != "t1" || sent["turnId"] != "turn-1" {
		t.Errorf("interrupt sent %+v, want both identifiers", sent)
	}
}

// A duplicate interrupt, a wrong turn and a server refusal all reach
// the caller as errors rather than being smoothed over.
func TestInterruptSurfacesServerRefusals(t *testing.T) {
	f, c := controlClient(t)
	calls := 0
	f.Handle("turn/interrupt", func(req appserver.Frame) []appserver.Frame {
		calls++
		if calls == 1 {
			return appserver.Reply(req, map[string]any{})
		}
		return appserver.Fail(req, -32602, "no active turn with that id")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if err := Interrupt(ctx, c, ref("t1"), "turn-1"); err != nil {
		t.Fatal(err)
	}
	err := Interrupt(ctx, c, ref("t1"), "turn-1")
	if err == nil {
		t.Fatal("a duplicate interrupt was reported as success")
	}
	if !strings.Contains(err.Error(), "no active turn") {
		t.Errorf("err = %v", err)
	}
}

// Steer carries the precondition that stops input reaching the wrong
// turn, and refuses to send without it.
//
// expectedTurnId is Codex's own: "the request fails when it does not
// match the currently active turn". That precondition is why steer is a
// separate capability from Claude's keystroke injection, which has no
// notion of which turn is being typed into.
func TestSteerRequiresTheExpectedTurnPrecondition(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("turn/steer", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"turnId": "turn-2"})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := Steer(ctx, c, testActor, ref("t1"), "", []UserInput{Text("hello")}); err == nil {
		t.Error("steer without the expected turn id was accepted")
	}
	if _, err := Steer(ctx, c, testActor, ref("t1"), "turn-1", nil); err == nil {
		t.Error("steer with no input was accepted")
	}

	turn, err := Steer(ctx, c, testActor, ref("t1"), "turn-1", []UserInput{Text("hello")})
	if err != nil {
		t.Fatal(err)
	}
	if turn != "turn-2" {
		t.Errorf("turn = %q", turn)
	}

	var sent map[string]any
	for _, fr := range f.Received() {
		if fr.Method == "turn/steer" {
			_ = json.Unmarshal(fr.Params, &sent)
		}
	}
	if sent["expectedTurnId"] != "turn-1" {
		t.Errorf("the precondition was not sent: %+v", sent)
	}
}

// A steer whose precondition no longer holds is refused by the server,
// and that refusal reaches the caller.
func TestASteerAgainstAMovedOnTurnIsRefused(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("turn/steer", func(req appserver.Frame) []appserver.Frame {
		return appserver.Fail(req, -32602, "expectedTurnId does not match the active turn")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := Steer(ctx, c, testActor, ref("t1"), "stale", []UserInput{Text("x")}); err == nil {
		t.Fatal("a stale steer was reported as success")
	}
}

// A steer the server accepts but names no turn for is refused: cux will
// not report a turn id it does not have.
func TestASteerWithNoTurnIdInTheAnswerIsRefused(t *testing.T) {
	f, c := controlClient(t)
	f.Handle("turn/steer", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{})
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := Steer(ctx, c, testActor, ref("t1"), "turn-1", []UserInput{Text("x")}); err == nil {
		t.Fatal("a steer answer with no turn id was accepted")
	}
}

// Every control operation is refused on a connection that holds a
// credential cux does not own — before anything reaches the wire.
func TestControlIsRefusedOnACredentialHoldingConnection(t *testing.T) {
	f, tr := appserver.NewFake()
	defer f.Close()
	// MayAuthenticate false: a managed home.
	c := appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}})
	defer c.Close() //nolint:errcheck
	f.HandleDefault(func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, resumeReply("t1"))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if _, err := Resume(ctx, c, ref("t1")); !errors.Is(err, appserver.ErrMethodNotPermitted) {
		t.Errorf("Resume = %v, want ErrMethodNotPermitted", err)
	}
	if _, _, err := Fork(ctx, c, ref("t1")); !errors.Is(err, appserver.ErrMethodNotPermitted) {
		t.Errorf("Fork = %v, want ErrMethodNotPermitted", err)
	}
	if err := Interrupt(ctx, c, ref("t1"), "turn-1"); !errors.Is(err, appserver.ErrMethodNotPermitted) {
		t.Errorf("Interrupt = %v, want ErrMethodNotPermitted", err)
	}
	// Steer is refused for a different reason, and the difference is
	// the Phase 10 boundary: it is not merely a method this connection
	// may not send, it is an operation reachable ONLY through the typed
	// runtime capability, and this connection holds no authority for it.
	if _, err := Steer(ctx, c, testActor, ref("t1"), "turn-1", []UserInput{Text("x")}); !errors.Is(err, appserver.ErrNoRuntimeAuthority) {
		t.Errorf("Steer = %v, want ErrNoRuntimeAuthority", err)
	}
	// Nothing reached the wire.
	//
	// Given a moment first: the fixture records frames on its own
	// reader goroutine, so checking the instant the calls return is a
	// race that lets a transmitted frame go unseen. A refusal that
	// arrives AFTER the write is no refusal at all, and this is the
	// assertion that says so.
	time.Sleep(200 * time.Millisecond)
	for _, fr := range f.Received() {
		if fr.Method != "" {
			t.Errorf("%s was transmitted from a credential-holding connection", fr.Method)
		}
	}
}

var testActor = Actor{AccountID: "acct-1", Slot: 1}

func ref(id string) provider.SessionRef {
	return provider.SessionRef{Provider: provider.Codex, ID: id}
}

// testCtx bounds every request a test makes.
//
// Unbounded contexts in tests have wedged three sabotage runs in this
// phase: a guard removed by sabotage lets a call reach a fixture that
// never answers, and the test then hangs for ever instead of failing.
// The client blocking there is CORRECT — it is the test that must have
// a deadline.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
