// Package codexsupervisor runs one cux-owned Codex app-server and keeps
// cux's picture of it current.
//
// It is the production consumer of codexevents and codexlive. Without
// it those packages are libraries whose only callers are their own
// tests, which is the state Phase 10 correctly refused to call
// complete.
//
// What it does: start a runtime against a verified ACTIVE slot, consume
// its events, maintain live state, classify health, and publish a
// neutral snapshot to the registry that `cux sessions` already reads.
//
// What it does NOT do, in Phase 10: switch accounts, recover quota,
// retry turns, kill anything, or resume a thread anywhere. The watchdog
// classifies and the classification is published; policy belongs to a
// later phase.
package codexsupervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/yatishgoel/cux/internal/appserver"
	"github.com/yatishgoel/cux/internal/codexevents"
	"github.com/yatishgoel/cux/internal/codexlive"
	"github.com/yatishgoel/cux/internal/codexruntime"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
	"github.com/yatishgoel/cux/internal/registry"
)

// ErrSlotNotActive means the slot cannot run authenticated work.
var ErrSlotNotActive = errors.New("codexsupervisor: that slot is not an active managed slot")

// ErrNotOwned means another cux root holds the claim on this account.
var ErrNotOwned = errors.New("codexsupervisor: another cux installation owns this account")

// Options configure a supervisor.
type Options struct {
	// Slot is the managed slot to run. Required. There is no default,
	// because the default would be somebody's real account.
	Slot int

	// Exe overrides the Codex binary. Empty resolves the installed one.
	Exe string

	// WorkDir is the working directory for the runtime.
	WorkDir string

	// Limits are the watchdog's thresholds. Zero means the defaults.
	Limits codexlive.Limits

	// PublishEvery bounds how often the registry is rewritten. Zero
	// means a sensible default: a delta stream can produce hundreds of
	// events a second and the registry is a file.
	PublishEvery time.Duration
}

// Supervisor owns a runtime and the state derived from it.
type Supervisor struct {
	slot    codexstore.Slot
	runtime *codexruntime.Runtime
	events  *codexevents.Source
	live    *codexlive.State
	limits  codexlive.Limits

	cleanupRoot func()
	lease       *Lease

	mu     sync.RWMutex
	health codexlive.Assessment
	ended  bool

	done chan struct{}
	wg   sync.WaitGroup
}

// Start resolves the slot, starts a runtime and begins observing.
//
// The slot is resolved from the STORE, and everything about it is
// checked here rather than trusted from a caller: a supervisor that
// took a home path and an account id would be a supervisor a caller
// could point at somebody else's credential.
func Start(ctx context.Context, opts Options) (*Supervisor, error) {
	if opts.Slot <= 0 {
		return nil, fmt.Errorf("%w: no slot named", ErrSlotNotActive)
	}
	st, err := codexstore.Load()
	if err != nil {
		return nil, err
	}
	sl, err := st.Get(opts.Slot)
	if err != nil {
		return nil, fmt.Errorf("%w: slot %d: %v", ErrSlotNotActive, opts.Slot, err)
	}
	if !sl.Custody.Active() {
		return nil, fmt.Errorf("%w: slot %d is %s, and only a slot Codex logged into may run authenticated work",
			ErrSlotNotActive, opts.Slot, describeCustody(sl.Custody))
	}
	home, err := sl.HomePath()
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(home); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%w: slot %d has no home on disk", ErrSlotNotActive, opts.Slot)
	}

	// The ownership claim must be THIS root's. Two cux installations
	// running a runtime for one account is two writers of one rotating
	// credential, which is the catastrophe Phase 7.5 exists to prevent.
	if err := requireOwnership(sl); err != nil {
		return nil, err
	}

	// And the runtime LEASE, which is a different question: ownership
	// says which cux root may manage the account, this says which
	// PROCESS may run an authenticated Codex against the home right
	// now. Two app-servers on one home are two rotation writers, and
	// AuthManager's refresh lock lives inside one process.
	lease, err := AcquireLease(opts.Slot, home)
	if err != nil {
		return nil, err
	}

	exe := opts.Exe
	if exe == "" {
		p, err := codex.ResolveBinary()
		if err != nil {
			return nil, err
		}
		exe = p
	}

	// A SHORT socket root, chosen for the 104-byte sun_path limit
	// rather than for tidiness.
	//
	// Phase 8C established the budget and cux's own runtime directory
	// blows it: on macOS $TMPDIR alone is ~50 characters before cux adds
	// anything, and under a test HOME it is worse. The first version of
	// this supervisor used paths.RuntimeDir() and could not start at
	// all -- caught by a test, which is the only reason it is not a
	// production failure on somebody's machine.
	root, cleanupRoot, err := shortSocketRoot(opts.Slot)
	if err != nil {
		lease.Release()
		return nil, err
	}
	sock, err := codexruntime.SocketPath(root, fmt.Sprintf("s%d", opts.Slot))
	if err != nil {
		cleanupRoot()
		lease.Release()
		return nil, err
	}

	rt, err := codexruntime.Start(ctx, codexruntime.Config{
		Exe: exe, Home: home,
		// The kind and the slot together. codexruntime re-checks the
		// store itself and builds the RuntimeAuthority from what IT
		// reads, so nothing here can manufacture authority.
		HomeKind: codexruntime.ActiveSlotHome, Slot: opts.Slot,
		Transport: codexruntime.Unix, SocketPath: sock, RuntimeRoot: root,
		WorkDir: opts.WorkDir, ClientName: "cux",
	})
	if err != nil {
		cleanupRoot()
		lease.Release()
		return nil, err
	}

	lim := opts.Limits
	if lim.RunningSilence == 0 || lim.TransportSilence == 0 {
		lim = codexlive.DefaultLimits()
	}
	s := &Supervisor{
		slot: sl, runtime: rt, limits: lim, cleanupRoot: cleanupRoot, lease: lease,
		events: codexevents.NewSource(rt.Client(), codexevents.DefaultBuffer),
		live:   codexlive.New(provider.Codex, sock),
		done:   make(chan struct{}),
	}
	every := opts.PublishEvery
	if every <= 0 {
		every = time.Second
	}
	s.wg.Add(1)
	go s.observe(every)
	return s, nil
}

// observe consumes events, keeps state and publishes.
//
// Publishing is throttled because a delta stream produces hundreds of
// events a second and the registry is a FILE. The state itself is
// updated on every event; only the write is paced.
func (s *Supervisor) observe(every time.Duration) {
	defer s.wg.Done()
	tick := time.NewTicker(every)
	defer tick.Stop()

	dirty := false
	for {
		select {
		case e, open := <-s.events.Events():
			if !open {
				// The connection ended. Publish the terminal picture
				// rather than leaving a "running" entry behind: a
				// registry that still says running after the process
				// died is worse than no entry.
				s.markEnded()
				s.publish()
				return
			}
			s.live.Apply(e, time.Now())
			dirty = true

		case <-tick.C:
			if dirty {
				s.publish()
				dirty = false
			}

		case <-s.done:
			s.markEnded()
			s.publish()
			return
		}
	}
}

func (s *Supervisor) markEnded() {
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
}

// transport is what the watchdog is told about the connection.
func (s *Supervisor) transport() codexlive.Transport {
	s.mu.RLock()
	ended := s.ended
	s.mu.RUnlock()
	if ended {
		return codexlive.Transport{Connected: false, ProcessAlive: false}
	}
	if s.runtime == nil {
		// A supervisor with no runtime knows nothing about a process.
		// Reported as gone rather than alive: the failure of an
		// incompletely built supervisor should be the safe one, and
		// "alive" is the answer that would have a reader believe in a
		// runtime that does not exist.
		return codexlive.Transport{Connected: false, ProcessAlive: false}
	}
	select {
	case <-s.runtime.Done():
		return codexlive.Transport{Connected: false, ProcessAlive: false}
	default:
	}
	return codexlive.Transport{Connected: true, ProcessAlive: true}
}

// publish writes the neutral snapshot to the registry.
//
// The snapshot carries identifiers, phases and timestamps. It carries
// no prompt, no model output, no approval payload and no token value --
// this is what the session is DOING, not what it is saying.
func (s *Supervisor) publish() {
	rep := s.live.Report(s.transport(), s.limits, time.Now())
	s.mu.Lock()
	s.health = rep.Assessment
	s.mu.Unlock()

	live := snapshot(rep, s.slot)
	registry.SetProvider(provider.Codex)
	registry.UpdateSelf(func(e *registry.Entry) {
		e.Provider = provider.Codex
		e.SessionID = live.Session
		e.Seat = s.slot.Email
		e.State = registryState(rep.Assessment.Health)
		e.Detail = rep.Assessment.Reason
		e.Live = live
	})
}

// snapshot turns a live report into the neutral block the registry
// carries.
//
// A named function rather than inline, so a test can prove the derived
// state actually comes from the observed state. An audit that only
// checks the IMPORT graph passes on a supervisor that imports codexlive
// and ignores it -- sabotage demonstrated exactly that.
func snapshot(rep codexlive.Report, sl codexstore.Slot) *registry.Live {
	live := &registry.Live{
		RuntimeID:    rep.RuntimeID,
		Slot:         sl.Slot,
		Account:      sl.AccountID,
		Health:       string(rep.Assessment.Health),
		HealthReason: rep.Assessment.Reason,
		ErrorClass:   string(rep.Assessment.ErrClass),
	}
	// The thread the assessment is about, when it is about one.
	for _, th := range rep.Threads {
		if rep.Assessment.ThreadID != "" && th.ThreadID != rep.Assessment.ThreadID {
			continue
		}
		live.Session = th.ThreadID
		live.TurnPhase = string(th.Phase)
		live.HumanReason = th.HumanReason
		live.AwaitingHuman = th.HumanReason != ""
		live.Tokens = th.Tokens
		live.LastProgressAt = th.UpdatedAt
		break
	}
	return live
}

// registryState maps a health classification onto the registry's own
// vocabulary, which predates this and is what `cux sessions` prints.
//
// SuspectedStall is deliberately NOT a distinct state: the registry's
// states are what cux is DOING, and cux is still running. The
// classification travels in Live.Health, where a reader can see it is a
// judgement.
func registryState(h codexlive.Health) string {
	switch h {
	case codexlive.RuntimeExited, codexlive.TransportLost:
		return "ended"
	}
	return registry.StateRunning
}

// Health is the watchdog's latest classification.
func (s *Supervisor) Health() codexlive.Assessment {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.health
}

// Live is the state, for a caller that wants more than the snapshot.
func (s *Supervisor) Live() *codexlive.State { return s.live }

// Client is the app-server connection. It carries the runtime
// authority, so a typed turn through it is possible and a raw one is
// not.
func (s *Supervisor) Client() *appserver.Client { return s.runtime.Client() }

// Slot is the slot this supervisor runs.
func (s *Supervisor) Slot() codexstore.Slot { return s.slot }

// StartTurn sends one model turn, through the typed capability.
//
// The account and slot come from the supervisor's OWN resolved slot,
// not from the caller: a caller that could name them could direct a
// turn at an account it is not entitled to. The connection then checks
// them against the authority codexruntime built from the store, so the
// two agree or nothing is sent.
//
// Not reachable from any CLI command in Phase 10.
func (s *Supervisor) StartTurn(ctx context.Context, threadID string, input []map[string]any) (codexevents.TurnStartResponse, error) {
	var res codexevents.TurnStartResponse
	if threadID == "" {
		return res, errors.New("codexsupervisor: a turn needs a thread")
	}
	err := s.Client().CallRuntime(ctx, appserver.RuntimeRequest{
		Op:         appserver.OpTurnStart,
		ForAccount: s.slot.AccountID,
		ForSlot:    s.slot.Slot,
		Params:     map[string]any{"threadId": threadID, "input": input},
	}, &res)
	if err != nil {
		return res, err
	}
	if res.Turn.ID != "" {
		s.live.TurnRequested(threadID, res.Turn.ID, time.Now())
	}
	return res, nil
}

// Stop ends the runtime and stops observing.
//
// The registry entry is removed rather than left saying "running": a
// stale entry claiming a live runtime is what makes a session list
// untrustworthy.
func (s *Supervisor) Stop() error {
	select {
	case <-s.done:
	default:
		close(s.done)
	}
	s.events.Close()
	err := s.runtime.Stop()
	s.wg.Wait()
	if s.cleanupRoot != nil {
		s.cleanupRoot()
	}
	s.lease.Release()
	registry.RemoveSelf()
	return err
}

// shortSocketRoot returns a directory whose paths fit sun_path.
//
// Under the system temp root rather than cux's own runtime directory,
// because the budget is 104 bytes on macOS and cux's runtime directory
// is most of that before a socket name is added. Mode 0700: the socket
// inside it is a control channel to a process holding a credential.
func shortSocketRoot(slot int) (string, func(), error) {
	dir, err := os.MkdirTemp("", "cx")
	if err != nil {
		return "", func() {}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, err
	}
	probe, err := codexruntime.SocketPath(dir, fmt.Sprintf("s%d", slot))
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, fmt.Errorf("codexsupervisor: no socket path fits here: %w", err)
	}
	_ = probe
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func describeCustody(c codexstore.Custody) string {
	if c.Held() {
		return "held (a copy of a native login, which cux may not use to authenticate)"
	}
	return "not captured"
}

// requireOwnership refuses to run a slot another cux root claims.
func requireOwnership(sl codexstore.Slot) error {
	mine := ownership.ClaimFor(sl.Ref(), paths.BackupRoot(), sl.Slot)
	var conflict error
	err := ownership.WithDomain(func(sess *ownership.Session) error {
		for _, held := range sess.Holder(mine) {
			if held.Root != mine.Root {
				// Another cux root claims this account. Running a
				// runtime for it anyway is two writers of one rotating
				// credential -- the catastrophe Phase 7.5 exists to
				// prevent, reached from a direction Phase 7.5 did not
				// cover because there were no runtimes then.
				conflict = fmt.Errorf("%w: %s holds the claim", ErrNotOwned, held.Root)
				return nil
			}
		}
		// No claim at all is NOT an error: claims are taken at capture
		// and a slot may predate the registry.
		return nil
	})
	if err != nil {
		return err
	}
	return conflict
}
