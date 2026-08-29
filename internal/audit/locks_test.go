package audit

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providerlock"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// The ownership domain is anchored on the PASSWD home, which is the
	// whole point of #122 — so it does NOT move when HOME does, and a
	// test that sets only HOME writes claims into the developer's real
	// ~/.cux-ownership and blocks their real captures. Same hazard as
	// SAFETY-007, reintroduced by the fix for #122; pinned here and
	// guarded by each package's TestMain.
	t.Setenv(ownership.EnvDomain, filepath.Join(home, "ownership-domain"))
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return home
}

// Same slot serialises; different slots do not block each other.
//
// The second half is the one worth testing. A lock that is correct but
// too coarse is indistinguishable from a correct one until somebody
// runs two captures at once and finds cux serialising work that has
// nothing to do with each other — and the fix under time pressure is to
// remove locking, not to narrow it.
func TestAccountLocksSerialiseOneSlotAndOnlyOne(t *testing.T) {
	isolate(t)

	first, err := providerlock.Account(provider.Codex, 1)
	if err != nil {
		t.Fatal(err)
	}

	// A different slot must be free immediately.
	done := make(chan error, 1)
	go func() {
		lk, err := providerlock.Account(provider.Codex, 2)
		if err == nil {
			_ = lk.Unlock()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("slot 2 was blocked by slot 1's lock: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slot 2 blocked on slot 1's lock")
	}

	// The same slot must not be.
	same := make(chan error, 1)
	go func() {
		lk, err := providerlock.Account(provider.Codex, 1)
		if err == nil {
			_ = lk.Unlock()
		}
		same <- err
	}()
	select {
	case err := <-same:
		if err == nil {
			t.Fatal("two holders acquired one slot's lock at the same time")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the second acquisition neither blocked nor timed out")
	}
	_ = first.Unlock()
}

// A Claude lock is not a Codex lock, and the provider lock is not an
// account lock.
//
// Distinct FILES, checked on disk. Two names that resolve to one path
// is the failure, and comparing the constructors' return values would
// not see it.
func TestLockPathsAreProviderAndAccountScoped(t *testing.T) {
	isolate(t)

	seen := map[string]string{}
	record := func(what, path string) {
		if prev, ok := seen[path]; ok {
			t.Errorf("%s and %s are the same lock file: %s", prev, what, path)
		}
		seen[path] = what
	}

	pLock, err := paths.ProviderLockFile(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	record("the Codex provider lock", pLock)
	record("the global (Claude) lock", paths.LockFile())
	for _, slot := range []int{1, 2, 10} {
		p, err := paths.ProviderAccountLockFile(provider.Codex, slot)
		if err != nil {
			t.Fatal(err)
		}
		record("Codex slot "+string(rune('0'+slot%10))+" lock", p)
	}
	if len(seen) < 5 {
		t.Fatalf("only %d distinct lock paths were checked", len(seen))
	}
}

// Claude does not get a provider lock, and the refusal is explicit
// rather than a second lock nobody takes.
//
// Claude's credential operations serialise on the global lock. Handing
// Claude its own provider lock would mean two mutually invisible locks
// over one credential store — worse than no lock, because it looks
// locked.
func TestClaudeIsRefusedAProviderLock(t *testing.T) {
	isolate(t)
	for _, take := range []func() error{
		func() error { _, err := providerlock.Provider(provider.Claude); return err },
		func() error { _, err := providerlock.Account(provider.Claude, 1); return err },
	} {
		if err := take(); !errors.Is(err, providerlock.ErrClaudeUsesTheGlobalLock) {
			t.Errorf("Claude obtained a provider-scoped lock: %v", err)
		}
	}
}

// A traversal in a provider id must not put a lock outside cux's tree.
func TestALockPathCannotEscapeTheCuxRoot(t *testing.T) {
	home := isolate(t)
	root := filepath.Join(home, ".cux")
	for _, id := range []provider.ID{"../../etc", "..", "a/../../b", ".."} {
		p, err := paths.ProviderLockFile(id)
		if err != nil {
			continue // refused outright, which is the better answer
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil || rel == ".." || len(rel) > 2 && rel[:3] == "../" {
			t.Errorf("provider %q produced a lock outside the cux root: %s", id, p)
		}
	}
}

// A process that dies releases its lock. flock is held by the open file
// description, so the kernel drops it — but that is a property of the
// lock cux chose, and if it were ever swapped for a lockfile-with-a-PID
// this would be how a crashed capture wedges every later one.
func TestALockIsReleasedWhenItsHolderGoesAway(t *testing.T) {
	isolate(t)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lk, err := providerlock.Account(provider.Codex, 7)
		if err != nil {
			return
		}
		// Released without any tidy-up path running, the way a crash
		// would leave it.
		_ = lk.Unlock()
	}()
	wg.Wait()

	got := make(chan error, 1)
	go func() {
		lk, err := providerlock.Account(provider.Codex, 7)
		if err == nil {
			_ = lk.Unlock()
		}
		got <- err
	}()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("the lock was not released: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the lock outlived its holder")
	}
}

// The lock files themselves are not world-readable, where the platform
// has an opinion.
func TestLockParentsAreNotWorldReadable(t *testing.T) {
	// runtime.GOOS, not os.Getenv("GOOS"). GOOS is a build constant and
	// is never in the environment, so the env-var version skips nowhere
	// and fails on every Windows machine while Ubuntu-only CI stays
	// green. I have already made that mistake once in this project.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	isolate(t)
	dir, err := paths.EnsureProviderAccountLockParent(provider.Codex, 1)
	if err != nil {
		t.Fatal(err)
	}

	// Walk up to cux's own root and stop THERE.
	//
	// The first version stopped when it saw a component named ".cux",
	// which is the macOS and Windows layout. On Linux the root is
	// $XDG_DATA_HOME/cux, so that name never appeared, filepath.Dir("/")
	// returns "/" for ever, and the loop spun until CI killed the job at
	// six minutes with exit 143. A hardcoded path component is a
	// platform assumption; the constructor is not.
	// dir is the lock FILE's path, so start at its directory.
	stop := filepath.Clean(paths.BackupRoot())
	checked := 0
	for p := filepath.Dir(dir); ; p = filepath.Dir(p) {
		fi, err := os.Stat(p)
		if err != nil || !fi.IsDir() {
			break
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is mode %o, which others can read", p, fi.Mode().Perm())
		}
		checked++
		if filepath.Clean(p) == stop || filepath.Dir(p) == p {
			break
		}
	}
	if checked < 2 {
		t.Fatalf("only %d directories were checked between %s and %s", checked, dir, stop)
	}
}
