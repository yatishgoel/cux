package providerlock

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

// isolate points cux's data root at a fresh directory.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	return home
}

// shortTimeout makes "this blocks" provable in a suite people run.
func shortTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	restore := Timeout
	Timeout = d
	t.Cleanup(func() { Timeout = restore })
}

// The bug #58 was filed about: Acquire opens with O_CREATE, which still
// fails when the parent is absent — and that ENOENT reads as "the lock
// is held" rather than "the tree does not exist yet".
func TestALockCanBeTakenBeforeAnythingHasCreatedTheTree(t *testing.T) {
	isolate(t)

	// Nothing has run. No provider directory exists.
	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the tree already exists, so this asserts nothing (stat err = %v)", err)
	}

	lk, err := Provider(provider.Codex)
	if err != nil {
		t.Fatalf("taking a provider lock on a fresh machine: %v", err)
	}
	if err := lk.Unlock(); err != nil {
		t.Errorf("unlock: %v", err)
	}
}

func TestAnAccountLockCanBeTakenBeforeAnythingHasCreatedTheTree(t *testing.T) {
	isolate(t)

	lk, err := Account(provider.Codex, 1)
	if err != nil {
		t.Fatalf("taking an account lock on a fresh machine: %v", err)
	}
	if err := lk.Unlock(); err != nil {
		t.Errorf("unlock: %v", err)
	}
}

// The same slot serialises.
func TestTheSameAccountSlotSerialises(t *testing.T) {
	isolate(t)
	shortTimeout(t, 150*time.Millisecond)

	first, err := Account(provider.Codex, 1)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer first.Unlock()

	if second, err := Account(provider.Codex, 1); err == nil {
		second.Unlock()
		t.Fatal("two holders of one slot's lock at the same time")
	}
}

// Different slots must not block each other. A pool of accounts that
// serialises on every operation is a pool nobody can use.
func TestDifferentAccountSlotsDoNotBlockEachOther(t *testing.T) {
	isolate(t)
	shortTimeout(t, 150*time.Millisecond)

	one, err := Account(provider.Codex, 1)
	if err != nil {
		t.Fatalf("slot 1: %v", err)
	}
	defer one.Unlock()

	two, err := Account(provider.Codex, 2)
	if err != nil {
		t.Fatalf("slot 2 blocked on slot 1's lock: %v", err)
	}
	defer two.Unlock()
}

// Claude does not get a provider lock at all — it uses cux's global one.
//
// Enforced rather than scanned for. The first version of this rule was a
// test that looked for the literal "provider.Claude" beside a lock call
// in production code; an aliased constant defeats that, and so does a
// loop over a slice of providers. Both were tried and both walked past
// it, which is why the refusal lives in the code.
func TestClaudeIsRefusedAProviderLock(t *testing.T) {
	isolate(t)

	if lk, err := Provider(provider.Claude); !errors.Is(err, ErrClaudeUsesTheGlobalLock) {
		if lk != nil {
			lk.Unlock()
		}
		t.Fatalf("err = %v, want ErrClaudeUsesTheGlobalLock", err)
	}
	if lk, err := Account(provider.Claude, 1); !errors.Is(err, ErrClaudeUsesTheGlobalLock) {
		if lk != nil {
			lk.Unlock()
		}
		t.Fatalf("account err = %v, want ErrClaudeUsesTheGlobalLock", err)
	}

	// Aliased and looped, the two shapes that defeated the scan.
	alias := provider.Claude
	if lk, err := Provider(alias); err == nil {
		lk.Unlock()
		t.Error("an aliased provider.Claude was given a lock")
	}
	for _, id := range []provider.ID{provider.Claude} {
		if lk, err := Account(id, 1); err == nil {
			lk.Unlock()
			t.Error("provider.Claude reached through a loop was given a lock")
		}
	}

	// And nothing was created for it — a refusal after creating the tree
	// has already leaked the namespace.
	root, err := paths.ProviderRoot(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("a refused Claude lock still created %s (stat err = %v)", root, err)
	}
}

// Codex is unaffected by that refusal.
func TestCodexStillGetsItsOwnLocks(t *testing.T) {
	isolate(t)
	shortTimeout(t, 150*time.Millisecond)

	p, err := Provider(provider.Codex)
	if err != nil {
		t.Fatalf("codex provider lock: %v", err)
	}
	defer p.Unlock()

	a, err := Account(provider.Codex, 1)
	if err != nil {
		t.Fatalf("codex account lock blocked on the provider lock: %v", err)
	}
	defer a.Unlock()
}

// The provider lock and the global cux lock are different files, so a
// Codex operation cannot stall a Claude swap.
func TestAProviderLockIsNotTheGlobalCuxLock(t *testing.T) {
	isolate(t)

	got, err := paths.ProviderLockFile(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if got == paths.LockFile() {
		t.Fatalf("the Codex provider lock is the global lock (%s)", got)
	}
	if filepath.Dir(got) == filepath.Dir(paths.LockFile()) {
		t.Errorf("the provider lock sits beside the global lock at %s; the namespace is the point",
			filepath.Dir(got))
	}
}

// An unknown provider gets no directory and no lock. Same rule the swap
// verifier dispatch follows: a provider cux cannot name is one whose
// isolation requirements nobody has decided.
func TestAnUnknownProviderGetsNoLock(t *testing.T) {
	isolate(t)

	for _, id := range []provider.ID{provider.Unknown, provider.ID("gemini"), provider.ID("../escape")} {
		if lk, err := Provider(id); err == nil {
			lk.Unlock()
			t.Errorf("provider %q was given a lock", string(id))
		}
		if lk, err := Account(id, 1); err == nil {
			lk.Unlock()
			t.Errorf("provider %q was given an account lock", string(id))
		}
	}
	// And nothing was created for them.
	if entries, err := os.ReadDir(paths.ProvidersRoot()); err == nil {
		for _, e := range entries {
			if e.Name() != "claude" && e.Name() != "codex" {
				t.Errorf("an unknown provider left %q behind", e.Name())
			}
		}
	}
}

// Slot numbers must be real. Zero and negative are cux bugs, not lock
// requests.
func TestAnInvalidSlotGetsNoLock(t *testing.T) {
	isolate(t)

	for _, slot := range []int{0, -1} {
		if lk, err := Account(provider.Codex, slot); err == nil {
			lk.Unlock()
			t.Errorf("slot %d was given a lock", slot)
		}
	}
}

// Releasing lets the next acquirer in — otherwise a crashed cux would
// wedge the account forever.
func TestReleasingALockLetsTheNextAcquirerIn(t *testing.T) {
	isolate(t)
	shortTimeout(t, 500*time.Millisecond)

	first, err := Account(provider.Codex, 3)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := first.Unlock(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	second, err := Account(provider.Codex, 3)
	if err != nil {
		t.Fatalf("second acquisition after release: %v", err)
	}
	second.Unlock()
}

// The directories cux creates hold copied credential material. They are
// not the place to be the exception to the tree's 0700.
func TestCreatedDirectoriesAreNotWorldReadable(t *testing.T) {
	// runtime.GOOS, not os.Getenv("GOOS"): GOOS is a build constant and
	// is never in the environment, so the env form skips nowhere and
	// reads as a platform guard that is not one.
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes; on Windows the ACL inherited from the parent applies")
	}
	isolate(t)

	lk, err := Account(provider.Codex, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Unlock()

	root, _ := paths.ProviderRoot(provider.Codex)
	lockPath, _ := paths.ProviderAccountLockFile(provider.Codex, 1)
	for _, dir := range []string{paths.ProvidersRoot(), root, filepath.Dir(lockPath)} {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if mode := fi.Mode().Perm(); mode&0o077 != 0 {
			t.Errorf("%s is mode %o; group and other must have nothing", dir, mode)
		}
	}
}

// Ensure is idempotent: calling it twice is what every acquisition does.
func TestEnsuringTheTreeTwiceIsHarmless(t *testing.T) {
	isolate(t)

	for i := 0; i < 3; i++ {
		if _, err := paths.EnsureProviderRoot(provider.Codex); err != nil {
			t.Fatalf("ensure %d: %v", i, err)
		}
		if _, err := paths.EnsureProviderAccountsDir(provider.Codex); err != nil {
			t.Fatalf("ensure accounts %d: %v", i, err)
		}
	}
}

// Ensuring a lock's parent must not create the lock file itself: a
// helper that did would leave a stale file behind when the acquisition
// that followed it failed.
func TestEnsuringALockParentDoesNotCreateTheLockFile(t *testing.T) {
	isolate(t)

	path, err := paths.EnsureProviderLockParent(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the lock file was created before anything acquired it (stat err = %v)", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Errorf("the lock's parent was not created: %v", err)
	}
}
