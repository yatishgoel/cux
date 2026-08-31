// Package registry is the wrapper's heartbeat: every running cux
// wrapper self-reports what it is doing into one small JSON file under
// the runtime directory. Until now N concurrent sessions were invisible
// — `cux list` shows seats, nothing shows sessions. The registry makes
// "what is running on this machine, on which seat, in which state"
// answerable, for `cux sessions` today and for remote monitoring
// surfaces later.
//
// One file per wrapper PID, single writer (the wrapper itself), atomic
// writes — no locking needed. Liveness is decided by the reader: an
// entry whose PID is gone is a leftover from a crash and is cleaned up
// on the next List.
package registry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// States a wrapper can report.
const (
	StateRunning      = "running"
	StateSwapping     = "swapping"
	StateRetrying     = "retrying"
	StateWaitingReset = "waiting-reset"
)

// Entry is one running wrapper's self-reported status.
type Entry struct {
	PID int    `json:"pid"`
	CWD string `json:"cwd"`
	// Provider names which runtime this session is. Written by the
	// wrapper from the execution context.
	//
	// A session id is only meaningful alongside it: two providers mint
	// ids independently and nothing stops the strings from colliding, so
	// "session abc" is not an answer to "which session" until it says
	// whose. Recorded now, before a second provider exists, because a
	// registry that accumulated bare ids would have to be reinterpreted
	// later with no way to tell which entries were which.
	//
	// A provider.ID rather than a string: the edge costs nothing (this
	// package already imports paths, which imports provider), and the
	// zero value models "written before this field existed" exactly,
	// so a reader has Known() to hand instead of comparing to a literal.
	//
	// Empty on entries written before this field existed, and on entries
	// an older cux rewrites — each wrapper owns only its own file, so the
	// loss is scoped to that process rather than the registry.
	Provider   provider.ID `json:"provider,omitempty"`
	SessionID  string      `json:"sessionId,omitempty"`
	Seat       string      `json:"seat,omitempty"` // email claude was last launched on
	State      string      `json:"state"`
	Attachable bool        `json:"attachable,omitempty"` // wrapper serves an attach socket
	Detail     string      `json:"detail,omitempty"`     // human hint: "reset in 1h23m", "attempt 3"
	StartedAt  time.Time   `json:"startedAt"`
	UpdatedAt  time.Time   `json:"updatedAt"`

	// Live is the runtime's operational state, when a supervisor is
	// publishing one.
	//
	// NEUTRAL on purpose: a reader learns that a turn is running, or
	// waiting on a person, or failed, without knowing that Codex has an
	// app-server or that Claude has filesystem signals. Absent for a
	// wrapper that publishes none, which is every Claude session today.
	//
	// It holds no prompt, no model output and no token value. This is
	// what a session IS DOING, not what it is saying.
	Live *Live `json:"live,omitempty"`
}

// Live is a runtime's operational state, in provider-neutral terms.
type Live struct {
	// RuntimeID identifies the runtime within this process.
	RuntimeID string `json:"runtimeId,omitempty"`

	// Slot and Account say whose quota this runtime spends. Identifiers,
	// never credentials.
	Slot    int    `json:"slot,omitempty"`
	Account string `json:"account,omitempty"`

	// Session is the provider's own session identifier, if there is one.
	Session string `json:"session,omitempty"`

	// TurnPhase is where the current turn is: running, awaiting-human,
	// completed, failed, interrupted. A provider-neutral word.
	TurnPhase string `json:"turnPhase,omitempty"`

	// AwaitingHuman and HumanReason say a person is being asked
	// something. Kept alongside the phase rather than derived from it,
	// because the REASON is what tells a user what to go and do.
	AwaitingHuman bool   `json:"awaitingHuman,omitempty"`
	HumanReason   string `json:"humanReason,omitempty"`

	// Health is the watchdog's classification, and it is a CLASSIFICATION:
	// cux acts on none of it in Phase 10.
	Health string `json:"health,omitempty"`
	// HealthReason is the short sentence behind it. A bare
	// "suspected-stall" is unarguable; one that says which turn and how
	// long lets a reader see immediately whether cux is wrong.
	HealthReason string `json:"healthReason,omitempty"`

	// ErrorClass is the structured failure class, when a turn failed.
	ErrorClass string `json:"errorClass,omitempty"`

	// LastProgressAt is when the runtime last did something observable.
	LastProgressAt time.Time `json:"lastProgressAt,omitempty"`

	// Tokens is the current turn's token count. NOT account quota --
	// the usage monitor stays authoritative for that.
	Tokens int64 `json:"tokens,omitempty"`
}

func dir() string { return filepath.Join(paths.RuntimeDir(), "sessions") }

func file(pid int) string { return filepath.Join(dir(), strconv.Itoa(pid)+".json") }

// UpdateSelf mutates (or creates) the calling process's entry. Errors
// are swallowed on purpose: the heartbeat must never break a swap.
// selfProvider is which provider this process is running, set once at
// startup and applied to every write.
//
// Not a field the caller mutates, because UpdateSelf rebuilds a fresh
// Entry whenever the read fails — so a stamp applied at one call site
// and carried by read-modify-write is lost permanently on the first
// transient read error, and every later heartbeat then writes it empty.
// The provider does not change during a process's life, so it belongs
// where that is expressed.
var selfProvider provider.ID

// SetProvider records which provider this process is running. Call once,
// before the first heartbeat.
func SetProvider(id provider.ID) { selfProvider = id }

func UpdateSelf(mutate func(*Entry)) {
	pid := os.Getpid()
	e := Entry{PID: pid, StartedAt: time.Now().UTC()}
	if b, err := os.ReadFile(file(pid)); err == nil {
		_ = json.Unmarshal(b, &e)
	}
	if selfProvider != provider.Unknown {
		e.Provider = selfProvider
	}
	if e.CWD == "" {
		if cwd, err := os.Getwd(); err == nil {
			e.CWD = cwd
		}
	}
	mutate(&e)
	e.PID = pid
	e.UpdatedAt = time.Now().UTC()
	if err := os.MkdirAll(dir(), 0o700); err != nil {
		return
	}
	if b, err := json.MarshalIndent(e, "", "  "); err == nil {
		_ = atomicfile.Write(file(pid), b, 0o600)
	}
}

// RemoveSelf deletes the calling process's entry (normal exit).
func RemoveSelf() {
	_ = os.Remove(file(os.Getpid()))
}

// List returns every live wrapper's entry, oldest first. Entries whose
// process is gone are removed best-effort and not returned.
func List() []Entry {
	entries, err := os.ReadDir(dir())
	if err != nil {
		return nil
	}
	var out []Entry
	for _, de := range entries {
		if de.IsDir() || filepath.Ext(de.Name()) != ".json" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir(), de.Name()))
		if err != nil {
			continue
		}
		var e Entry
		if json.Unmarshal(b, &e) != nil || e.PID == 0 {
			continue
		}
		if !processAlive(e.PID) {
			_ = os.Remove(filepath.Join(dir(), de.Name()))
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}

// PruneDead removes session entries whose process is gone. List already
// drops them as a side effect, but only when something calls it — on a
// machine that never runs `cux sessions`, dead files pile up (issue #39:
// 22 of 34 entries were for processes that no longer existed, some days
// old). Called at wrapper startup, mirroring ReapStaleAttachSockets, so
// the sessions directory is self-healing. The caller's own entry is
// skipped: UpdateSelf may not have written it yet, and it is live anyway.
func PruneDead() {
	entries, err := os.ReadDir(dir())
	if err != nil {
		return
	}
	self := os.Getpid()
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		if processAlive(pid) {
			continue
		}
		_ = os.Remove(filepath.Join(dir(), name))
	}
}

// ReapStaleAttachSockets removes attach sockets left behind by wrappers
// that crashed or were killed: the listener died with its process, so a
// socket whose PID (its filename) is gone can never accept again — but
// while the file exists, attach surfaces (`cux attach`, cuxdeck bridges)
// keep probing a dead endpoint. Called at wrapper startup so the attach
// directory is self-healing, the same way List is for session entries.
// A wrapper's live socket is untouched: its PID probe says alive.
func ReapStaleAttachSockets() {
	entries, err := os.ReadDir(paths.AttachDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || filepath.Ext(name) != ".sock" {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(name, ".sock"))
		if err != nil || pid <= 0 {
			continue
		}
		if pid == os.Getpid() || processAlive(pid) {
			continue
		}
		_ = os.Remove(filepath.Join(paths.AttachDir(), name))
	}
}
