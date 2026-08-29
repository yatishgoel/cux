package codexcapture

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yatishgoel/cux/internal/ownership"
)

// realDomain is the ownership domain this machine would really use,
// resolved before TestMain redirects it.
var realDomain = func() string {
	d, _, err := ownership.Domain()
	if err != nil {
		return ""
	}
	return d
}()

// TestMain pins the ownership domain for the whole binary.
//
// The domain deliberately does NOT follow HOME — that is the entire
// point of #122, since a domain that moved with HOME could not see the
// second root. The consequence is that a test which isolates only HOME
// writes claims into the developer's real ~/.cux-ownership and blocks
// their real captures. That happened on this change's first run.
//
// It is SAFETY-007's lesson applied to new state: per-test isolation is
// opt-in, and the failure mode is a test forgetting. Opt-out is the only
// version that holds for tests nobody has written yet.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cux-codexcapture-ownership-")
	if err != nil {
		panic("cux tests: cannot create an isolated ownership domain: " + err.Error())
	}
	os.Setenv(ownership.EnvDomain, filepath.Join(dir, "domain"))

	code := m.Run()

	os.RemoveAll(dir) // not deferred: os.Exit does not run defers
	os.Exit(code)
}

// The guard is worth exactly what this says it is.
func TestTheSuiteCannotReachTheRealOwnershipDomain(t *testing.T) {
	if realDomain == "" {
		t.Skip("no real ownership domain to be protected from")
	}
	got, _, err := ownership.Domain()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(got) == filepath.Clean(realDomain) {
		t.Fatalf("the ownership domain is the real one (%s): this suite can block the developer's real captures", got)
	}
}
