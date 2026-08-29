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

func client(t *testing.T) (*appserver.Fake, *appserver.Client) {
	t.Helper()
	f, tr := appserver.NewFake()
	// MayAuthenticate is irrelevant here: every method this package
	// sends is a read.
	c := appserver.New(tr, appserver.Options{Owner: appserver.NotOwned{}})
	t.Cleanup(func() { c.Close(); f.Close() })
	return f, c
}

// oneThread is the shape 0.146.0 actually returns, taken from the
// binary's own generated schema rather than invented.
func oneThread(id string) map[string]any {
	return map[string]any{
		"id":            id,
		"sessionId":     "sess-" + id,
		"cwd":           "/work/project",
		"createdAt":     1700000000,
		"updatedAt":     1700000500,
		"cliVersion":    "0.146.0",
		"modelProvider": "openai",
		"ephemeral":     false,
		"source":        "cli",
		"status":        map[string]string{"type": "idle"},
		"preview":       "the user's first message, which cux must not carry",
		"turns":         []any{},
	}
}

// Every thread becomes a provider-qualified SessionRef.
//
// A bare id at a neutral boundary is what lets two providers' sessions
// collide, which is the same failure the account model already refuses.
func TestEveryThreadBecomesAProviderQualifiedRef(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{
			"data": []any{oneThread("019400f0-0000-7000-8000-000000000001")},
		})
	})

	page, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Threads) != 1 {
		t.Fatalf("got %d threads", len(page.Threads))
	}
	got := page.Threads[0]
	if got.Ref.Provider != provider.Codex {
		t.Errorf("provider = %q, want codex", got.Ref.Provider)
	}
	if err := got.Ref.Valid(); err != nil {
		t.Errorf("the ref is not usable: %v", err)
	}
	// The NATIVE id, preserved exactly. cux does not mint a replacement.
	if got.Ref.ID != "019400f0-0000-7000-8000-000000000001" {
		t.Errorf("id = %q, want the native id verbatim", got.Ref.ID)
	}
}

// The conversation does not come along.
//
// Thread.preview is "usually the first user message" per the protocol.
// cux is building a session index, not a transcript store, and content
// that arrives by accident is content that ends up in a log.
func TestTheFirstUserMessageIsNotCarried(t *testing.T) {
	f, c := client(t)
	const secret = "the user's first message, which cux must not carry"
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []any{oneThread("t1")}})
	})

	page, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rendered := []string{}
	for _, th := range page.Threads {
		b, _ := json.Marshal(th)
		rendered = append(rendered, string(b), stringify(th))
	}
	if len(rendered) == 0 {
		t.Fatal("nothing was rendered, so this asserts nothing")
	}
	for _, s := range rendered {
		if strings.Contains(s, secret) {
			t.Errorf("the thread preview reached cux's model: %s", s)
		}
	}
}

func stringify(t Thread) string {
	return t.Ref.ID + t.SessionID + t.Cwd + t.CLIVersion + t.ModelProvider +
		string(t.Status) + string(t.Source) + t.AgentRole + t.AgentNickname
}

// Codex's fields are carried as Codex reports them.
func TestCodexsOwnFieldsAreCarriedUnchanged(t *testing.T) {
	f, c := client(t)
	th := oneThread("t1")
	th["agentRole"] = "reviewer"
	th["agentNickname"] = "quiet-otter"
	th["source"] = "subAgentReview"
	th["ephemeral"] = true
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []any{th}})
	})

	page, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := page.Threads[0]
	if got.SessionID != "sess-t1" {
		t.Errorf("sessionId = %q", got.SessionID)
	}
	if got.Cwd != "/work/project" {
		t.Errorf("cwd = %q", got.Cwd)
	}
	if got.Status != StatusIdle {
		t.Errorf("status = %q", got.Status)
	}
	if got.Source != SourceSubAgentReview || !got.Source.IsSubAgent() {
		t.Errorf("source = %q, isSubAgent=%v", got.Source, got.Source.IsSubAgent())
	}
	if got.AgentRole != "reviewer" || got.AgentNickname != "quiet-otter" {
		t.Errorf("the sub-agent relation was dropped: %+v", got)
	}
	if !got.Ephemeral {
		t.Error("ephemeral was dropped")
	}
	if got.CreatedAt != time.Unix(1700000000, 0).UTC() {
		t.Errorf("createdAt = %v", got.CreatedAt)
	}
	if got.CLIVersion != "0.146.0" || got.ModelProvider != "openai" {
		t.Errorf("cliVersion/modelProvider dropped: %+v", got)
	}
}

// A status cux does not recognise is carried as unknown, never mapped
// onto one it does.
//
// Inventing "idle" for a value nobody recognises is how a caller is
// told a thread is quiet when in fact nobody knows.
func TestAnUnrecognisedStatusIsNotGuessedAt(t *testing.T) {
	f, c := client(t)
	th := oneThread("t1")
	th["status"] = map[string]string{"type": "somethingNewInTheNextVersion"}
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []any{th}})
	})

	page, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Threads[0].Status; got != StatusUnknown {
		t.Errorf("status = %q, want the unknown marker rather than a guess", got)
	}
}

// A thread with no id is dropped: it cannot be referred to, and a
// SessionRef with an empty id is the bare-string problem with extra
// steps.
func TestAThreadWithNoIdIsDropped(t *testing.T) {
	f, c := client(t)
	bad := oneThread("")
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []any{bad, oneThread("good")}})
	})

	page, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Threads) != 1 || page.Threads[0].Ref.ID != "good" {
		t.Errorf("threads = %+v, want only the one with an id", page.Threads)
	}
}

// thread/loaded/list returns bare IDS, and cux does not fabricate
// Thread values from them.
func TestLoadedReturnsRefsNotInventedThreads(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/loaded/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []string{"a", "", "b"}})
	})

	refs, err := Loaded(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("got %d refs, want the two non-empty ids", len(refs))
	}
	for _, r := range refs {
		if r.Provider != provider.Codex {
			t.Errorf("ref %+v is not provider-qualified", r)
		}
	}
}

// Liveness comes from thread/loaded/list, because thread/list cannot
// answer it.
func TestListWithLoadedMarksTheLiveThreads(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{
			"data": []any{oneThread("live"), oneThread("cold")},
		})
	})
	f.Handle("thread/loaded/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []string{"live"}})
	})

	page, err := ListWithLoaded(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Thread{}
	for _, th := range page.Threads {
		byID[th.Ref.ID] = th
	}
	if !byID["live"].Loaded {
		t.Error("a loaded thread was not marked live")
	}
	if byID["cold"].Loaded {
		t.Error("an unloaded thread was marked live")
	}
}

// When liveness cannot be established the listing is still returned,
// with an error saying which half failed.
func TestAFailedLivenessLookupStillReturnsTheListing(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"data": []any{oneThread("t1")}})
	})
	f.Handle("thread/loaded/list", func(req appserver.Frame) []appserver.Frame {
		return appserver.Fail(req, -32000, "not today")
	})

	page, err := ListWithLoaded(context.Background(), c, ListOptions{})
	if err == nil {
		t.Fatal("a failed liveness lookup was not reported")
	}
	if len(page.Threads) != 1 {
		t.Errorf("the listing was thrown away too: %+v", page.Threads)
	}
	if !strings.Contains(err.Error(), "liveness") {
		t.Errorf("err = %v, want it to say which half failed", err)
	}
}

// Read refuses a reference that is not a Codex session.
func TestReadRefusesANonCodexRef(t *testing.T) {
	_, c := client(t)
	for _, ref := range []provider.SessionRef{
		{Provider: provider.Claude, ID: "x"},
		{Provider: provider.Codex, ID: ""},
	} {
		// BOUNDED. The refusal must happen before anything is sent, and
		// with an unbounded context a regression that let the call
		// through would hang here for ever rather than failing — which
		// is exactly what it did, wedging a sabotage run instead of
		// reporting it. The same mistake 8B's suite made once already.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, err := Read(ctx, c, ref)
		cancel()
		if err == nil {
			t.Errorf("Read(%+v) succeeded", ref)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Read(%+v) reached the wire instead of refusing", ref)
		}
	}
}

// Read does not ask for turns.
//
// includeTurns is not exposed, and the request must not set it: turns
// are the conversation, and this package indexes sessions.
func TestReadNeverAsksForTurns(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/read", func(req appserver.Frame) []appserver.Frame {
		return appserver.Reply(req, map[string]any{"thread": oneThread("t1")})
	})

	if _, err := Read(context.Background(), c, provider.SessionRef{Provider: provider.Codex, ID: "t1"}); err != nil {
		t.Fatal(err)
	}
	for _, fr := range f.Received() {
		if fr.Method != "thread/read" {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(fr.Params, &p); err != nil {
			t.Fatal(err)
		}
		if v, ok := p["includeTurns"]; ok && v == true {
			t.Error("cux asked for the conversation")
		}
	}
}

// Pagination is carried through rather than silently truncated.
func TestTheCursorIsCarriedThrough(t *testing.T) {
	f, c := client(t)
	f.Handle("thread/list", func(req appserver.Frame) []appserver.Frame {
		var p map[string]any
		_ = json.Unmarshal(req.Params, &p)
		if p["cursor"] == "page2" {
			return appserver.Reply(req, map[string]any{"data": []any{oneThread("b")}, "nextCursor": nil})
		}
		return appserver.Reply(req, map[string]any{"data": []any{oneThread("a")}, "nextCursor": "page2"})
	})

	first, err := List(context.Background(), c, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.NextCursor != "page2" {
		t.Fatalf("nextCursor = %q", first.NextCursor)
	}
	second, err := List(context.Background(), c, ListOptions{Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if second.NextCursor != "" {
		t.Errorf("the last page reported a cursor: %q", second.NextCursor)
	}
	if len(second.Threads) != 1 || second.Threads[0].Ref.ID != "b" {
		t.Errorf("page 2 = %+v", second.Threads)
	}
}
