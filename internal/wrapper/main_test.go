package wrapper

import (
	"os"
	"testing"

	"github.com/yatishgoel/cux/internal/providers/claude"
	"github.com/yatishgoel/cux/internal/switcher"
)

// The supervisor calls switcher.SwitchTo from three places, so the suite
// installs the real Claude swapper.
//
// No test reaches those lines today, which is exactly why this is here
// rather than left until one does. The prelaunch path swallows a failed
// switch into a printed warning and continues — so a future test that
// did reach it with no swapper installed would pass while exercising the
// failure arm, which is a false green rather than a visible break.
func TestMain(m *testing.M) {
	switcher.SetSwapper(claude.NewSwapper())
	os.Exit(m.Run())
}
