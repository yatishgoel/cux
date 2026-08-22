package main

import (
	"context"
	"sort"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/status"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/usage"
)

// Assembling the provider-aware status snapshot.
//
// The Claude half lives here rather than in internal/status because what
// cux knows about Claude lives in store and the usage cache, and
// ARCH-005 forbids status from importing either. That is the rule doing
// its job: a status package able to read Claude's state would end up
// shaped like Claude's state.
//
// So Claude reaches the snapshot as DATA, assembled by the one package
// allowed to know both sides.
//
// Internal in Phase 6. No command calls this yet, deliberately: #92 is
// explicit that a read-only diagnostic command, if it earns its place,
// gets its own issue and its own review.

// claudeReporter describes Claude from cux's own state.
//
// Satisfies status.Reporter structurally; it names no status type beyond
// the ones it returns.
type claudeReporter struct {
	// state and cache are read once by the caller, so a report cannot
	// half-succeed against a file changing underneath it.
	state    *store.State
	cache    usage.Cache
	err      error
	cacheErr error
}

// newClaudeReporter reads what cux knows about Claude.
//
// Failures are carried, not returned: a Claude that cannot be read is a
// fact about Claude, and taking the whole snapshot down with it would
// erase what cux knows about Codex — the exact outcome per-provider
// diagnostics exist to prevent.
func newClaudeReporter() *claudeReporter {
	r := &claudeReporter{}
	st, err := store.Load()
	if err != nil {
		r.err = err
		return r
	}
	r.state = st
	// A MISSING cache is ordinary — nothing has polled yet. LoadCache
	// already returns an empty cache and a nil error for that, so the
	// only errors reaching here are real ones: unreadable, or malformed.
	// Swallowing those made a corrupt cache indistinguishable from a
	// fresh install, which is the same lie Presence exists to prevent,
	// one level down.
	c, err := usage.LoadCache()
	if err != nil {
		r.cacheErr = err
		return r
	}
	r.cache = c
	return r
}

func (r *claudeReporter) Report(context.Context) status.ProviderStatus {
	declared := provider.Capabilities(provider.Claude)
	out := status.ProviderStatus{
		Provider: provider.Claude,

		// Derived from what cux declares, not written here. The first
		// version hardcoded ControlFull in this file and ControlNone in
		// the Codex reporter — two hand-maintained restatements of a
		// fact provider.CapabilitySet already owns, free to drift from
		// it and from each other.
		Declared:       declared,
		RuntimeControl: status.ControlOf(declared),

		// Claude is not a binary cux detects; it is the runtime cux
		// wraps, and cux does not currently version-probe it. Unknown is
		// the honest answer, and it is not Absent.
		Installed: status.Unknown,
	}

	if r.err != nil {
		out.Login = status.Unknown
		out.Diagnostics = append(out.Diagnostics, status.Diagnostic{Summary: r.err.Error()})
		return out
	}
	if r.cacheErr != nil {
		out.Diagnostics = append(out.Diagnostics, status.Diagnostic{
			Summary: "usage cache unreadable: " + r.cacheErr.Error(),
		})
	}
	if r.state == nil || len(r.state.Accounts) == 0 {
		out.Login = status.Absent
		return out
	}

	// Slot order, so two runs render the same. Map iteration would not.
	slots := make([]int, 0, len(r.state.Accounts))
	for slot := range r.state.Accounts {
		slots = append(slots, slot)
	}
	sort.Ints(slots)

	for _, slot := range slots {
		acct := r.state.Accounts[slot]
		entry := status.Account{Ref: acct.Ref()}
		// The canonical seat key ONLY. Cache.Lookup also falls back to
		// the bare email for entries written before seats were keyed —
		// and two accounts sharing an email in different organizations
		// have different seats but the same fallback, so one legacy
		// reading would be reported as both accounts' current usage.
		// That is the collision requirement failing at the data level
		// while the keys stay correctly distinct.
		//
		// A swap path can afford that fallback; a report a person reads
		// and pastes into an issue cannot.
		if u, ok := r.cache[acct.CacheKey()]; ok {
			// Through Snapshot, which is where roles are attached. Hand-
			// building the windows here would drop them silently, and a
			// window with no role decides nothing — which for Claude's
			// two decisive windows would quietly disable swapping.
			snap := u.Snapshot(entry.Ref)
			entry.Usage = &status.Usage{
				Windows:     snap.Windows,
				PolledAt:    snap.PolledAt,
				AuthExpired: snap.TokenExpired,
			}
		}
		if slot == r.state.ActiveSlot {
			entry.Active = true
		}
		out.Accounts = append(out.Accounts, entry)
	}
	out.Login = status.Present
	return out
}

// providerStatus assembles the snapshot both providers appear in.
func providerStatus(ctx context.Context) status.Snapshot {
	return status.Collect(ctx, newClaudeReporter(), status.NewCodexReporter())
}
