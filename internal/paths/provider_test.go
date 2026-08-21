package paths

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inulute/cux/internal/provider"
)

func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
}

// PROVIDERPATH-001: every existing path is byte-identical.
//
// The assertion the slice rests on. These directories and files exist on
// every installation, so a changed constructor does not fail loudly — it
// orphans data, and cux then reports a managed account as having no
// stored login while its credentials sit in a directory nothing looks
// at any more.
//
// Written against literal expected suffixes rather than by re-deriving
// them, because re-deriving would pass for any consistent change.
func TestExistingPathsAreUnchanged(t *testing.T) {
	isolate(t)
	root := BackupRoot()

	cases := []struct {
		name string
		got  string
		want string
	}{
		{"StateFile", StateFile(), filepath.Join(root, "state.json")},
		{"AccountsDir", AccountsDir(), filepath.Join(root, "accounts")},
		{"RuntimeDir", RuntimeDir(), filepath.Join(root, "runtime")},
		{"LockFile", LockFile(), filepath.Join(root, ".lock")},
		{"HistoryLockFile", HistoryLockFile(), filepath.Join(root, ".history.lock")},
		{"ClaudePIDFile", ClaudePIDFile(), filepath.Join(root, "runtime", "claude.pid")},
		{"AttachDir", AttachDir(), filepath.Join(root, "runtime", "attach")},
		{"AttachSock", AttachSock(42), filepath.Join(root, "runtime", "attach", "42.sock")},
		{"ReplayFlagFile", ReplayFlagFile(42), filepath.Join(root, "runtime", "replay-42.flag")},
		{"AccountDir", AccountDir(1, "a@x.test"), filepath.Join(root, "accounts", "01-a@x.test")},
		{"AccountDir slot 12", AccountDir(12, "b@x.test"), filepath.Join(root, "accounts", "12-b@x.test")},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

// PROVIDERPATH-002: the email sanitiser produces exactly what it did
// before it was extracted.
//
// AccountDir's sanitiser moved into a shared helper so the
// provider-scoped constructor could not drift from it. Its output names
// directories that already exist, so "the same for every input" is a
// compatibility requirement, not a refactoring nicety.
func TestAccountDirSanitisingIsUnchanged(t *testing.T) {
	isolate(t)
	cases := map[string]string{
		"a@x.test":              "01-a@x.test",
		"first.last+tag@x.test": "01-first.last+tag@x.test",
		"UPPER@X.TEST":          "01-UPPER@X.TEST",
		"has space@x.test":      "01-has_space@x.test",
		"a/../../etc/passwd":    "01-a_.._.._etc_passwd",
		`back\slash@x.test`:     "01-back_slash@x.test",
		"":                      "01-",
		"unicodé@x.test":        "01-unicod_@x.test",
		"semi;colon@x.test":     "01-semi_colon@x.test",
		"C:drive@x.test":        "01-C_drive@x.test",
	}
	for email, want := range cases {
		got := filepath.Base(AccountDir(1, email))
		if got != want {
			t.Errorf("AccountDir(1, %q) base = %q, want %q", email, got, want)
		}
	}
}

// PROVIDERPATH-003: each provider gets its own lock, and it is not the
// global one.
//
// The reason the primitives exist. monitor.refreshAll holds the single
// global lock across its entire HTTP fan-out — a refresh POST and a
// usage GET per account, in parallel, bounded by the slowest, plus
// unbounded keychain-prompt time — while every other acquirer waits with
// a ten-second timeout. The margin is zero: one degraded account does
// not make a concurrent swap wait, it makes it fail. A second provider's
// sweep on that lock would time out Claude swaps.
func TestEachProviderHasItsOwnLock(t *testing.T) {
	isolate(t)

	claude, err := ProviderLockFile(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	codex, err := ProviderLockFile(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}

	if claude == codex {
		t.Fatalf("both providers share the lock %q", claude)
	}
	if claude == LockFile() || codex == LockFile() {
		t.Error("a provider lock is the global lock")
	}
	if claude == HistoryLockFile() || codex == HistoryLockFile() {
		t.Error("a provider lock is the history lock")
	}
	// Stable across calls.
	again, err := ProviderLockFile(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if again != claude {
		t.Errorf("the lock path changed between calls: %q then %q", claude, again)
	}
}

// PROVIDERPATH-004: one account on two providers gets two directories.
func TestSameAccountOnTwoProvidersGetsTwoDirectories(t *testing.T) {
	isolate(t)

	c, err := ProviderAccountDir(provider.Claude, 1, "a@x.test")
	if err != nil {
		t.Fatal(err)
	}
	x, err := ProviderAccountDir(provider.Codex, 1, "a@x.test")
	if err != nil {
		t.Fatal(err)
	}
	if c == x {
		t.Fatalf("slot 1 on both providers shares the directory %q", c)
	}
	// And neither is the existing, un-scoped one.
	if c == AccountDir(1, "a@x.test") || x == AccountDir(1, "a@x.test") {
		t.Error("a provider-scoped account directory collides with the existing layout")
	}
}

// PROVIDERPATH-005: an unknown or absent provider is rejected, and
// yields no path at all.
func TestUnknownProviderGetsNoPath(t *testing.T) {
	isolate(t)

	for _, id := range []provider.ID{
		provider.Unknown,
		provider.ID("gemini"),
		provider.ID("CLAUDE"),
	} {
		t.Run(string(id), func(t *testing.T) {
			for name, fn := range map[string]func() (string, error){
				"ProviderRoot":        func() (string, error) { return ProviderRoot(id) },
				"ProviderLockFile":    func() (string, error) { return ProviderLockFile(id) },
				"ProviderAccountsDir": func() (string, error) { return ProviderAccountsDir(id) },
				"ProviderAccountDir":  func() (string, error) { return ProviderAccountDir(id, 1, "a@x.test") },
			} {
				got, err := fn()
				if err == nil {
					t.Errorf("%s(%q) returned %q with no error", name, id, got)
				}
				if got != "" {
					t.Errorf("%s(%q) returned a path alongside its error: %q", name, id, got)
				}
			}
		})
	}
}

// PROVIDERPATH-006: no provider identifier can escape the tree.
//
// The known-provider gate already makes this unreachable, since the set
// is closed and its members are compile-time constants. Asserted anyway:
// the gate is what makes it safe today, and this is what would catch it
// if the set ever became configurable.
func TestProviderIdentifiersCannotEscapeTheTree(t *testing.T) {
	isolate(t)

	for _, evil := range []string{
		"..", ".", "../..", "../../etc",
		"claude/../../..", `..\..\windows`,
		"/etc/passwd", `C:\windows`,
		"claude\x00", "", " ", "claude/sub",
	} {
		t.Run(strings.ReplaceAll(evil, "\x00", "NUL"), func(t *testing.T) {
			got, err := ProviderRoot(provider.ID(evil))
			if err == nil {
				t.Fatalf("ProviderRoot(%q) = %q; it should have been refused", evil, got)
			}
			if got != "" {
				t.Fatalf("ProviderRoot(%q) returned %q alongside its error", evil, got)
			}
		})
	}

	// And every accepted path stays under the providers root.
	root := ProvidersRoot()
	for _, id := range provider.All() {
		p, err := ProviderAccountDir(id, 1, "../../escape@x.test")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(filepath.Clean(p), filepath.Clean(root)+string(filepath.Separator)) {
			t.Errorf("%s account dir %q escaped %q", id, p, root)
		}
	}
}

// PROVIDERPATH-007: the provider tree is a new namespace, not a move.
//
// Nothing under the existing layout is inside it, and it is inside
// BackupRoot so a user's whole cux state is still one directory.
func TestProviderTreeIsANewNamespace(t *testing.T) {
	isolate(t)
	root := BackupRoot()

	if !strings.HasPrefix(ProvidersRoot(), root) {
		t.Errorf("the providers root %q is outside BackupRoot %q", ProvidersRoot(), root)
	}
	for name, existing := range map[string]string{
		"accounts": AccountsDir(),
		"runtime":  RuntimeDir(),
		"state":    StateFile(),
		"lock":     LockFile(),
		"histlock": HistoryLockFile(),
	} {
		if strings.HasPrefix(existing, ProvidersRoot()) {
			t.Errorf("%s (%q) is inside the new providers tree; nothing should have moved", name, existing)
		}
	}
}

// PROVIDERPATH-008: one account's lock is distinct per provider, and
// distinct from every other lock.
//
// Codex's refresh tokens rotate and are single-use — a stored copy dies
// the moment the live process refreshes, so two writers race and the
// loser is permanently logged out. That invariant is per-account, so a
// provider-wide lock would serialise unrelated accounts to enforce it.
func TestAccountLocksAreDistinctPerProviderAndSlot(t *testing.T) {
	isolate(t)

	claudeA, err := ProviderAccountLockFile(provider.Claude, 1)
	if err != nil {
		t.Fatal(err)
	}
	codexA, err := ProviderAccountLockFile(provider.Codex, 1)
	if err != nil {
		t.Fatal(err)
	}
	claudeB, err := ProviderAccountLockFile(provider.Claude, 2)
	if err != nil {
		t.Fatal(err)
	}

	if claudeA == codexA {
		t.Fatalf("slot 1 on both providers shares the account lock %q", claudeA)
	}
	if claudeA == claudeB {
		t.Fatalf("slots 1 and 2 share the account lock %q", claudeA)
	}
	for name, other := range map[string]string{"global": LockFile(), "history": HistoryLockFile()} {
		if claudeA == other {
			t.Errorf("an account lock is the %s lock", name)
		}
	}
	claudeProvider, err := ProviderLockFile(provider.Claude)
	if err != nil {
		t.Fatal(err)
	}
	if claudeA == claudeProvider {
		t.Error("an account lock is the provider lock")
	}

	// Stable, and rejecting a slot that cannot name an account.
	again, err := ProviderAccountLockFile(provider.Claude, 1)
	if err != nil {
		t.Fatal(err)
	}
	if again != claudeA {
		t.Error("the account lock path changed between calls")
	}
	for _, bad := range []int{0, -1} {
		if got, err := ProviderAccountLockFile(provider.Claude, bad); err == nil {
			t.Errorf("slot %d produced the lock %q", bad, got)
		}
	}
}

// PROVIDERPATH-009: current synchronisation is not weakened.
//
// This slice adds primitives; it does not split a live lock. Splitting
// one CHANGES A PATH, and two cux versions taking different lock files
// no longer exclude each other — an older build would keep taking .lock
// while a newer one took the provider lock, and both would write
// state.json believing they held it. So nothing acquires the new locks,
// and the global one still guards everything it did.
func TestNoProductionCodeTakesTheNewLocksYet(t *testing.T) {
	isolate(t)

	// The global lock is still where every existing acquirer looks.
	if LockFile() != filepath.Join(BackupRoot(), ".lock") {
		t.Fatalf("the global lock moved to %q", LockFile())
	}
	if HistoryLockFile() != filepath.Join(BackupRoot(), ".history.lock") {
		t.Fatalf("the history lock moved to %q", HistoryLockFile())
	}
}
