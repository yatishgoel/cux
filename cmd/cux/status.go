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
	state *store.State
	cache usage.Cache
	err   error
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
	// A missing cache is ordinary — nothing has polled yet — and is not
	// worth a diagnostic.
	if c, err := usage.LoadCache(); err == nil {
		r.cache = c
	}
	return r
}

func (r *claudeReporter) Report(context.Context) status.ProviderStatus {
	out := status.ProviderStatus{
		Provider: provider.Claude,

		// cux launches, swaps and resumes Claude. Stated rather than
		// implied, so the contrast with Codex is a value a reader can
		// compare instead of an absence they must interpret.
		RuntimeControl: status.ControlFull,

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
		if u, ok := r.cache.Lookup(acct.CacheKey(), acct.Email); ok {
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
		out.Accounts = append(out.Accounts, entry)
	}
	out.Login = status.Present
	return out
}

// providerStatus assembles the snapshot both providers appear in.
func providerStatus(ctx context.Context) status.Snapshot {
	return status.Collect(ctx, newClaudeReporter(), status.NewCodexReporter())
}
