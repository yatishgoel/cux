package codexlive

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
)

var t0 = time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)

func ev(t *testing.T, method string, params map[string]any) codexevents.Event {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return codexevents.Parse(method, b)
}

func started(t *testing.T) codexevents.Event {
	return ev(t, "turn/started", map[string]any{
		"threadId": "th", "turn": map[string]any{"id": "tu", "status": "inProgress"}})
}

func terminal(t *testing.T, status string, info any) codexevents.Event {
	turn := map[string]any{"id": "tu", "status": status}
	if info != nil {
		turn["error"] = map[string]any{"codexErrorInfo": info}
	}
	return ev(t, "turn/completed", map[string]any{"threadId": "th", "turn": turn})
}

func live() Transport { return Transport{Connected: true, ProcessAlive: true} }

// A turn walks the phases the protocol actually reports.
func TestATurnWalksItsPhases(t *testing.T) {
	s := New("codex", "rt-1")
	s.TurnRequested("th", "tu", t0)
	if got, _ := s.Turn("tu"); got.Phase != PhaseStarting {
		t.Fatalf("after the request: %q, want starting", got.Phase)
	}
	s.Apply(started(t), t0.Add(time.Second))
	if got, _ := s.Turn("tu"); got.Phase != PhaseRunning {
		t.Fatalf("after turn/started: %q", got.Phase)
	}
	s.Apply(terminal(t, "completed", nil), t0.Add(2*time.Second))
	got, _ := s.Turn("tu")
	if got.Phase != PhaseCompleted {
		t.Fatalf("after turn/completed: %q", got.Phase)
	}
	if got.EndedAt.IsZero() {
		t.Error("a finished turn has no end time")
	}
	// And the THREAD is not closed by its turn finishing. 8G: thread
	// lifetime and turn lifetime are different things.
	th, _ := s.Thread("th")
	if th.Closed {
		t.Error("a completed turn closed its thread")
	}
	if th.CurrentTurn != "" {
		t.Errorf("the thread still names turn %q as current", th.CurrentTurn)
	}
}

// The three terminal phases stay apart.
func TestTheThreeTerminalPhasesStayApart(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   TurnPhase
	}{
		{"completed", PhaseCompleted},
		{"failed", PhaseFailed},
		{"interrupted", PhaseInterrupted},
	} {
		s := New("codex", "rt")
		s.Apply(started(t), t0)
		s.Apply(terminal(t, tc.status, nil), t0.Add(time.Second))
		got, _ := s.Turn("tu")
		if got.Phase != tc.want {
			t.Errorf("status %q became phase %q, want %q", tc.status, got.Phase, tc.want)
		}
	}
}

// A terminal turn is final; a late event does not reopen it.
//
// Notification ordering within a thread is not characterised, so a late
// arrival is expected. A turn/started after a turn/completed must not
// resurrect a finished turn.
func TestATerminalTurnIsNotReopened(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(terminal(t, "completed", nil), t0.Add(time.Second))

	if s.Apply(started(t), t0.Add(2*time.Second)) {
		t.Error("a late turn/started was applied to a finished turn")
	}
	if got, _ := s.Turn("tu"); got.Phase != PhaseCompleted {
		t.Errorf("the finished turn became %q", got.Phase)
	}
}

// AwaitingHuman is not a stall, however long it lasts.
//
// The mistake this test exists to prevent kills correct systems: a turn
// waiting on a person is silent by definition.
func TestAwaitingHumanIsNeverAStall(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(ev(t, "thread/status/changed", map[string]any{
		"threadId": "th",
		"status":   map[string]any{"type": "active", "activeFlags": []string{"waitingOnApproval"}},
	}), t0.Add(time.Second))

	if got, _ := s.Turn("tu"); got.Phase != PhaseAwaitingHuman {
		t.Fatalf("phase = %q, want awaiting-human", got.Phase)
	}
	// An hour later, with a five-minute stall threshold.
	a := s.Assess(live(), DefaultLimits(), t0.Add(time.Hour))
	if a.Health != AwaitingHuman {
		t.Fatalf("after an hour of waiting on a person: %q (%s)", a.Health, a.Reason)
	}
	if a.Recovery != RecoveryHumanNeeded {
		t.Errorf("recovery = %q", a.Recovery)
	}
	// And a running turn silent for the same hour IS suspected.
	s2 := New("codex", "rt")
	s2.Apply(started(t), t0)
	if got := s2.Assess(live(), DefaultLimits(), t0.Add(time.Hour)); got.Health != SuspectedStall {
		t.Fatalf("a silent RUNNING turn: %q, want suspected-stall", got.Health)
	}
}

// Answering the human resumes the turn.
func TestProgressAfterAHumanWaitResumesTheTurn(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(ev(t, "thread/status/changed", map[string]any{
		"threadId": "th",
		"status":   map[string]any{"type": "active", "activeFlags": []string{"waitingOnUserInput"}},
	}), t0.Add(time.Second))
	s.Apply(ev(t, "item/agentMessage/delta", map[string]any{
		"threadId": "th", "turnId": "tu"}), t0.Add(2*time.Second))

	got, _ := s.Turn("tu")
	if got.Phase != PhaseRunning {
		t.Errorf("phase = %q, want running", got.Phase)
	}
	if got.HumanReason != "" {
		t.Errorf("the human reason survived the resume: %q", got.HumanReason)
	}
}

// A retryable error keeps the turn alive and counts as progress.
func TestARetryableErrorIsProgressNotFailure(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(ev(t, "error", map[string]any{
		"threadId": "th", "turnId": "tu", "willRetry": true,
		"error": map[string]any{"codexErrorInfo": "server_overloaded"},
	}), t0.Add(4*time.Minute))

	got, _ := s.Turn("tu")
	if got.Phase != PhaseRunning {
		t.Fatalf("a retryable error made the turn %q", got.Phase)
	}
	// The retry refreshed progress, so a threshold measured from the
	// turn's start would now be wrong.
	if a := s.Assess(live(), DefaultLimits(), t0.Add(6*time.Minute)); a.Health != Healthy {
		t.Errorf("health = %q (%s); the retry was progress", a.Health, a.Reason)
	}
}

// Observed facts beat inferences.
//
// A dead process and a lost transport are things cux KNOWS. Reporting
// either as a suspected stall would turn a fact into a guess.
func TestObservedFactsBeatInferences(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	late := t0.Add(time.Hour)

	if a := s.Assess(Transport{Connected: true, ProcessAlive: false}, DefaultLimits(), late); a.Health != RuntimeExited {
		t.Errorf("a dead process reported %q", a.Health)
	}
	if a := s.Assess(Transport{Connected: false, ProcessAlive: true}, DefaultLimits(), late); a.Health != TransportLost {
		t.Errorf("a lost connection reported %q", a.Health)
	}
}

// A failure's class drives the SUGGESTION, and only a suggestion.
func TestAFailureSuggestsRecoveryAndExecutesNone(t *testing.T) {
	for _, tc := range []struct {
		info string
		want Recovery
	}{
		{"usage_limit_exceeded", RecoveryAnotherAccount},
		{"unauthorized", RecoveryReauthenticate},
		{"http_connection_failed", RecoveryWait},
		{"context_window_exceeded", RecoveryNone},
	} {
		s := New("codex", "rt")
		s.Apply(started(t), t0)
		s.Apply(terminal(t, "failed", tc.info), t0.Add(time.Second))

		a := s.Assess(live(), DefaultLimits(), t0.Add(2*time.Second))
		if a.Health != TerminalError {
			t.Errorf("%s: health = %q", tc.info, a.Health)
		}
		if a.Recovery != tc.want {
			t.Errorf("%s: recovery = %q, want %q", tc.info, a.Recovery, tc.want)
		}
	}
}

// An idle runtime is healthy however long it is silent.
func TestAnIdleRuntimeIsHealthy(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(ev(t, "thread/started", map[string]any{"threadId": "th"}), t0)
	if a := s.Assess(live(), DefaultLimits(), t0.Add(24*time.Hour)); a.Health != Healthy {
		t.Errorf("an idle runtime after a day: %q (%s)", a.Health, a.Reason)
	}
}

// Unknown events are progress and do not crash anything.
func TestAnUnknownEventIsProgress(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(ev(t, "thread/telepathy/established", map[string]any{
		"threadId": "th", "turnId": "tu"}), t0.Add(4*time.Minute))

	if got, _ := s.Turn("tu"); got.Phase != PhaseRunning {
		t.Errorf("an unknown event changed the phase to %q", got.Phase)
	}
	if a := s.Assess(live(), DefaultLimits(), t0.Add(6*time.Minute)); a.Health != Healthy {
		t.Errorf("an unknown event did not count as progress: %q", a.Health)
	}
}

// A subagent keeps its parent.
func TestASubagentKeepsItsParent(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(ev(t, "thread/started", map[string]any{
		"threadId": "child", "parentThreadId": "parent"}), t0)

	child, ok := s.Thread("child")
	if !ok || child.Parent != "parent" {
		t.Fatalf("child parent = %q", child.Parent)
	}
	parent, ok := s.Thread("parent")
	if !ok || len(parent.Children) != 1 || parent.Children[0] != "child" {
		t.Fatalf("parent children = %v", parent.Children)
	}
	// Recorded once, however many events repeat it.
	s.Apply(ev(t, "thread/status/changed", map[string]any{
		"threadId": "child", "parentThreadId": "parent"}), t0.Add(time.Second))
	parent, _ = s.Thread("parent")
	if len(parent.Children) != 1 {
		t.Errorf("the child was recorded %d times", len(parent.Children))
	}
}

// Closing a thread does not decide its turn's outcome.
func TestClosingAThreadDoesNotDecideItsTurn(t *testing.T) {
	s := New("codex", "rt")
	s.Apply(started(t), t0)
	s.Apply(ev(t, "thread/closed", map[string]any{"threadId": "th"}), t0.Add(time.Second))

	got, _ := s.Turn("tu")
	if got.Phase.Terminal() {
		t.Errorf("closing the thread gave its turn the outcome %q, which Codex never reported", got.Phase)
	}
	th, _ := s.Thread("th")
	if !th.Closed {
		t.Error("the thread was not recorded as closed")
	}
}

// A report carries identifiers and no content.
//
// Asserted as an absence, over the whole rendered value: a status
// surface that printed a prompt, a reply or a token would be a status
// surface that leaked, and the way that happens is somebody adding a
// field for debugging.
func TestAReportCarriesNoContent(t *testing.T) {
	s := New("codex", "rt-1")
	s.Apply(started(t), t0)
	// Events whose payloads are full of content.
	s.Apply(ev(t, "item/agentMessage/delta", map[string]any{
		"threadId": "th", "turnId": "tu", "delta": "the secret model reply"}), t0)
	s.Apply(ev(t, "thread/tokenUsage/updated", map[string]any{
		"threadId": "th", "turnId": "tu",
		"tokenUsage": map[string]any{
			"total": map[string]any{"totalTokens": 42},
			"last":  map[string]any{"totalTokens": 42},
		}}), t0)

	rendered := fmt.Sprintf("%+v", s.Report(live(), DefaultLimits(), t0.Add(time.Second)))
	for _, forbidden := range []string{"secret model reply", "delta"} {
		if strings.Contains(rendered, forbidden) {
			t.Errorf("the report contains %q:\n%s", forbidden, rendered)
		}
	}
	// It does carry the operational facts.
	for _, want := range []string{"th", "tu", "running", "42"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("the report is missing %q:\n%s", want, rendered)
		}
	}
}
