// Package history is the persistent log of every account swap cux
// performs. Each Append writes one Entry to a JSON file under the cux
// runtime directory. The file is capped at MaxEntries; appending past
// the cap drops the oldest entries to keep the file size bounded.
//
// The log is primarily for the user's benefit — `cux history` shows it —
// and for postmortems when something goes wrong.
//
// One trigger class is NOT merely informational: wrapper.recentlyRebalanced
// reads TriggerRebalance entries to enforce the drain-recovery cooldown, so
// a lost rebalance entry disables an anti-flap guard. Callers that record a
// rebalance should surface a write failure rather than discarding it; the
// rest remain best-effort.
package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
)

// lockTimeout matches every other lock user in the tree.
const lockTimeout = 10 * time.Second

// MaxEntries is the cap. Older entries are dropped on append.
const MaxEntries = 1000

const fileName = "swap-history.json"

// Trigger labels every entry with what caused the swap. Keep these
// stable — they end up in the user's history output and any tooling
// they write against it.
type Trigger string

const (
	TriggerManual    Trigger = "manual"     // user typed /switch or `cux switch`
	TriggerThreshold Trigger = "threshold"  // wrapper saw cached usage cross a cap
	TriggerRateLimit Trigger = "rate-limit" // PostToolUseFailure hook fired
	TriggerRebalance Trigger = "rebalance"  // drain mode hopped back to priority
)

// Entry is one swap event. Usage fields are best-effort: if cached
// usage is not yet available we leave them zero, which downstream code
// treats as "no data, do not display."
type Entry struct {
	Timestamp time.Time `json:"timestamp"`
	From      string    `json:"from"` // email of source account
	To        string    `json:"to"`   // email of target account
	Trigger   Trigger   `json:"trigger"`
	Reason    string    `json:"reason,omitempty"`
	SessionID string    `json:"sessionId,omitempty"`
	CWD       string    `json:"cwd,omitempty"`

	FromUsage5h float64 `json:"fromUsage5h,omitempty"`
	FromUsage7d float64 `json:"fromUsage7d,omitempty"`
	ToUsage5h   float64 `json:"toUsage5h,omitempty"`
	ToUsage7d   float64 `json:"toUsage7d,omitempty"`
}

// acquireLock serialises a history mutation.
//
// The backup root is created first: lockfile.Acquire opens the lock file
// with O_CREATE, which still fails if the parent directory is absent — as
// it is on a first run, before anything has written state. monitor does
// the same thing for the same reason (see TestRefreshAllCreatesDataDirBeforeLock).
func acquireLock() (*lockfile.Lock, error) {
	if err := os.MkdirAll(filepath.Dir(paths.HistoryLockFile()), 0o700); err != nil {
		return nil, fmt.Errorf("history: mkdir data dir: %w", err)
	}
	lk, err := lockfile.Acquire(paths.HistoryLockFile(), lockTimeout)
	if err != nil {
		return nil, fmt.Errorf("history: acquire lock: %w", err)
	}
	return lk, nil
}

// Append writes one entry, dropping the oldest entries if the file
// has hit MaxEntries. Atomic — readers never see a partial file.
func Append(e Entry) error {
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if e.Trigger == "" {
		return errors.New("history: empty trigger")
	}

	// Serialised: load-append-truncate-save is a read-modify-write, and
	// two terminals swapping at once would otherwise each load the same
	// file and the second save would discard the first's entry.
	//
	// The lock is history's own, not paths.LockFile(). See
	// paths.HistoryLockFile for why sharing the global one would be both
	// slower and deadlock-prone.
	lk, err := acquireLock()
	if err != nil {
		return err
	}
	defer lk.Unlock() //nolint:errcheck

	entries, err := load()
	if err != nil {
		return err
	}
	entries = append(entries, e)
	if len(entries) > MaxEntries {
		entries = entries[len(entries)-MaxEntries:]
	}
	return save(entries)
}

// Tail returns the most recent n entries (oldest first). n <= 0
// returns every entry on disk.
//
// Deliberately NOT locked. save() writes through atomicfile, so a reader
// always sees either the whole previous file or the whole new one, never
// a torn write. Locking reads would put wrapper.recentlyRebalanced —
// which runs at every turn boundary — behind any in-flight append.
//
// One caveat, handled in atomicfile rather than here: on Windows
// os.ReadFile opens without FILE_SHARE_DELETE, so a reader holding this
// file open can make a concurrent replace-rename fail with a sharing
// violation. atomicfile.Write retries briefly for exactly that reason.
func Tail(n int) ([]Entry, error) {
	entries, err := load()
	if err != nil {
		return nil, err
	}
	if n > 0 && len(entries) > n {
		return entries[len(entries)-n:], nil
	}
	return entries, nil
}

// Clear deletes every recorded entry. Idempotent — clearing an empty
// or non-existent log is fine.
func Clear() error {
	// Locked for the same reason Append is: a clear racing an append must
	// not resurrect the removed file from the appender's stale in-memory
	// copy.
	lk, err := acquireLock()
	if err != nil {
		return err
	}
	defer lk.Unlock() //nolint:errcheck

	if err := os.Remove(filePath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("history: remove: %w", err)
	}
	return nil
}

// --- internals -----------------------------------------------------------

func filePath() string {
	return filepath.Join(paths.RuntimeDir(), fileName)
}

func load() ([]Entry, error) {
	b, err := os.ReadFile(filePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("history: read: %w", err)
	}
	if len(b) == 0 {
		return nil, nil
	}
	var entries []Entry
	if err := json.Unmarshal(b, &entries); err != nil {
		return nil, fmt.Errorf("history: parse: %w", err)
	}
	return entries, nil
}

func save(entries []Entry) error {
	if err := os.MkdirAll(paths.RuntimeDir(), 0o700); err != nil {
		return fmt.Errorf("history: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("history: marshal: %w", err)
	}
	return atomicfile.Write(filePath(), data, 0o600)
}
