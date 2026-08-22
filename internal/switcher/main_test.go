package switcher

import (
	"os"
	"testing"

	"github.com/yatishgoel/cux/internal/providers/claude"
)

// The transaction cannot write credentials on its own any more, so the
// suite installs the real Claude swapper rather than a stand-in.
//
// These tests exist to pin what a swap does to a user's disk — stage
// before touching live, refresh the outgoing backups, credentials then
// identity, roll both back together. A fake would pin the seam and
// nothing behind it, which is the half that can corrupt a login.
//
// Importing the adapter from an orchestrator's test is the direction the
// layering allows: ARCH-003 forbids an adapter depending on its
// consumer, not the reverse, and providers/claude imports nothing from
// here.
func TestMain(m *testing.M) {
	SetSwapper(claude.NewSwapper())
	os.Exit(m.Run())
}
