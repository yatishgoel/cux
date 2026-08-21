package wrapper

import (
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"os"
	"path/filepath"

	"github.com/inulute/cux/internal/config"
	"github.com/inulute/cux/internal/paths"
	"github.com/inulute/cux/internal/provider"
	"github.com/inulute/cux/internal/ptyhost"
)

// A runtime that is not Claude's and knows nothing about it.
//
// Its point is negative: it is handed to the supervisor in place of the
// Claude adapter, and the tests below assert on what it was asked to do
// rather than on what happened to a process. If any of these start
// needing a binary, a PTY, or a session file, the seam has grown a
// Claude assumption.
type fakeRuntime struct {
	mu       sync.Mutex
	argv     []string
	env      []string
	sawHost  bool
	started  int
	startErr error

	sess *fakeSession
}

func (f *fakeRuntime) Start(argv, env []string, host *ptyhost.Host) (Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started++
	f.argv = append([]string(nil), argv...)
	f.env = append([]string(nil), env...)
	f.sawHost = host != nil
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.sess == nil {
		f.sess = &fakeSession{done: make(chan struct{})}
	}
	return f.sess, nil
}

type fakeSession struct {
	done     chan struct{}
	once     sync.Once
	exit     int
	waitErr  error
	stops    atomic.Int32
	closes   atomic.Int32
	stopNote string
}

func (s *fakeSession) finish() { s.once.Do(func() { close(s.done) }) }

func (s *fakeSession) Wait() (int, error) { <-s.done; return s.exit, s.waitErr }

func (s *fakeSession) Stop(w io.Writer) {
	s.stops.Add(1)
	if s.stopNote != "" {
		_, _ = io.WriteString(w, s.stopNote)
	}
	s.finish()
}

func (s *fakeSession) Close() { s.closes.Add(1) }

// stubRuntime is for the paths that must be refused before a runtime is
// ever used. Any call is a failure, so the refusal cannot pass by
// accident.
type stubRuntime struct{ t *testing.T }

func (s stubRuntime) Start([]string, []string, *ptyhost.Host) (Session, error) {
	if s.t != nil {
		s.t.Error("the supervisor started a runtime it should have refused")
	}
	return nil, errors.New("stubRuntime must not be started")
}

// RUNTIME-001: the supervisor will not run without a runtime.
//
// A nil Runtime is the shape a fail-open dispatch produces — a switch
// with no arm for this provider, returning the zero value. Refused with
// a message rather than a panic partway into a launch.
func TestRunRefusesANilRuntime(t *testing.T) {
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	code, err := Run(pctx, nil, nil, io.Discard)
	if err == nil {
		t.Fatal("the supervisor ran with no runtime")
	}
	if code == 0 {
		t.Errorf("exit code = %d, want non-zero", code)
	}
	if !strings.Contains(err.Error(), "no runtime") {
		t.Errorf("error = %q, want it to say there is no runtime", err)
	}
	if !strings.Contains(err.Error(), string(provider.Claude)) {
		t.Errorf("error = %q, want it to name the provider", err)
	}
}

// RUNTIME-002: launch drives whatever runtime it is given, and asks it
// for nothing Claude-specific.
//
// The fake has no binary, no PTY, and no session file. If launch works
// with it, then nothing in the supervisor's launch path depends on the
// attempt being a Claude process.
func TestLaunchDrivesAnyRuntime(t *testing.T) {
	rt := &fakeRuntime{sess: &fakeSession{done: make(chan struct{}), exit: 7}}
	rt.sess.finish()

	cfg := defaultTestConfig()
	code, _, _, _, err := launch(claudeCtx(t), rt, []string{"--flag", "x"}, 4242, cfg, "", nil, io.Discard)
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if code != 7 {
		t.Errorf("exit code = %d, want the runtime's 7", code)
	}
	if rt.started != 1 {
		t.Errorf("started %d times, want 1", rt.started)
	}
	if got := strings.Join(rt.argv, " "); got != "--flag x" {
		t.Errorf("argv = %q, want the supervisor's argv passed through unchanged", got)
	}
	if rt.sess.closes.Load() != 1 {
		t.Errorf("Close called %d times, want exactly 1", rt.sess.closes.Load())
	}
}

// RUNTIME-003: cux's own protocol is supplied by the supervisor, not by
// the provider.
//
// CUX_WRAPPED and CUX_WRAPPER_PID are read by cux's hooks, by /switch,
// and by cux's re-entry guard. A provider that had to set them would
// have to reimplement cux to make cux work, and a provider that forgot
// would silently disable every hook.
func TestSupervisorSuppliesItsOwnEnvContractToAnyRuntime(t *testing.T) {
	rt := &fakeRuntime{sess: &fakeSession{done: make(chan struct{})}}
	rt.sess.finish()

	cfg := defaultTestConfig()
	if _, _, _, _, err := launch(claudeCtx(t), rt, nil, 4242, cfg, "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"CUX_WRAPPED": "1", "CUX_WRAPPER_PID": "4242"}
	for k, v := range want {
		if !hasEnv(rt.env, k+"="+v) {
			t.Errorf("child env missing %s=%s", k, v)
		}
	}
}

// RUNTIME-004: a start failure is reported, not swallowed, and the
// runtime's own words survive.
func TestLaunchReportsAStartFailure(t *testing.T) {
	rt := &fakeRuntime{startErr: errors.New("nothing to start")}
	code, _, _, p, err := launch(claudeCtx(t), rt, nil, 4242, defaultTestConfig(), "", nil, io.Discard)
	if err == nil {
		t.Fatal("launch succeeded with a runtime that cannot start")
	}
	if !strings.Contains(err.Error(), "nothing to start") {
		t.Errorf("error = %q, want the runtime's own message", err)
	}
	if code != 1 || p != nil {
		t.Errorf("code = %d, pending = %v; want 1 and no swap", code, p)
	}
}

// RUNTIME-005: a wait that fails is a supervisor-level failure, and the
// exit code the runtime reported still comes back.
func TestLaunchPropagatesAWaitFailure(t *testing.T) {
	sess := &fakeSession{done: make(chan struct{}), exit: 3, waitErr: errors.New("wait broke")}
	sess.finish()
	rt := &fakeRuntime{sess: sess}
	code, _, _, _, err := launch(claudeCtx(t), rt, nil, 4242, defaultTestConfig(), "", nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "wait broke") {
		t.Fatalf("error = %v, want the wait failure", err)
	}
	if code != 3 {
		t.Errorf("exit code = %d, want the runtime's 3", code)
	}
}

// defaultTestConfig is a config with every automatic behavior off, so
// these tests exercise the launch mechanics and nothing decides to swap
// underneath them.
func defaultTestConfig() *config.Config {
	return &config.Config{}
}

// RUNTIME-006: a non-Claude provider never adopts a Claude session id.
//
// The fallback scans ~/.claude/projects/<cwd> for the newest transcript
// and returns its stem. A provider without cux's hooks never populates
// sessionID, so for it the branch would fire on every single attempt and
// hand back whatever Claude session the user last had in this directory
// — which Run publishes to the registry and then resumes into.
//
// The failure is silent and cross-provider, which is why it is asserted
// on the returned id rather than on an error.
func TestANonClaudeProviderDoesNotAdoptAClaudeSessionID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// A transcript the scan would find, in the layout it looks in.
	dir := paths.ProjectTranscriptDir(cwd)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const claudeSession = "11111111-2222-3333-4444-555555555555"
	if err := os.WriteFile(filepath.Join(dir, claudeSession+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	newRT := func() *fakeRuntime {
		rt := &fakeRuntime{sess: &fakeSession{done: make(chan struct{})}}
		rt.sess.finish()
		return rt
	}

	// Claude finds it — otherwise this test would pass for the wrong
	// reason, on a scan that was broken rather than refused.
	_, sid, _, _, err := launch(claudeCtx(t), newRT(), nil, 4242, defaultTestConfig(), "", nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if sid != claudeSession {
		t.Fatalf("claude session id = %q, want the transcript on disk %q", sid, claudeSession)
	}

	// Anyone else gets nothing.
	for _, id := range []provider.ID{provider.Codex, "gemini"} {
		_, sid, _, _, err := launch(provider.Context{Provider: id}, newRT(), nil, 4242, defaultTestConfig(), "", nil, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if sid != "" {
			t.Errorf("provider %q adopted the Claude session %q", id, sid)
		}
	}
}

func hasEnv(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// claudeCtx is the provider context these tests run under. They are
// about the seam, not about Claude — but launch still needs a provider
// for the session-id fallback it must refuse to run for anyone else.
func claudeCtx(t *testing.T) provider.Context {
	t.Helper()
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	return pctx
}
