package codexlive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/provider"
)

// Replaying the real Level-4 turn offline, through production code.
//
// This is what the CORRECTED harness would have concluded during the
// live run. It needs no network and no quota: the shapes were captured
// once, and replaying them through the same parser and the same state
// machine answers the question a second turn would have answered.

type recorded struct {
	Provenance    string `json:"_provenance"`
	Notifications []struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	} `json:"notifications"`
}

func loadRecording(t *testing.T) recorded {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "turn_sequence.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r recorded
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	if r.Provenance == "" {
		t.Fatal("no provenance; a fixture nobody can source is somebody's guess")
	}
	if len(r.Notifications) == 0 {
		t.Fatal("the recording is empty")
	}
	return r
}

// The recorded turn reaches Completed, matched to the right turn.
//
// The exact failure of the live run inverted: the harness decoded no
// turn id, matched no terminal event and timed out. Here the id comes
// from the turn/start response fixture and the terminal event is found.
func TestReplayingTheRecordedTurnReachesCompleted(t *testing.T) {
	rec := loadRecording(t)

	// The turn id, decoded the way production does.
	b, err := os.ReadFile(filepath.Join("..", "codexevents", "testdata", "turn_start_response.json"))
	if err != nil {
		t.Fatal(err)
	}
	var startRes codexevents.TurnStartResponse
	if err := json.Unmarshal(b, &startRes); err != nil {
		t.Fatal(err)
	}
	if startRes.Turn.ID == "" {
		t.Fatal("the turn id decoded empty; this is the live failure, reproduced")
	}

	s := New(provider.Codex, "replay")
	now := t0
	var threadID string
	s.TurnRequested("", startRes.Turn.ID, now)

	var matchedTerminal bool
	var sawTurnStarted bool
	var tokensSeen int64
	for _, n := range rec.Notifications {
		now = now.Add(time.Second)
		e := codexevents.Parse(n.Method, n.Params)
		s.Apply(e, now)

		if e.Method == "thread/started" {
			threadID = e.ThreadID
		}
		if e.Method == "turn/started" {
			if matchedTerminal {
				t.Error("turn/started arrived after the terminal event")
			}
			sawTurnStarted = true
		}
		if e.Tokens != nil {
			tokensSeen = e.Tokens.Total.TotalTokens
		}
		if e.Terminal && e.TurnID == startRes.Turn.ID {
			matchedTerminal = true
		}
	}

	if !sawTurnStarted {
		t.Error("no turn/started in the recording")
	}
	if !matchedTerminal {
		t.Fatal("no terminal event matched the turn; this is exactly what timed out live")
	}
	if threadID == "" {
		t.Error("no thread id")
	}

	turn, ok := s.Turn(startRes.Turn.ID)
	if !ok {
		t.Fatal("the state machine never saw the turn")
	}
	if turn.Phase != PhaseCompleted {
		t.Fatalf("final phase = %q, want completed", turn.Phase)
	}
	// The token reading is the bug that mattered. Non-zero here, from a
	// fixture whose numbers are all distinct and non-zero.
	if tokensSeen == 0 {
		t.Error("the replay parsed zero tokens; that is the shape bug, back")
	}
	if turn.Tokens.Total.TotalTokens != tokensSeen {
		t.Errorf("the state kept %d tokens, the stream carried %d", turn.Tokens.Total.TotalTokens, tokensSeen)
	}

	// And the whole runtime reads healthy afterwards: a completed turn
	// is not a stall, however long the silence that follows.
	if a := s.Assess(Transport{Connected: true, ProcessAlive: true}, DefaultLimits(), now.Add(time.Hour)); a.Health != Healthy {
		t.Errorf("after a completed turn: %q (%s)", a.Health, a.Reason)
	}
}

// Semantic ordering, not incidental counts.
//
// The number of delta chunks is not a property of anything; the order
// of the lifecycle events is.
func TestTheRecordedSequenceOrdersTheLifecycle(t *testing.T) {
	rec := loadRecording(t)
	index := map[string]int{}
	for i, n := range rec.Notifications {
		if _, seen := index[n.Method]; !seen {
			index[n.Method] = i
		}
	}
	for _, tc := range []struct{ before, after string }{
		{"thread/started", "turn/started"},
		{"turn/started", "item/started"},
		{"turn/started", "turn/completed"},
		{"item/started", "turn/completed"},
		{"thread/tokenUsage/updated", "turn/completed"},
	} {
		b, okB := index[tc.before]
		a, okA := index[tc.after]
		if !okB || !okA {
			t.Errorf("the recording lost %s or %s", tc.before, tc.after)
			continue
		}
		if b >= a {
			t.Errorf("%s (at %d) did not precede %s (at %d)", tc.before, b, tc.after, a)
		}
	}
	// turn/completed is last among the lifecycle events.
	last := index["turn/completed"]
	for m, i := range index {
		switch m {
		case "turn/started", "item/started", "item/completed", "thread/tokenUsage/updated":
			if i > last {
				t.Errorf("%s came after the terminal event", m)
			}
		}
	}
}

// A late event cannot reopen the replayed turn.
func TestALateEventCannotReopenTheReplayedTurn(t *testing.T) {
	rec := loadRecording(t)
	s := New(provider.Codex, "replay")
	now := t0
	for _, n := range rec.Notifications {
		now = now.Add(time.Second)
		s.Apply(codexevents.Parse(n.Method, n.Params), now)
	}
	// Replay the whole thing again: every event is now "late".
	for _, n := range rec.Notifications {
		now = now.Add(time.Second)
		s.Apply(codexevents.Parse(n.Method, n.Params), now)
	}
	for _, th := range s.Threads() {
		if th.CurrentTurn == "" {
			continue
		}
		turn, _ := s.Turn(th.CurrentTurn)
		if turn.Phase == PhaseRunning || turn.Phase == PhaseStarting {
			t.Errorf("a replayed turn/started reopened turn %s as %q", turn.ID, turn.Phase)
		}
	}
}
