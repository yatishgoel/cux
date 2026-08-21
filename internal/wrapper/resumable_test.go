package wrapper

import (
	"testing"
	"time"

	"github.com/inulute/cux/internal/provider"
)

// TestResumableSession pins the policy: when cux will resume, given what
// the seam says argv means.
//
// The cases are the originals, unchanged. What changed is that the argv
// facts are now stated per case rather than derived by calling Claude's
// parser — the parser itself is pinned in internal/providers/claude,
// against exactly these argvs (TestNamedSessionMatchesTheResumablePolicyCases).
//
// Stating them is the point. This table now says what the policy assumes
// about a provider's grammar, so a provider whose parser answers
// differently can be reasoned about without reading Claude's flag
// tables.
func TestResumableSession(t *testing.T) {
	cases := []struct {
		name       string
		sessionID  string
		argv       []string
		autoResume bool
		hadTurns   bool

		// What the seam reports for this argv.
		names  bool   // NamesSession: argv selects a session
		named  string // NamedSession: the value, as written
		usable bool   // NamedSession: and it is usable as an id

		wantSID string
		wantOK  bool
	}{
		{
			name:      "turn completed resumes the hook-reported session",
			sessionID: "sid-1", argv: []string{"--verbose"},
			autoResume: true, hadTurns: true,
			names:   false,
			wantSID: "sid-1", wantOK: true,
		},
		{
			name:      "auto_resume off never resumes",
			sessionID: "sid-1", argv: []string{"--resume", "sid-1"},
			autoResume: false, hadTurns: true,
			names: true, named: "sid-1", usable: true,
			wantSID: "", wantOK: false,
		},
		{
			name:      "fresh session with no completed turn has nothing to resume",
			sessionID: "sid-1", argv: []string{"--verbose"},
			autoResume: true, hadTurns: false,
			names:   false,
			wantSID: "", wantOK: false,
		},
		{
			// The overnight-picker regression: a relaunch that was itself
			// resuming dies before completing a turn (second rate limit in
			// a row). Its transcript exists — keep resuming it.
			name:      "consecutive swap without a completed turn keeps resuming",
			sessionID: "sid-1", argv: []string{"--resume", "sid-1", "Go continue."},
			autoResume: true, hadTurns: false,
			names: true, named: "sid-1", usable: true,
			wantSID: "sid-1", wantOK: true,
		},
		{
			name:      "session id recovered from argv when the hook missed it",
			sessionID: "", argv: []string{"--resume", "sid-from-argv"},
			autoResume: true, hadTurns: false,
			names: true, named: "sid-from-argv", usable: true,
			wantSID: "sid-from-argv", wantOK: true,
		},
		{
			name:      "bare --resume with no known session cannot resume",
			sessionID: "", argv: []string{"--dangerously-skip-permissions", "--resume"},
			autoResume: true, hadTurns: false,
			names: true, named: "", usable: false,
			wantSID: "", wantOK: false,
		},
		{
			name:      "flag after bare --resume is not mistaken for a session id",
			sessionID: "", argv: []string{"--resume", "--verbose"},
			autoResume: true, hadTurns: false,
			names: true, named: "--verbose", usable: false,
			wantSID: "", wantOK: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ss := &scriptedSessions{names: c.names, named: c.named, usable: c.usable}
			ref, ok := resumableSession(ss, c.sessionID, c.argv, c.autoResume, c.hadTurns)
			if ref.ID != c.wantSID || ok != c.wantOK {
				t.Errorf("resumableSession(%q, %v, %v, %v) = (%q, %v), want (%q, %v)",
					c.sessionID, c.argv, c.autoResume, c.hadTurns, ref.ID, ok, c.wantSID, c.wantOK)
			}
			// Nothing may come back as a bare id: a resumable session
			// carries the provider that owns it or it is not usable.
			if ok && ref.Provider == "" {
				t.Errorf("resumable session %q has no provider", ref.ID)
			}
		})
	}
}

// scriptedSessions answers the three argv questions from the table.
// Everything else is unreachable from resumableSession and panics rather
// than returning a zero value, so a future call cannot pass by accident.
type scriptedSessions struct {
	names  bool
	named  string
	usable bool
}

func (s *scriptedSessions) Ref(id string) provider.SessionRef {
	if id == "" {
		return provider.SessionRef{}
	}
	return provider.SessionRef{Provider: "scripted", ID: id}
}

func (s *scriptedSessions) NamesSession([]string) bool { return s.names }

func (s *scriptedSessions) NamedSession([]string) (provider.SessionRef, bool) {
	return s.Ref(s.named), s.usable
}

func (s *scriptedSessions) ResumeArgv([]string, provider.SessionRef, string) ([]string, error) {
	panic("resumableSession must not build argv")
}

func (s *scriptedSessions) Discover(string) (provider.SessionRef, bool) {
	panic("resumableSession must not discover")
}

func (s *scriptedSessions) AwaitTranscript(string, provider.SessionRef, time.Duration) bool {
	panic("resumableSession must not touch the filesystem")
}
