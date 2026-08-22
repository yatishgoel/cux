package hooks

import (
	"os"
	"testing"

	"github.com/yatishgoel/cux/internal/providers/claude"
	"github.com/yatishgoel/cux/internal/switcher"
)

// The threshold hook performs a real swap, so the suite installs the
// real Claude swapper.
//
// Two of these tests assert that the hook APPROVES the prompt — empty
// stdout — after switching, and approving is the default when nothing is
// written. So a swap that failed for want of a swapper would turn them
// from "the switch worked" into "the switch was refused and the hook
// blocked", which is a visible failure rather than a silent pass. That
// is what caught the missing install here.
func TestMain(m *testing.M) {
	switcher.SetSwapper(claude.NewSwapper())
	os.Exit(m.Run())
}
