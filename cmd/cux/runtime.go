package main

import (
	"fmt"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/monitor"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/claude"
	"github.com/yatishgoel/cux/internal/providers/codex"
	"github.com/yatishgoel/cux/internal/ptyhost"
	"github.com/yatishgoel/cux/internal/switcher"
	"github.com/yatishgoel/cux/internal/wrapper"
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
// Validating the provider before resolving the binary reverses what
// main.go did, where resolution came first and the context was checked
// later inside wrapper.Run. Unreachable today — NewContext(Claude)
// cannot fail — but the order is deliberate: refusing an unknown
// provider must not depend on Claude being installed, or the message a
// user gets for the wrong provider is "install Claude Code".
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

// sessionsFor picks the session support for a provider.
//
// Same shape and same reason as runtimeFor: no default arm. A
// fall-through here would hand a foreign provider Claude's transcript
// layout and Claude's --resume grammar, which is how a session belonging
// to one agent gets resumed into another.
func sessionsFor(pctx provider.Context) (wrapper.Sessions, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		return claude.NewSessions(), nil
	}
	return nil, fmt.Errorf("cux: no session support for provider %q", pctx.Provider)
}

// usageSourceFor picks the usage source for a provider.
//
// Fail-closed like the others. A default arm here would poll Claude's
// endpoint with whatever credential it was handed, for a provider whose
// credentials are not Claude's — a live request, to a real API, with
// somebody else's token.
func usageSourceFor(pctx provider.Context) (monitor.UsageSource, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		return claude.NewUsageSource(), nil
	case provider.Codex:
		return codex.NewUsageSourceIn(codexHomeFor), nil
	}
	return nil, fmt.Errorf("cux: no usage source for provider %q", pctx.Provider)
}

// codexHomeFor answers which directory holds one Codex account's
// credential.
//
// This lookup lives HERE rather than in the codex package on purpose.
// It is entirely about cux's own slot store — a concept the Codex
// adapter has no business knowing — and an adapter that imported it
// would be reaching into the orchestrator's state, which is the
// direction ARCH-003 forbids. The adapter is handed a function and
// learns nothing.
//
// An account cux does not manage falls back to the ambient CODEX_HOME.
// That is not a guess: it is the machine's own native login, which is
// exactly what Phase 6's source read, and refusing it would break the
// read-only reporting that already works. The identity check inside
// Poll is what keeps that fallback honest — a home holding a different
// account is refused there rather than filed under the wrong name.
func codexHomeFor(ref provider.AccountRef) (string, error) {
	s, _, err := codexstore.Inspect()
	if err != nil {
		return "", err
	}
	if sl, ok := s.FindByRef(ref); ok {
		home, err := sl.HomePath()
		if err != nil {
			return "", err
		}
		return home, nil
	}
	native, exists := codex.Home()
	if !exists {
		return "", fmt.Errorf("cux: %s is not a managed Codex slot and there is no native Codex login", ref.AccountID)
	}
	return native, nil
}

// eventsFor picks the event source for a provider.
//
// Fail-closed. Claude's transport is cux's own hook signals; handing
// them to another provider would mean it consuming events cux's Claude
// hooks wrote — one agent's turns driving another's supervisor.
func eventsFor(pctx provider.Context) (wrapper.EventSource, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		return claude.NewEvents(), nil
	}
	return nil, fmt.Errorf("cux: no event source for provider %q", pctx.Provider)
}

// swapperFor picks the credential swapper for a provider.
//
// Fail-closed, and this is the one where a default arm writes to a
// user's disk: Claude's mechanics against another provider's login would
// overwrite credential surfaces that are not its own, and back up the
// outgoing account through paths that do not describe it.
func swapperFor(pctx provider.Context) (switcher.Swapper, error) {
	if err := pctx.Valid(); err != nil {
		return nil, err
	}
	switch pctx.Provider {
	case provider.Claude:
		return claude.NewSwapper(), nil
	}
	return nil, fmt.Errorf("cux: no credential swapper for provider %q", pctx.Provider)
}

// installProviderServices wires the process-wide provider services.
//
// One call, at the top of main, because it covers every entry point: a
// hook invocation, a slash command, `cux list`, and the wrapper are all
// the same binary, and all of them can end up refreshing usage. The
// provider does not change during a process's life.
//
// A failure here is not fatal. Nothing has been asked for yet, and the
// services that were not installed refuse individually when something
// does ask — which keeps `cux version` working on a machine where the
// provider cannot be resolved, and keeps the refusal attached to the
// operation that needed it.
func installProviderServices() {
	pctx, err := provider.NewContext(provider.Claude)
	if err != nil {
		return
	}
	// One registration per provider cux has a source for. A provider
	// that has none simply is not registered, and a poll for it refuses
	// — which is what makes an account cux cannot serve visible rather
	// than silently served by somebody else's source.
	//
	// provider.All is the list, and it is the list the dispatch switch
	// must agree with: an arm added there without an entry here would
	// never be registered, every poll for it would refuse, and nothing
	// would say so at install time. TestEveryDispatchableProviderIsInAll
	// is what keeps the two together.
	for _, id := range provider.All() {
		pctx, err := provider.NewContext(id)
		if err != nil {
			continue
		}
		src, err := usageSourceFor(pctx)
		if err != nil {
			continue
		}
		monitor.SetUsageSource(id, src)
	}
	if sw, err := swapperFor(pctx); err == nil {
		switcher.SetSwapper(sw)
	}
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
//
// The load-bearing half is the nil guard in Start, not the conversion —
// and the second adapter will be written by copying this one, at which
// point the guard survives by luck. At N=2 this should become one
// generic wrapper so the check exists once.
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
