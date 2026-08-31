package codexsupervisor

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
)

// One authenticated Codex runtime per slot home, across processes.
//
// # Why this is not the ownership registry
//
// The ownership registry answers "which cux ROOT may manage this
// account" -- a durable claim, taken at capture, held for the life of
// the slot. This answers "which PROCESS may run an authenticated Codex
// against this home right now", which is a lease measured in minutes.
//
// # Why one writer
//
// Phase 9 established that Codex owns the refresh lifecycle inside each
// home and rewrites auth.json when it rotates. Two Codex processes
// against one home are two rotation writers, and `AuthManager`'s
// refresh lock is INSIDE one process -- it cannot see another. Whether
// they would actually collide is unproven, and the default until it is
// proven has to be that they must not.
//
// # What this deliberately does NOT restrict
//
// Multiple CLIENTS on one app-server. Phase 8G established that is
// supported and safe: one process owns the credential and several
// connections talk to it. The dangerous thing is two app-SERVERS, and
// those are what the lease counts.
//
// The lock is an OS advisory file lock, so it is released when the
// process dies however it dies -- which matters more than tidiness: a
// crashed supervisor must not leave a slot permanently unusable.

// ErrSlotBusy means another process is running an authenticated Codex
// against this slot.
var ErrSlotBusy = errors.New("codexsupervisor: another process is already running Codex for this slot")

// Lease is a held claim on one slot's runtime.
type Lease struct {
	slot int
	home string
	lk   *lockfile.Lock
	path string
}

// leaseWait is how long to wait for a busy slot.
//
// Short. A caller that cannot have the slot should be told, not queued
// behind a session somebody may be using for an hour.
const leaseWait = 2 * time.Second

// AcquireLease takes the runtime lease for one slot home.
//
// Keyed on the CANONICAL home rather than the slot number, because the
// thing being protected is the directory: two slot records pointing at
// one home -- which the store forbids but a hand-edited file can
// produce -- must not yield two leases.
func AcquireLease(slot int, home string) (*Lease, error) {
	canonical, err := filepath.EvalSymlinks(home)
	if err != nil {
		// A home that cannot be resolved cannot be protected. Refused
		// rather than locked under its unresolved name, which would
		// let the same directory be leased twice under two spellings.
		return nil, fmt.Errorf("codexsupervisor: cannot resolve %s: %w", home, err)
	}
	dir := filepath.Join(paths.RuntimeDir(), "codex-leases")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// A hash of the path, not the path: a lock file named after a
	// directory is a file name of unbounded length containing
	// separators, and on some systems an email address.
	sum := sha256.Sum256([]byte(canonical))
	path := filepath.Join(dir, fmt.Sprintf("%x.lock", sum[:8]))

	lk, err := lockfile.Acquire(path, leaseWait)
	if err != nil {
		return nil, fmt.Errorf("%w: slot %d", ErrSlotBusy, slot)
	}
	return &Lease{slot: slot, home: canonical, lk: lk, path: path}, nil
}

// Release gives the lease up. Safe to call twice.
func (l *Lease) Release() {
	if l == nil || l.lk == nil {
		return
	}
	_ = l.lk.Unlock()
	l.lk = nil
}

// Slot and Home say what is leased.
func (l *Lease) Slot() int    { return l.slot }
func (l *Lease) Home() string { return l.home }
