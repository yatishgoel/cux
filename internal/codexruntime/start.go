package codexruntime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexproto"
	"github.com/yatishgoel/cux/internal/codexstore"
)

// Transport picks how a runtime is spoken to.
type Transport int

const (
	// Stdio couples process and connection lifetime: stdin EOF ends the
	// server. One client, no socket, trivial ownership.
	Stdio Transport = iota
	// Unix is a WebSocket over a unix socket. The server outlives any
	// one connection, which is what multi-client attachment needs.
	Unix
)

func (t Transport) String() string {
	if t == Unix {
		return "unix"
	}
	return "stdio"
}

// stopGrace is how long each stage of shutdown waits.
//
// Two stages: close the transport (which is enough for stdio), then
// SIGTERM, then SIGKILL. Short, because a runtime that will not stop is
// a runtime somebody is waiting on.
const stopGrace = 2 * time.Second

// maxStderr bounds what cux keeps from a failed start.
//
// Bounded because stderr is attacker-adjacent output from a process cux
// launched but does not control, and because a diagnostic nobody reads
// is not worth unbounded memory.
const maxStderr = 8 << 10

// Config describes a runtime to start.
type Config struct {
	// Exe is the Codex binary. Resolved by the caller: this package
	// never searches a PATH, because the thing PATH resolves to is a
	// Node shim and Phase 6 drew three wrong conclusions from it.
	Exe string
	// Home is CODEX_HOME, supplied explicitly. Never inherited.
	Home string
	// HomeKind says what that home is. Never inferred from the path.
	HomeKind HomeKind
	// Slot is the managed slot this runtime is bound to.
	//
	// Required for ActiveSlotHome and forbidden for every other kind.
	// It is what makes "this runtime may authenticate" a claim about a
	// SPECIFIC credential rather than about a directory: Start looks
	// the slot up, checks the store's own record says Active, and
	// checks the home it was handed is that slot's home. A caller
	// cannot reach the authenticating kind by asserting it.
	Slot int
	// Transport picks stdio or unix.
	Transport Transport
	// SocketPath is where a unix runtime listens. Ignored for stdio.
	SocketPath string
	// StartTimeout bounds start plus initialize. Zero means 30s.
	StartTimeout time.Duration
	// ClientName identifies cux in the initialize handshake.
	ClientName string
	// WorkDir is the child's working directory. Empty means the home.
	WorkDir string
	// RuntimeRoot is the directory cux controls that the socket must
	// resolve inside. Required for a unix runtime.
	RuntimeRoot string
}

// Runtime is one app-server and cux's relationship to it.
type Runtime struct {
	cfg       Config
	ownership Ownership
	client    *appserver.Client
	proc      *exec.Cmd
	stderr    *boundedBuffer

	// codexHome is what the server said its home is, which is not
	// necessarily what cux asked for.
	codexHome string
	startedAt time.Time
	// socket identifies the socket cux created, by device and inode, so
	// teardown can prove what it is unlinking.
	socket socketIdentity

	stopOnce sync.Once
	stopErr  error
	done     chan struct{}
}

// Client is the app-server connection. Nil before a successful Start.
func (r *Runtime) Client() *appserver.Client { return r.client }

// Ownership reports whether cux may stop this runtime.
func (r *Runtime) Ownership() Ownership { return r.ownership }

// HomeKind reports what home this runtime is running against.
func (r *Runtime) HomeKind() HomeKind { return r.cfg.HomeKind }

// CodexHome is the home the SERVER reported at initialize.
func (r *Runtime) CodexHome() string { return r.codexHome }

// StartedAt is when the runtime became ready.
func (r *Runtime) StartedAt() time.Time { return r.startedAt }

// Start launches a cux-owned app-server and waits until it is ready.
//
// Ready is not "the process exists". A process that started and then
// died, or started and never answered, is a runtime that will fail on
// its first real use — so readiness means the process started, the
// transport is reachable, initialize completed, and the home the server
// reports is the home cux asked for.
//
// That last check matters more than it looks: CODEX_HOME is passed
// explicitly precisely so a stale environment cannot redirect a managed
// slot's server at a different home, and verifying the answer is what
// makes passing it worth anything.
func Start(ctx context.Context, cfg Config) (*Runtime, error) {
	if cfg.Exe == "" {
		return nil, errors.New("codexruntime: no Codex executable was given")
	}
	if cfg.Home == "" {
		return nil, errors.New("codexruntime: no CODEX_HOME was given")
	}
	// A Config that did not say what kind of home this is does not get
	// one guessed for it. The zero value is already the restrictive
	// one, so this is belt and braces — but a caller who forgot should
	// be told, not silently given the safe default and left believing
	// they configured something.
	if cfg.HomeKind == UnknownHome {
		return nil, errors.New("codexruntime: the Config does not say what kind of home this is")
	}
	authority, err := bindActiveSlot(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = 30 * time.Second
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "cux"
	}

	r := &Runtime{cfg: cfg, ownership: CuxOwned, done: make(chan struct{})}

	listen := "stdio://"
	if cfg.Transport == Unix {
		if cfg.SocketPath == "" {
			return nil, errors.New("codexruntime: a unix runtime needs a socket path")
		}
		if cfg.RuntimeRoot == "" {
			return nil, errors.New("codexruntime: a unix runtime needs a runtime root the socket must resolve inside")
		}
		if !FitsSocketBudget(cfg.SocketPath) {
			return nil, fmt.Errorf("%w: %d bytes, budget %d", ErrSocketPathTooLong, len(cfg.SocketPath), SocketBudget())
		}
		if err := secureDir(cfg.RuntimeRoot, filepath.Dir(cfg.SocketPath)); err != nil {
			return nil, err
		}
		// Refuse an occupied path rather than trying to work out
		// whether it is stale. A connect cannot tell a dead socket from
		// a live one whose backlog is full, and getting that wrong
		// unlinks a running server's socket for ever.
		if err := requireFreeSocketPath(cfg.SocketPath); err != nil {
			return nil, err
		}
		listen = "unix://" + cfg.SocketPath
	}

	startCtx, cancel := context.WithTimeout(ctx, cfg.StartTimeout)
	defer cancel()

	// No shell. The arguments are passed as a vector, so nothing in a
	// home path or a socket path can be read as a command.
	cmd := exec.Command(cfg.Exe, "app-server", "--listen", listen)
	// A fresh environment with exactly what Codex needs. Inheriting the
	// caller's would let a stale CODEX_HOME, or an auth override, point
	// a managed slot's server somewhere cux did not choose.
	cmd.Env = []string{
		"CODEX_HOME=" + cfg.Home,
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
	}
	// An explicit working directory. Codex resolves project config and
	// trust from cwd, so inheriting cux's would make a runtime's project
	// context whatever directory cux happened to be launched from.
	// A process group of its own, led by the process cux starts.
	//
	// This is what lets cux recognise the app-server later. `codex` on
	// PATH may be a shim that FORKS the real server, so the process
	// holding the socket is a descendant rather than the process cux
	// started -- see group_unix.go. A descendant inherits the group, so
	// the group id is a fact cux can check against something it chose.
	//
	// It also makes the whole tree killable, which the pre-V1 code could
	// not do: signalling the shim left the forked server running and its
	// socket occupied.
	setProcessGroup(cmd)

	cmd.Dir = cfg.WorkDir
	if cmd.Dir == "" {
		cmd.Dir = cfg.Home
	}
	r.stderr = &boundedBuffer{max: maxStderr}
	cmd.Stderr = r.stderr

	var transport appserver.Transport
	switch cfg.Transport {
	case Stdio:
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, fmt.Errorf("codexruntime: stdin: %w", err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdin.Close()
			return nil, fmt.Errorf("codexruntime: stdout: %w", err)
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("codexruntime: start: %w", err)
		}
		r.proc = cmd
		// Closing stdin is how a stdio server is asked to exit, so the
		// closer handed to the transport is the writer, not the reader.
		transport = appserver.NewNDJSON(stdout, stdin, stdin)
	case Unix:
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("codexruntime: start: %w", err)
		}
		r.proc = cmd
		// The peer must be the child cux just started. Without this,
		// another app-server binding the name between the path check
		// and the dial is adopted as cux-owned, and Stop then kills the
		// wrong pid and unlinks a stranger's socket.
		t, err := dialUnixWebsocket(startCtx, cfg.SocketPath, cmd.Process.Pid)
		if err != nil {
			r.forceStop()
			return nil, err
		}
		transport = t
		// Record WHICH socket, so teardown removes that one and no
		// other.
		r.socket = identify(cfg.SocketPath)
	}

	r.client = appserver.New(transport, appserver.Options{
		Owner: appserver.NotOwned{},
		// The outbound gate, carried from the home kind. A managed home
		// gets a client that refuses turn/start, thread/resume and the
		// rest — not a comment saying it should.
		MayAuthenticate: cfg.HomeKind.MayAuthenticate(),
		Authority:       authority,
	})

	if err := r.initialize(startCtx); err != nil {
		// A runtime that could not become ready is torn down rather than
		// handed back half-alive: cux owns this process, and leaving it
		// running with nobody holding it is how an orphan app-server
		// ends up serving a managed credential.
		r.forceStop()
		return nil, err
	}
	r.startedAt = time.Now()
	return r, nil
}

// Adopt describes a server cux did NOT start.
//
// / ErrNotAnActiveSlot means a runtime asked to authenticate against a
// slot the store does not say is active.
var ErrNotAnActiveSlot = errors.New("codexruntime: that slot is not active")

// slotLookup is the seam for reading the store. A var so a test can
// exercise the binding without a real accounts.json; never a way for a
// caller to choose, since nothing outside this package sets it.
var slotLookup = func(n int) (slotFacts, error) {
	st, err := codexstore.Load()
	if err != nil {
		return slotFacts{}, err
	}
	sl, err := st.Get(n)
	if err != nil {
		return slotFacts{}, err
	}
	h, err := sl.HomePath()
	if err != nil {
		return slotFacts{}, err
	}
	return slotFacts{
		Home: h, Active: sl.Custody.Active(),
		AccountID: sl.AccountID, WorkspaceID: sl.WorkspaceID,
	}, nil
}

// slotFacts is what the STORE says about a slot, which is the thing an
// authenticating runtime is checked against. Named for its source: the
// caller's Config is an assertion and this is cux's own record.
type slotFacts struct {
	Home        string
	Active      bool
	AccountID   string
	WorkspaceID string
}

// bindActiveSlot ties an authenticating runtime to one verified slot.
//
// Three separate things, and each is a different way the same mistake
// arrives:
//
//   - A kind that authenticates must NAME a slot. Otherwise "this may
//     authenticate" is a property of a directory, and any directory can
//     be handed to Start.
//   - The store must say that slot is active. The kind is the caller's
//     assertion; the store is cux's own record of a login it performed.
//     A caller cannot upgrade a held slot by relabelling it.
//   - The home must BE that slot's home. Without this a caller could
//     name an active slot and point the runtime at a held slot's home,
//     which is a cross-slot token resolver in one line.
//
// And a kind that does not authenticate must not name a slot at all, so
// the field cannot be left behind by an edit that changed the kind.
func bindActiveSlot(cfg Config) (appserver.RuntimeAuthority, error) {
	if cfg.HomeKind != ActiveSlotHome {
		if cfg.Slot != 0 {
			return appserver.RuntimeAuthority{}, fmt.Errorf(
				"codexruntime: a %s runtime named slot %d; only an active-slot runtime is bound to a slot",
				cfg.HomeKind, cfg.Slot)
		}
		// No authority. A non-authenticating runtime gets the zero
		// value, and a zero authority permits nothing.
		return appserver.RuntimeAuthority{}, nil
	}
	if cfg.Slot <= 0 {
		return appserver.RuntimeAuthority{}, fmt.Errorf("%w: an active-slot runtime must say which slot it is", ErrNotAnActiveSlot)
	}
	facts, err := slotLookup(cfg.Slot)
	if err != nil {
		return appserver.RuntimeAuthority{}, fmt.Errorf("codexruntime: slot %d: %w", cfg.Slot, err)
	}
	if !facts.Active {
		return appserver.RuntimeAuthority{}, fmt.Errorf("%w: slot %d holds a credential cux did not have Codex issue into it", ErrNotAnActiveSlot, cfg.Slot)
	}
	if !sameDir(facts.Home, cfg.Home) {
		return appserver.RuntimeAuthority{}, fmt.Errorf("%w: slot %d lives in a different home than this runtime was given", ErrNotAnActiveSlot, cfg.Slot)
	}
	if facts.AccountID == "" {
		return appserver.RuntimeAuthority{}, fmt.Errorf("%w: slot %d records no account identity", ErrNotAnActiveSlot, cfg.Slot)
	}
	// The authority is built from the STORE's facts, never from the
	// Config. The Config is what the caller asserted; this is what cux
	// recorded when it performed the login. A caller cannot name an
	// account it is not entitled to, because it does not get to supply
	// the name.
	return appserver.RuntimeAuthority{
		Slot: cfg.Slot, AccountID: facts.AccountID,
		WorkspaceID: facts.WorkspaceID, Home: facts.Home,
	}, nil
}

// Adopt takes a client for a runtime cux did not start.
//
// Ownership is External and stays External: cux may talk to it and may
// never terminate it or remove its socket. There is no route from here
// to CuxOwned, because "cux can connect to it" is not evidence about
// who started it.
//
// It REFUSES a client whose permissions disagree with the home kind.
// Review found the first version storing a kind it could not enforce:
// Adopt(c, home, NativeHome) with a client built MayAuthenticate:true
// produced a runtime reporting the most restrictive kind on a
// connection that would happily send turn/start against ~/.codex.
// HomeKind() reads as a safety property, so it has to be one.
func Adopt(client *appserver.Client, home string, kind HomeKind) (*Runtime, error) {
	if kind == UnknownHome {
		return nil, errors.New("codexruntime: adopting a server needs the kind of home it serves")
	}
	if client != nil && client.MayAuthenticate() != kind.MayAuthenticate() {
		return nil, fmt.Errorf("codexruntime: the client's permissions disagree with a %s home", kind)
	}
	return &Runtime{
		cfg:       Config{Home: home, HomeKind: kind},
		ownership: External,
		client:    client,
		startedAt: time.Now(),
		done:      make(chan struct{}),
	}, nil
}

func (r *Runtime) initialize(ctx context.Context) error {
	var res struct {
		CodexHome string `json:"codexHome"`
		UserAgent string `json:"userAgent"`
	}
	err := r.client.Call(ctx, codexproto.Initialize, map[string]any{
		"clientInfo": map[string]string{"name": r.cfg.ClientName, "version": "phase8"},
	}, &res)
	if err != nil {
		return fmt.Errorf("codexruntime: %s did not become ready: %w%s",
			describeHome(r.cfg.HomeKind, r.cfg.Home), err, r.safeStderr())
	}
	// An EMPTY codexHome is a failure, not a pass.
	//
	// The first version skipped the comparison when the field was
	// absent, which made the readiness check optional exactly when it
	// mattered: the real binary always reports it, so an empty value
	// means a version change or a peer that is not the child — the two
	// situations the check exists for.
	//
	// Sabotage shows this branch is a MESSAGE rather than a second
	// guard: sameDir("", home) is false, so the comparison below
	// already refuses an empty value. It stays because "did not report
	// which home it is serving" tells a reader what happened and "a
	// different home than cux asked for" actively misleads.
	if res.CodexHome == "" {
		return fmt.Errorf("codexruntime: the app-server did not report which home it is serving; refusing to use it")
	}
	if !sameDir(res.CodexHome, r.cfg.Home) {
		return fmt.Errorf("codexruntime: the app-server reports a different home than cux asked for; refusing to use it")
	}
	r.codexHome = res.CodexHome
	if err := r.client.Notify(codexproto.Initialized, map[string]any{}); err != nil {
		return fmt.Errorf("codexruntime: initialized: %w", err)
	}
	return nil
}

// Stop ends a cux-owned runtime and removes what cux created.
//
// It REFUSES for anything cux does not own. Terminating somebody else's
// app-server takes their threads with it, and "cux can reach it" is not
// evidence about who started it.
func (r *Runtime) Stop() error {
	if !r.ownership.MayStop() {
		// Done is closed anyway. A caller waiting on it after a refused
		// Stop would otherwise block for ever on every adopted runtime,
		// which turns a safety refusal into a deadlock.
		r.stopOnce.Do(func() { close(r.done) })
		return fmt.Errorf("%w (%s)", ErrNotOurs, r.ownership)
	}
	r.stopOnce.Do(func() { r.stopErr = r.teardown() })
	return r.stopErr
}

// forceStop is teardown during a failed Start, where ownership is not
// in question because cux has just created the process.
func (r *Runtime) forceStop() {
	r.stopOnce.Do(func() { r.stopErr = r.teardown() })
}

func (r *Runtime) teardown() error {
	var firstErr error
	if r.client != nil {
		// For stdio this closes the writer, which is stdin, which is how
		// the server is asked to exit. For unix it closes the socket and
		// the process is signalled below.
		if err := r.client.Close(); err != nil {
			firstErr = err
		}
	}
	if r.proc != nil && r.proc.Process != nil {
		done := make(chan error, 1)
		go func() { done <- r.proc.Wait() }()

		// A stdio server exits when its stdin closes, which the client
		// close above already did. A UNIX server does not: it outlives
		// its connection by design, so closing the client can never end
		// it and the wait always expires.
		//
		// The first version had no SIGTERM at all, so every unix Stop
		// was a five-second stall and then a SIGKILL — measured by
		// review at 5.008s and `signal: killed`, with the server dying
		// mid-write to the home's session files. Ask first.
		select {
		case <-done:
		case <-time.After(stopGrace):
			_ = r.proc.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(stopGrace):
				_ = r.proc.Process.Kill()
				<-done
			}
		}
	}
	if r.cfg.Transport == Unix && r.cfg.SocketPath != "" {
		// Only ours. clearStaleSocket refuses anything that is not a
		// socket, so a hostile file left at the path is not unlinked by
		// cux on somebody else's behalf.
		if err := removeOwnSocket(r.cfg.SocketPath, r.socket); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	close(r.done)
	return firstErr
}

// Done is closed when a cux-owned runtime has been torn down.
func (r *Runtime) Done() <-chan struct{} { return r.done }

// StderrSnippet returns the first bytes the process wrote to stderr.
//
// The FIRST bytes, not the last, and the name says so: a bounded buffer
// that keeps the head was previously called a tail, which is a lie
// about which end of a failure you are reading.
//
// Redacted for any home that is not a fixture. Review found the
// initialize error embedding raw stderr, and Codex prints the path it
// could not read — so describeHome's careful refusal to name a managed
// home was defeated one line later by the process's own output, and a
// managed home's path contains an email address.
func (r *Runtime) StderrSnippet() string { return r.redact(r.stderrTail()) }

// safeStderr formats stderr for an error message, or nothing.
func (r *Runtime) safeStderr() string {
	s := r.redact(r.stderrTail())
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// redact removes the configured home from process output.
func (r *Runtime) redact(s string) string {
	if s == "" {
		return ""
	}
	if r.cfg.HomeKind != FixtureHome && r.cfg.Home != "" {
		s = strings.ReplaceAll(s, r.cfg.Home, "<"+r.cfg.HomeKind.String()+" home>")
	}
	return s
}

func (r *Runtime) stderrTail() string {
	if r.stderr == nil {
		return ""
	}
	return r.stderr.String()
}

// boundedBuffer keeps at most max bytes.
type boundedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.max - b.buf.Len()
	if room > len(p) {
		room = len(p)
	}
	if room > 0 {
		b.buf.Write(p[:room])
	}
	// Everything is reported as written: a process blocking because cux
	// stopped reading its stderr is a worse failure than losing a
	// diagnostic.
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
}
