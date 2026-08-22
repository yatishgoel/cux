package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

const (
	transcriptStableWindow = 200 * time.Millisecond
	transcriptPollInterval = 50 * time.Millisecond
)

// ErrForeignSession is returned when a session belonging to another
// provider is handed to this adapter.
//
// Refused rather than coerced. The id would look perfectly valid as a
// --resume argument, and claude would either reject it or — worse —
// match some unrelated session of the user's.
var ErrForeignSession = errors.New("claude: session belongs to another provider")

// Sessions implements the supervisor's session seam for Claude Code.
//
// It owns three things that used to sit in the supervisor: the CLI
// grammar for selecting a session, the `--resume` continuation, and the
// transcript layout under ~/.claude/projects.
type Sessions struct{}

// NewSessions returns the Claude session adapter.
func NewSessions() *Sessions { return &Sessions{} }

// Ref stamps Claude onto an id reported out of band.
func (s *Sessions) Ref(id string) provider.SessionRef {
	if id == "" {
		return provider.SessionRef{}
	}
	return provider.SessionRef{Provider: provider.Claude, ID: id}
}

// own reports whether ref is a Claude session with an id.
func (s *Sessions) own(ref provider.SessionRef) bool {
	return ref.Provider == provider.Claude && ref.ID != ""
}

// sessionFlags are claude's session-selection arguments. The wrapper
// substitutes its own `--resume <id>` on relaunch, so whatever the user
// passed to pick a session must not survive alongside it.
var sessionFlags = map[string]bool{
	"--resume": true, "-r": true,
	"--continue": true, "-c": true,
	"--session-id":   true,
	"--fork-session": true,
}

// sessionValueFlags are the session flags that may consume the next
// token as their value (`--resume <id>`, `--session-id <uuid>`).
var sessionValueFlags = map[string]bool{
	"--resume": true, "-r": true,
	"--session-id": true,
}

// boolFlags are claude flags known to never take a value, so a bare
// token right after one of them is a positional prompt rather than the
// flag's value. The list doesn't need to be exhaustive: an unknown
// boolean flag just means a trailing prompt is kept as its "value" and
// replayed into the resumed session — mildly redundant, never fatal.
var boolFlags = map[string]bool{
	"--dangerously-skip-permissions": true,
	"--print":                        true,
	"-p":                             true,
	"--verbose":                      true,
	"--ide":                          true,
	"--strict-mcp-config":            true,
}

// relaunchFlags returns the user's original claude arguments minus
// session selection and minus positional prompts, so a post-swap
// relaunch keeps flags like --dangerously-skip-permissions or --model
// while the wrapper controls which session is resumed. Positional
// prompts are dropped because a resumable session (hadTurns) already
// has them in its transcript; replaying one would duplicate the turn.
func relaunchFlags(argv []string) []string {
	out := []string{}
	expectValue := false
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if tok == "--" {
			break // everything after the separator is positional
		}
		isFlag := len(tok) > 1 && tok[0] == '-'
		if !isFlag {
			if expectValue {
				out = append(out, tok)
				expectValue = false
			}
			continue
		}
		expectValue = false
		name, _, hasEq := strings.Cut(tok, "=")
		if sessionFlags[name] {
			if !hasEq && sessionValueFlags[name] &&
				i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "-") {
				i++ // skip the flag's session-id value too
			}
			continue
		}
		out = append(out, tok)
		if !hasEq && !boolFlags[name] {
			expectValue = true
		}
	}
	return out
}

// resumeFlag classifies a single argv token as a resume flag, returning
// any inline value.
//
// Claude Code accepts both the separated and inline forms of every flag,
// so cux must too. relaunchFlags already handled `--resume=<id>`; the
// other helpers matched the exact tokens only, which meant
// `cux --resume=abc` silently skipped the hard-limit preflight and lost
// the resumable-session fallback. No cux behavior may depend on which
// syntactic form the user chose.
func resumeFlag(arg string) (value string, inline, isResume bool) {
	for _, name := range []string{"--resume", "-r"} {
		if arg == name {
			return "", false, true
		}
		if v, ok := strings.CutPrefix(arg, name+"="); ok {
			return v, true, true
		}
	}
	return "", false, false
}

// NamesSession reports whether argv selects a session to continue.
func (s *Sessions) NamesSession(argv []string) bool {
	for _, arg := range argv {
		if _, _, ok := resumeFlag(arg); ok {
			return true
		}
	}
	return false
}

// NamedSession returns the session argv names and whether that value is
// usable as an id.
//
// The id is returned exactly as written, unvalidated: `--resume
// --verbose` yields "--verbose". That is deliberate and pinned by
// RESUME-004 — the leading-dash rejection is the second return value, so
// a caller that needs the raw token still gets it and a caller that
// needs a safe one still has to ask. An inline value is unambiguous and
// is accepted as written, since `--resume=-x` really does name "-x".
func (s *Sessions) NamedSession(argv []string) (provider.SessionRef, bool) {
	value, inline := s.namedSessionForm(argv)
	if value == "" {
		return provider.SessionRef{}, false
	}
	return s.Ref(value), inline || !strings.HasPrefix(value, "-")
}

func (s *Sessions) namedSessionForm(argv []string) (value string, inline bool) {
	for i, arg := range argv {
		v, inline, ok := resumeFlag(arg)
		if !ok {
			continue
		}
		if inline {
			return v, true
		}
		if i+1 < len(argv) {
			return argv[i+1], false
		}
	}
	return "", false
}

// ResumeArgv rebuilds argv to continue ref.
func (s *Sessions) ResumeArgv(argv []string, ref provider.SessionRef, message string) ([]string, error) {
	if !s.own(ref) {
		return nil, fmt.Errorf("%w: %q", ErrForeignSession, ref.Provider)
	}
	out := append(relaunchFlags(argv), "--resume", ref.ID)
	if message != "" {
		out = append(out, message)
	}
	return out, nil
}

// transcriptPath is where Claude Code keeps one session's record.
func transcriptPath(cwd, sessionID string) string {
	return filepath.Join(paths.ProjectTranscriptDir(cwd), sessionID+".jsonl")
}

// AwaitTranscript blocks until the session transcript exists, is
// non-empty, and its size has been stable for transcriptStableWindow,
// or until timeout. Returns false when the file never becomes ready.
func (s *Sessions) AwaitTranscript(cwd string, ref provider.SessionRef, timeout time.Duration) bool {
	if cwd == "" || !s.own(ref) {
		return false
	}
	path := transcriptPath(cwd, ref.ID)
	deadline := time.Now().Add(timeout)
	var (
		lastSize    int64 = -1
		stableSince time.Time
	)
	for time.Now().Before(deadline) {
		fi, err := os.Stat(path)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			lastSize = -1
			stableSince = time.Time{}
			time.Sleep(transcriptPollInterval)
			continue
		}
		size := fi.Size()
		if size != lastSize {
			lastSize = size
			stableSince = time.Now()
		} else if !stableSince.IsZero() && time.Since(stableSince) >= transcriptStableWindow {
			return true
		}
		time.Sleep(transcriptPollInterval)
	}
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Size() > 0
}

// Discover is the v0.1 fallback for capturing a session id — scan the
// project's transcript dir for the newest .jsonl. Used only when the
// SessionStart hook didn't fire (unwrapped session, or a Claude Code
// version that omits the hook).
func (s *Sessions) Discover(cwd string) (provider.SessionRef, bool) {
	dir := paths.ProjectTranscriptDir(cwd)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return provider.SessionRef{}, false
	}
	var (
		newest    string
		newestMod int64
	)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) < 7 || name[len(name)-6:] != ".jsonl" {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if mod := fi.ModTime().UnixNano(); mod > newestMod {
			newestMod = mod
			newest = name[:len(name)-6]
		}
	}
	if newest == "" {
		return provider.SessionRef{}, false
	}
	return s.Ref(newest), true
}
