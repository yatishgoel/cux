package config

import (
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// CAP-010: the attach capabilities are config-gated because attach is
// off by default.
//
// Lives here rather than in internal/provider so it can read the real
// defaults. The capability review found that the declaration was checked
// only against a copy of itself transcribed into a test file — nothing
// referenced an implementation, so a wrong entry would pass. This is one
// of the assertions that fails when the code moves rather than when
// someone forgets to update two places.
func TestAttachCapabilitiesMatchTheConfigDefaults(t *testing.T) {
	d := Defaults()
	claude := provider.Capabilities(provider.Claude)

	// Attach off by default is precisely why LocalAttach cannot be
	// Supported: mirroring a session is unavailable on a stock install.
	if d.Attach {
		t.Fatalf("attach now defaults to true; LocalAttach may no longer be config-gated — reconsider the declaration")
	}
	if got := claude.Support(provider.LocalAttach); got != provider.ConfigGated {
		t.Errorf("LocalAttach = %v, but attach defaults to %v", got, d.Attach)
	}
	if claude.Has(provider.LocalAttach) {
		t.Error("LocalAttach reports available while attach is off by default")
	}

	// AttachInput defaults true, but it only takes effect when Attach is
	// on, so keystroke injection is gated by the same switch.
	if got := claude.Support(provider.InjectKeystrokes); got != provider.ConfigGated {
		t.Errorf("InjectKeystrokes = %v, want config-gated", got)
	}
	if !d.AttachInput {
		t.Log("attach_input now defaults false; InjectKeystrokes is doubly gated")
	}
}
