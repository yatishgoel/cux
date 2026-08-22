package history

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
)

// Tests for serialised history writes.
//
// Append is a load-append-truncate-save read-modify-write. Two terminals
// swapping at once each loaded the same file, and the second save
// discarded the first's entry — the same class of defect fixed for
// state.json in #14, in a different file.

func isolateHistory(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	if err := os.MkdirAll(paths.RuntimeDir(), 0o700); err != nil {
		t.Fatal(err)
	}
}

func entry(n int) Entry {
	return Entry{
		From:    fmt.Sprintf("from-%d@x.test", n),
		To:      fmt.Sprintf("to-%d@x.test", n),
		Trigger: TriggerManual,
		Reason:  fmt.Sprintf("writer %d", n),
	}
}

// HISTLOCK-001: N concurrent appends produce N durable entries.
//
// Writers are released from a single barrier so they genuinely overlap;
// the assertion is on the final file, so there is no timing threshold to
// tune and nothing to flake.
func TestConcurrentAppendsAllSurvive(t *testing.T) {
	isolateHistory(t)

	const writers = 16

	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	done.Add(writers)

	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		go func(n int) {
			defer done.Done()
			start.Wait()
			errs[n] = Append(entry(n))
		}(i)
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}

	got, err := Tail(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != writers {
		t.Fatalf("history has %d entries after %d concurrent appends, want %d — entries were lost",
			len(got), writers, writers)
	}

	seen := map[string]bool{}
	for _, e := range got {
		seen[e.Reason] = true
	}
	for i := 0; i < writers; i++ {
		if !seen[fmt.Sprintf("writer %d", i)] {
			t.Errorf("writer %d's entry is missing", i)
		}
	}
}

// HISTLOCK-002: the cap holds under concurrency. Appending past
// MaxEntries from many goroutines must still leave exactly MaxEntries,
// with the oldest dropped — not a file that grew unbounded or collapsed.
func TestConcurrentAppendsRespectTheCap(t *testing.T) {
	isolateHistory(t)

	// Seed to just under the cap so the concurrent burst crosses it.
	//
	// Written in one shot rather than via 995 locked Appends. The cost is
	// atomicfile's fsync per write (~5ms), not the lock — an uncontended
	// flock is a couple of microseconds — and 995 of them made this a 6.5s
	// test that runs repeatedly. The concurrent burst is the part under
	// test.
	const seed = MaxEntries - 5
	seeded := make([]Entry, 0, seed)
	for i := 0; i < seed; i++ {
		e := entry(-i - 1)
		e.Timestamp = time.Now().UTC()
		seeded = append(seeded, e)
	}
	if err := save(seeded); err != nil {
		t.Fatal(err)
	}

	const writers = 20
	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	done.Add(writers)
	for i := 0; i < writers; i++ {
		go func(n int) {
			defer done.Done()
			start.Wait()
			_ = Append(entry(n))
		}(i)
	}
	start.Done()
	done.Wait()

	got, err := Tail(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != MaxEntries {
		t.Fatalf("history has %d entries, want exactly MaxEntries (%d)", len(got), MaxEntries)
	}

	// The cap must drop the OLDEST, not an arbitrary slice: every one of
	// the concurrent writers' entries must have survived.
	seen := map[string]bool{}
	for _, e := range got {
		seen[e.Reason] = true
	}
	for i := 0; i < writers; i++ {
		if !seen[fmt.Sprintf("writer %d", i)] {
			t.Errorf("writer %d's entry was dropped instead of an older one", i)
		}
	}
}

// HISTLOCK-003: a Clear racing appends never resurrects removed entries.
//
// The earlier version of this test only checked that surviving entries
// were well-formed, which a resurrected entry also is — and which an
// absent file satisfies vacuously. It could not fail if the lock were
// removed from Clear.
//
// This version makes resurrection detectable: appends carry a
// monotonically increasing index, so whatever survives must be a
// CONTIGUOUS suffix. A gap means a stale in-memory copy was written back
// over a Clear.
func TestClearRacingAppendsNeverResurrectsEntries(t *testing.T) {
	isolateHistory(t)

	const appends = 40

	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	done.Add(2)

	appendErrs := make([]error, appends)
	go func() {
		defer done.Done()
		start.Wait()
		for i := 0; i < appends; i++ {
			e := entry(i)
			e.Reason = fmt.Sprintf("seq-%03d", i)
			appendErrs[i] = Append(e)
		}
	}()
	go func() {
		defer done.Done()
		start.Wait()
		for i := 0; i < 12; i++ {
			if err := Clear(); err != nil {
				t.Errorf("Clear: %v", err)
			}
		}
	}()
	start.Done()
	done.Wait()

	for i, err := range appendErrs {
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	got, err := Tail(0)
	if err != nil {
		t.Fatalf("history unreadable after concurrent clear/append: %v", err)
	}

	// Whatever survived must be contiguous and ascending. A resurrected
	// stale copy reintroduces entries the Clear removed, leaving a gap.
	var prev = -1
	for i, e := range got {
		if e.Trigger == "" || e.Timestamp.IsZero() {
			t.Fatalf("entry %d is malformed: %+v", i, e)
		}
		var seq int
		if _, err := fmt.Sscanf(e.Reason, "seq-%d", &seq); err != nil {
			t.Fatalf("entry %d has an unparseable reason %q", i, e.Reason)
		}
		if prev >= 0 && seq != prev+1 {
			t.Fatalf("entries are not contiguous: %d follows %d — a Clear was undone by a stale write", seq, prev)
		}
		prev = seq
	}
}

// HISTLOCK-004: Tail is deliberately lock-free and never blocks behind an
// append. wrapper.recentlyRebalanced calls it at every turn boundary.
//
// Asserted by reading while a writer holds the history lock: if Tail took
// the same lock, this would block until the writer released it.
func TestTailDoesNotBlockBehindAWriter(t *testing.T) {
	isolateHistory(t)
	if err := Append(entry(1)); err != nil {
		t.Fatal(err)
	}

	// Hold the history lock directly, simulating a long append.
	// Same package, so the unexported helper is callable directly; no
	// export_test.go indirection needed.
	lk, err := acquireLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Unlock() //nolint:errcheck

	readDone := make(chan error, 1)
	go func() {
		_, err := Tail(0)
		readDone <- err
	}()

	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("Tail returned %v while a writer held the lock", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Tail blocked behind the history lock; reads must stay lock-free")
	}
}

// HISTLOCK-006: history uses its OWN lock, not the global one.
//
// Falsifiable by construction: this holds paths.LockFile() — the lock
// monitor.refreshAll keeps across every HTTP round-trip — and asserts an
// Append still completes promptly. If HistoryLockFile ever became the
// same file, Append would stall for the full lockTimeout and this fails.
//
// The previous mapping for this row pointed at the lock-free-Tail test,
// which passes either way and could not falsify the claim.
func TestAppendDoesNotBlockBehindTheGlobalLock(t *testing.T) {
	isolateHistory(t)

	global, err := lockfile.Acquire(paths.LockFile(), lockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer global.Unlock() //nolint:errcheck

	done := make(chan error, 1)
	go func() { done <- Append(entry(1)) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Append returned %v while the global lock was held", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Append blocked behind the global lock; history must use its own")
	}
}

// HISTLOCK-005: an append still rejects an entry with no trigger, and
// does so without leaving the lock held.
func TestAppendStillValidatesAndReleasesTheLock(t *testing.T) {
	isolateHistory(t)

	if err := Append(Entry{From: "a", To: "b"}); err == nil {
		t.Fatal("an entry with no trigger was accepted")
	}

	// If the failed append had leaked the lock, this would time out.
	done := make(chan error, 1)
	go func() { done <- Append(entry(1)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("subsequent append failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a rejected append leaked the history lock")
	}
}
