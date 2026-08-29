package ownership

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

func registryPath(t *testing.T) string {
	t.Helper()
	dir, _, err := Domain()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, registryFileName)
}

// A registry cux cannot trust must fail closed.
//
// An unreadable registry is indistinguishable from one naming an owner.
// Guessing "probably nobody" is how a corrupt file creates the second
// writer this whole mechanism exists to prevent — so every one of these
// refuses the reservation rather than proceeding.
func TestAnUntrustworthyRegistryFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, path string)
	}{
		{"not JSON", func(t *testing.T, p string) {
			write(t, p, "{not json")
		}},
		{"a future version", func(t *testing.T, p string) {
			write(t, p, `{"version":99,"claims":[]}`)
		}},
		{"a claim with no account", func(t *testing.T, p string) {
			write(t, p, `{"version":1,"claims":[{"provider":"codex","root":"/tmp/x"}]}`)
		}},
		{"a claim with a relative root", func(t *testing.T, p string) {
			write(t, p, `{"version":1,"claims":[{"provider":"codex","accountId":"x","root":"rel"}]}`)
		}},
		{"an unknown provider", func(t *testing.T, p string) {
			write(t, p, `{"version":1,"claims":[{"provider":"gemini","accountId":"x","root":"/tmp/x"}]}`)
		}},
		{"one account recorded twice", func(t *testing.T, p string) {
			write(t, p, `{"version":1,"claims":[
			  {"provider":"codex","accountId":"x","workspaceId":"w","root":"/tmp/a"},
			  {"provider":"codex","accountId":"X","workspaceId":"w","root":"/tmp/b"}]}`)
		}},
		{"a directory where the file should be", func(t *testing.T, p string) {
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			domain(t)
			c := claim(t, "rootA", "user-x", "ws-1", 1)
			// Create the domain, then damage the registry.
			if err := Reserve(c, never); err != nil {
				t.Fatal(err)
			}
			p := registryPath(t)
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
			tc.write(t, p)

			other := claim(t, "rootB", "user-y", "ws-2", 1)
			if err := Reserve(other, never); !errors.Is(err, ErrRegistryUnreadable) {
				t.Fatalf("Reserve = %v, want ErrRegistryUnreadable", err)
			}
			if _, _, err := Holder(other); !errors.Is(err, ErrRegistryUnreadable) {
				t.Errorf("Holder = %v, want ErrRegistryUnreadable", err)
			}
		})
	}
}

// A symlinked registry is a claim store somebody else controls: reads
// answer from wherever it points and writes go there too, so a planted
// link both hides existing owners and redirects new claims.
func TestASymlinkedRegistryIsRefused(t *testing.T) {
	domain(t)
	c := claim(t, "rootA", "user-x", "ws-1", 1)
	if err := Reserve(c, never); err != nil {
		t.Fatal(err)
	}
	p := registryPath(t)
	elsewhere := filepath.Join(t.TempDir(), "attacker.json")
	write(t, elsewhere, `{"version":1,"claims":[]}`)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, p); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	other := claim(t, "rootB", "user-x", "ws-1", 1)
	err := Reserve(other, never)
	if !errors.Is(err, ErrRegistryUnreadable) {
		t.Fatalf("Reserve through a symlinked registry = %v, want ErrRegistryUnreadable", err)
	}
	// The MESSAGE, not just the refusal.
	//
	// The regular-file check below the symlink branch already refuses
	// this — a symlink's Lstat mode is not regular — so sabotage shows
	// the symlink branch is deletable with the suite still green. It
	// stays because "it is a symlink" tells a user what to look for and
	// "not a regular file" does not, and this is what keeps the wording
	// from being quietly lost.
	if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("error = %q, want it to name the symlink", err)
	}
}

// The registry names accounts and root paths. It holds no credential,
// and it is still nobody else's business.
func TestTheRegistryIsNotWorldReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX mode bits")
	}
	dir := domain(t)
	if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, registryPath(t), filepath.Join(dir, lockFileName)} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is mode %o, which others can read", p, fi.Mode().Perm())
		}
	}
}

// A domain directory left loose by an earlier version, or by a umask,
// is tightened rather than used as found.
func TestALooseDomainDirectoryIsTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no POSIX mode bits")
	}
	dir := domain(t)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("a pre-existing loose domain stayed at %o", fi.Mode().Perm())
	}
}

// Two roots racing for one account: exactly one wins.
//
// The domain lock is what makes this true, and it is a different file
// from the provider lock — which lives inside one backup root and so
// does not exclude a second root at all. That was half of why both
// roots could capture.
func TestConcurrentRootsCannotBothCommitOwnership(t *testing.T) {
	domain(t)

	const roots = 8
	claims := make([]Claim, roots)
	for i := range claims {
		claims[i] = claim(t, "root", "user-x", "ws-1", i+1)
	}

	var wg sync.WaitGroup
	results := make([]error, roots)
	start := make(chan struct{})
	for i := range claims {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = Reserve(claims[i], never)
		}(i)
	}
	close(start)
	wg.Wait()

	won := 0
	for i, err := range results {
		switch {
		case err == nil:
			won++
		case errors.Is(err, ErrOwnedElsewhere):
		default:
			t.Errorf("root %d failed unexpectedly: %v", i, err)
		}
	}
	if won != 1 {
		t.Fatalf("%d of %d roots committed ownership, want exactly 1", won, roots)
	}
	all, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Errorf("the registry holds %d claims for one account", len(all))
	}
}

// An unknown provider cannot be recorded at all: an owner cux does not
// understand is an owner nothing can check.
func TestAnUnknownProviderCannotBeRecorded(t *testing.T) {
	domain(t)
	for _, id := range []provider.ID{"", "gemini", "Codex"} {
		c := ClaimFor(provider.AccountRef{Provider: id, AccountID: "x"}, filepath.Join(t.TempDir(), "r"), 1)
		if err := Reserve(c, never); err == nil {
			t.Errorf("provider %q was recorded as an owner", id)
		}
	}
}

// A relative CUX_OWNERSHIP_DIR is refused rather than resolved against
// whatever the working directory happens to be — which would make the
// domain depend on where cux was run from.
func TestARelativeDomainIsRefused(t *testing.T) {
	t.Setenv(EnvDomain, "some/relative/dir")
	if _, _, err := Domain(); err == nil {
		t.Fatal("a relative ownership domain was accepted")
	}
	if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err == nil {
		t.Fatal("a reservation succeeded against a relative domain")
	}
}

// The default domain does not move when HOME does. That is the whole
// mechanism: a domain that followed HOME could not see the second root.
func TestTheDefaultDomainDoesNotFollowHome(t *testing.T) {
	t.Setenv(EnvDomain, "")
	first, scope, err := Domain()
	if err != nil {
		t.Fatal(err)
	}
	if scope == ScopeExplicit {
		t.Fatal("the domain is still explicit")
	}
	if scope == ScopeBackupRoot {
		t.Skip("no resolvable passwd home on this machine; the domain is the backup root by design")
	}

	t.Setenv("HOME", filepath.Join(t.TempDir(), "elsewhere"))
	t.Setenv("USERPROFILE", filepath.Join(t.TempDir(), "elsewhere"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(t.TempDir(), "xdg"))
	second, _, err := Domain()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("the ownership domain moved with HOME: %s -> %s", first, second)
	}
}

// The scope a caller is told is the scope it can honestly report.
func TestTheScopeReportsWhatItActuallyCovers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	t.Setenv(EnvDomain, dir)
	got, scope, err := Domain()
	if err != nil {
		t.Fatal(err)
	}
	if got != dir || scope != ScopeExplicit {
		t.Fatalf("Domain() = %q,%v, want %q,explicit", got, scope, dir)
	}
	for _, s := range []Scope{ScopeUser, ScopeExplicit, ScopeBackupRoot} {
		if s.Guarantee() == "" {
			t.Errorf("scope %v states no guarantee", s)
		}
	}
	// The degraded scope must not claim more than this root.
	if g := ScopeBackupRoot.Guarantee(); !strings.Contains(g, "THIS cux root only") {
		t.Errorf("the degraded scope overclaims: %q", g)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The registry read is bounded, the way codex.maxAuthFile bounds the
// credential read.
//
// Same-user trust boundary, so this is a footgun rather than a hole —
// but an unbounded read of an adjacent file is treated as a defect
// elsewhere in this repo, and a registry that has grown pathological
// should refuse rather than be loaded whole on every operation.
func TestAnOversizedRegistryIsRefused(t *testing.T) {
	domain(t)
	if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err != nil {
		t.Fatal(err)
	}
	p := registryPath(t)
	big := make([]byte, maxRegistry+1)
	for i := range big {
		big[i] = ' '
	}
	copy(big, []byte(`{"version":1,"claims":[]}`))
	if err := os.WriteFile(p, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := List(); !errors.Is(err, ErrRegistryUnreadable) {
		t.Fatalf("an oversized registry was read: %v", err)
	}
}
