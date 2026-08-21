package main

import (
	"fmt"

	"github.com/inulute/cux/internal/provider"
	"github.com/inulute/cux/internal/providers/claude"
	"github.com/inulute/cux/internal/ptyhost"
	"github.com/inulute/cux/internal/wrapper"
)

// runtimeFor picks the runtime for a provider.
//
// This is the dispatch, and it lives here because cmd/cux is the only
// package the layering permits to import both an orchestrator and an
// adapter. Putting it in wrapper would make the supervisor depend on
// every adapter; putting it in an adapter would make one provider
// responsible for choosing among the others.
//
// It fails closed. There is no default arm returning Claude — an
// unrecognised provider gets an error naming itself, because a
// fall-through that launches Claude means a future Codex session would
// silently run Claude against Claude's credentials. ARCH-001 is the test
// that keeps this shape.
func runtimeFor(pctx provider.Context, selfPath string) (wrapper.Runtime, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		rt, err := claude.NewRuntime(selfPath)
		if err != nil {
			return nil, err
		}
		return claudeRuntime{rt}, nil
	}
	return nil, fmt.Errorf("cux: no runtime for provider %q", pctx.Provider)
}

// claudeRuntime adapts *claude.Runtime to wrapper.Runtime.
//
// It exists only because Go has no return-type covariance: the adapter's
// Start returns *claude.Session, the seam's Start returns
// wrapper.Session, and those are different signatures however compatible
// the values are. The alternative is for providers/claude to import
// wrapper so it can name the interface — which drags monitor, switcher,
// config and strategy into the adapter and makes it heavier than the
// thing it adapts.
//
// This is the right place for it. cmd/cux is the one package permitted
// to know both an orchestrator and an adapter, so the conversion between
// them belongs here and nowhere else.
type claudeRuntime struct{ rt *claude.Runtime }

func (c claudeRuntime) Start(argv, env []string, host *ptyhost.Host) (wrapper.Session, error) {
	s, err := c.rt.Start(argv, env, host)
	if err != nil {
		// Returning s directly would hand back a non-nil interface
		// holding a nil *claude.Session, which compares != nil and
		// panics on first use. Callers check err first, but the trap
		// costs one line to close and an afternoon to find.
		return nil, err
	}
	return s, nil
}
