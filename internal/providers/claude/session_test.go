package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// These moved from internal/wrapper with the code they pin (#62). The
// assertions are unchanged; only the call shape is, from free functions
// on a bare session id to methods taking a SessionRef.

func TestNamesSession(t *testing.T) {
	s := NewSessions()
	if !s.NamesSession([]string{"--resume", "abc"}) {
		t.Fatal("expected --resume argv")
	}
	if !s.NamesSession([]string{"-r", "abc"}) {
		t.Fatal("expected -r argv")
	}
	if s.NamesSession([]string{"--model", "sonnet"}) {
		t.Fatal("non-resume argv should return false")
	}
}

func TestNamedSession(t *testing.T) {
	s := NewSessions()
	if ref, _ := s.NamedSession([]string{"--resume", "sess-1", "hello"}); ref.ID != "sess-1" {
		t.Fatalf("NamedSession = %q, want sess-1", ref.ID)
	}
	if ref, _ := s.NamedSession([]string{"-r", "sess-2"}); ref.ID != "sess-2" {
		t.Fatalf("NamedSession = %q, want sess-2", ref.ID)
	}
	// Every session that leaves this package carries the provider that
	// owns it. A bare id would be indistinguishable from another
	// provider's thread with the same characters.
	ref, _ := s.NamedSession([]string{"--resume", "sess-1"})
	if ref.Provider != provider.Claude {
		t.Errorf("NamedSession provider = %q, want claude", ref.Provider)
	}
}

func TestAwaitTranscriptStableFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionID := "test-session"
	path := filepath.Join(paths.ProjectTranscriptDir(cwd), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !NewSessions().AwaitTranscript(cwd, ref(sessionID), time.Second) {
		t.Fatal("AwaitTranscript should succeed for a stable non-empty file")
	}
}

func TestAwaitTranscriptEventuallyStable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionID := "growing-session"
	path := filepath.Join(paths.ProjectTranscriptDir(cwd), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 3; i++ {
			_ = os.WriteFile(path, []byte(strings.Repeat("x", (i+1)*20)), 0o600)
			time.Sleep(80 * time.Millisecond)
		}
	}()

	if !NewSessions().AwaitTranscript(cwd, ref(sessionID), 2*time.Second) {
		t.Fatal("AwaitTranscript should succeed once writes stop")
	}
	<-done
}

func TestAwaitTranscriptMissing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if NewSessions().AwaitTranscript(cwd, ref("missing-session"), 150*time.Millisecond) {
		t.Fatal("AwaitTranscript should return false when file never appears")
	}
}

func ref(id string) provider.SessionRef { return NewSessions().Ref(id) }

// A transcript belonging to another provider is never waited for, and
// never found. The path would be constructible — the id is just a string
// — which is exactly why the refusal has to be explicit.
func TestAwaitTranscriptRefusesAForeignSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(home, "proj")
	sessionID := "borrowed"
	path := filepath.Join(paths.ProjectTranscriptDir(cwd), sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewSessions()
	// Claude's own: found.
	if !s.AwaitTranscript(cwd, ref(sessionID), time.Second) {
		t.Fatal("Claude's own transcript should settle")
	}
	// The same id, another provider: not ours to wait on.
	foreign := provider.SessionRef{Provider: provider.Codex, ID: sessionID}
	if s.AwaitTranscript(cwd, foreign, 150*time.Millisecond) {
		t.Error("waited for another provider's session on Claude's transcript path")
	}
}

// SESSION-SAFETY: a session belonging to another provider is never
// continued as a Claude one.
//
// The id is just a string, so `--resume <codex-thread-id>` is perfectly
// constructible — claude would either reject it or, worse, match some
// unrelated session of the user's. Refused explicitly rather than left
// to chance.
func TestResumeArgvRefusesAForeignSession(t *testing.T) {
	s := NewSessions()
	argv := []string{"--model", "opus"}

	got, err := s.ResumeArgv(argv, ref("sess-1"), "")
	if err != nil {
		t.Fatalf("Claude's own session was refused: %v", err)
	}
	want := []string{"--model", "opus", "--resume", "sess-1"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("ResumeArgv = %v, want %v", got, want)
	}

	for _, bad := range []provider.SessionRef{
		{Provider: provider.Codex, ID: "sess-1"},
		{Provider: "gemini", ID: "sess-1"},
		{Provider: "", ID: "sess-1"},        // an unstamped id
		{Provider: provider.Claude, ID: ""}, // ours, but nothing to resume
	} {
		out, err := s.ResumeArgv(argv, bad, "")
		if err == nil {
			t.Errorf("ref %+v produced %v", bad, out)
		}
		if out != nil {
			t.Errorf("ref %+v was refused but still produced argv %v", bad, out)
		}
	}
}

// The message is appended last, after the session selection, because
// Claude reads a trailing positional as the first prompt of the resumed
// conversation.
func TestResumeArgvAppendsTheMessageLast(t *testing.T) {
	got, err := NewSessions().ResumeArgv([]string{"--verbose"}, ref("sid"), "carry on")
	if err != nil {
		t.Fatal(err)
	}
	want := "--verbose --resume sid carry on"
	if strings.Join(got, " ") != want {
		t.Errorf("ResumeArgv = %q, want %q", strings.Join(got, " "), want)
	}
	// And an empty message adds nothing at all, rather than an empty
	// positional that Claude would read as a blank prompt.
	got, _ = NewSessions().ResumeArgv([]string{"--verbose"}, ref("sid"), "")
	if strings.Join(got, " ") != "--verbose --resume sid" {
		t.Errorf("empty message produced %v", got)
	}
}

// Discover only ever reports Claude sessions, and reports none when the
// directory holds nothing it recognises.
func TestDiscoverStampsTheProviderAndFindsTheNewest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cwd := filepath.Join(home, "proj")
	dir := paths.ProjectTranscriptDir(cwd)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	s := NewSessions()
	if _, ok := s.Discover(cwd); ok {
		t.Fatal("an empty project reported a session")
	}

	older := filepath.Join(dir, "older.jsonl")
	newer := filepath.Join(dir, "newer.jsonl")
	for _, p := range []string{older, newer} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older, old, old); err != nil {
		t.Fatal(err)
	}

	got, ok := s.Discover(cwd)
	if !ok {
		t.Fatal("no session discovered")
	}
	if got.ID != "newer" {
		t.Errorf("discovered %q, want the newest transcript", got.ID)
	}
	if got.Provider != provider.Claude {
		t.Errorf("discovered session has provider %q, want claude", got.Provider)
	}

	// A file that is not a transcript is not a session.
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Discover(cwd); got.ID != "newer" {
		t.Errorf("discovered %q after adding a non-transcript file", got.ID)
	}
}

// An empty id never becomes a ref. A zero ref is what every method
// refuses, so this is the boundary that keeps "no session" from becoming
// "a session named nothing".
func TestRefRejectsAnEmptyID(t *testing.T) {
	if got := NewSessions().Ref(""); got != (provider.SessionRef{}) {
		t.Errorf("Ref(\"\") = %+v, want the zero ref", got)
	}
}
