package status

import (
	"context"
	"errors"
	"fmt"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// The Codex reporter.
//
// Lives here rather than in the codex package for the reason ARCH-003
// exists: internal/providers/codex is an adapter, and a status snapshot
// is a consumer of one. It also lets the reporter answer questions the
// adapter has no opinion about — "can cux drive this runtime" is a fact
// about cux, not about Codex.

// controlNote says what cux can and cannot do with a Codex.
//
// Updated in Phase 8: cux CAN now start an app-server against a home it
// prepared, enumerate the threads it holds and attach a second client.
// What it still cannot do is the part this note exists to warn about --
// swapping an account under a running Codex, or resuming a session as
// one. Saying "cannot drive it" now would be false; saying nothing
// would be worse.
const controlNote = "cux can read this installation, start an app-server against a home it prepared, and enumerate its threads; swapping an account and resuming a session as one are not implemented"

// probeCapabilities is the small set worth asking about.
//
// Not every one of the 100 features Codex reports: a status snapshot is
// read by a person, and a hundred rows is not a report. These are the
// ones whose presence would change what a later phase can build.
var probeCapabilities = []string{
	"hooks",
	"remote_control",
	"apps",
	"code_mode_host",
}

// CodexReporter describes the Codex installation on this machine.
type CodexReporter struct {
	// detect and probe are the two subprocess calls this reporter makes.
	//
	// Seams, so a test of the MAPPING does not have to spawn processes
	// to get one. That was not a style preference: the mapping test
	// spawned two children and raced codex.probeTimeout, failing at 8.45s
	// against a 5s cap under a full parallel suite (#110). A test whose
	// subject is "does removed+enabled map to Unsupported" should not be
	// able to fail because the machine was busy.
	//
	// Nil means the real ones. Nothing outside this package sets them.
	detect  func(context.Context) codex.Installation
	probe   func(context.Context, []string) (map[string]provider.Support, error)
	resolve func(context.Context, provider.CapabilitySet) (provider.CapabilitySet, error)

	// PollUsage asks Codex's usage endpoint for a live reading.
	//
	// Off by default, and the default is the point. Every other field in
	// a Codex report comes from reading files and running one bounded
	// local probe; this one crosses the network carrying a bearer token.
	// A diagnostic that silently does that is surprising, so the caller
	// has to ask — see cux providers --refresh.
	//
	// Still read-only: the poll is a GET, a 401 is reported rather than
	// refreshed, and nothing about it writes to the Codex home.
	PollUsage bool
}

// NewCodexReporter returns the Codex reporter.
//
// Usage polling is off. NewCodexReporterWithUsage turns it on.
func NewCodexReporter() *CodexReporter { return &CodexReporter{} }

// NewCodexReporterWithUsage returns a reporter that will also poll.
func NewCodexReporterWithUsage() *CodexReporter { return &CodexReporter{PollUsage: true} }

// Report answers what cux knows about Codex, without touching it.
//
// Every failure becomes a diagnostic on this provider and nothing else.
// A Codex that cannot be read must not cost the caller what it knows
// about Claude.
func (r *CodexReporter) Report(ctx context.Context) ProviderStatus {
	declared := provider.Capabilities(provider.Codex)
	out := ProviderStatus{
		Provider: provider.Codex,

		// Stated, not left to inference — and DERIVED, so it cannot
		// drift from what cux actually declares. There is no Codex
		// runtime, no session adoption and no swap, so nothing in the
		// declared set is Supported and controlOf answers none.
		Declared:       declared,
		RuntimeControl: ControlOf(declared),
		ControlNote:    controlNote,
	}

	install := r.detector()(ctx)
	switch {
	case install.Found:
		out.Installed = Present
		out.Version = install.RawVersion
		// Found AND errored: the binary resolved and did not answer
		// --version. The first version put this arm first and discarded
		// install.Err, so a binary that exists but cannot be questioned
		// reported Present with an EMPTY version and no diagnostic —
		// the "field left empty, reader infers from silence" shape this
		// whole slice is written against, produced by the file whose doc
		// says every failure becomes a diagnostic.
		if install.Err != nil {
			out.Diagnostics = append(out.Diagnostics,
				Diagnostic{Summary: "version probe: " + install.Err.Error()})
		}
	case install.Err != nil:
		// Could not tell. NOT Absent — a broken override or an
		// unreadable binary is not the same as no Codex.
		out.Installed = Unknown
		out.Diagnostics = append(out.Diagnostics, Diagnostic{Summary: install.Err.Error()})
	default:
		out.Installed = Absent
	}

	// Identity is independent of the binary: a machine can hold a login
	// with no Codex on PATH, and saying so is more useful than saying
	// nothing.
	login, err := codex.Account(ctx)
	switch {
	case err == nil:
		out.Login = Present
		account := Account{Ref: login.Account}
		if r.PollUsage {
			// Asked for, never assumed. The reading is attributed to the
			// account it was polled for, and a failure is a diagnostic
			// on this provider rather than an empty usage field that
			// reads as "nothing to report".
			snap, perr := codex.NewUsageSource().Poll(provider.UsageRequest{Account: login.Account})
			switch {
			case perr != nil:
				out.Diagnostics = append(out.Diagnostics,
					Diagnostic{Summary: "usage poll: " + perr.Error()})
			default:
				account.Usage = &Usage{
					Windows:     snap.Windows,
					PolledAt:    snap.PolledAt,
					AuthExpired: snap.TokenExpired,
				}
			}
		}
		out.Accounts = []Account{account}
	case errors.Is(err, codex.ErrNoCodexHome), errors.Is(err, codex.ErrNotLoggedIn):
		out.Login = Absent
	default:
		// Unreadable, wrong store, malformed, no identity: each is a
		// real answer that is not "logged out".
		out.Login = Unknown
		out.Diagnostics = append(out.Diagnostics, Diagnostic{Summary: err.Error()})
	}

	if out.Installed == Present {
		// Resolve what the installed binary can settle.
		//
		// The declaration is the same on every machine; this is not,
		// which is why it happens here and not in
		// provider.Capabilities. codex.Resolve can only DOWNGRADE, so
		// RuntimeControl can only shrink -- a probe cannot hand cux a
		// control path it did not already declare.
		resolved, err := r.resolver()(ctx, declared)
		out.Declared = resolved
		out.RuntimeControl = ControlOf(resolved)
		if err != nil {
			out.Diagnostics = append(out.Diagnostics,
				Diagnostic{Summary: fmt.Sprintf("capability resolution: %v", err)})
		}

		caps, err := r.prober()(ctx, probeCapabilities)
		out.Capabilities = caps
		if err != nil {
			out.Diagnostics = append(out.Diagnostics,
				Diagnostic{Summary: fmt.Sprintf("capability probe: %v", err)})
		}
	} else {
		// No binary to ask, so every answer is unresolved — never
		// Unsupported, which would read as "this provider does not have
		// it" when the truth is "cux could not ask".
		out.Capabilities = map[string]provider.Support{}
		for _, name := range probeCapabilities {
			out.Capabilities[name] = provider.Unresolved
		}
	}

	return out
}

// detector and prober resolve the seams, defaulting to the real calls.
//
// Methods rather than fields set in a constructor, so a zero-value
// CodexReporter — which is what NewCodexReporter returns — still does
// the real thing. A seam that has to be wired to work is one somebody
// forgets to wire.
func (r *CodexReporter) detector() func(context.Context) codex.Installation {
	if r.detect != nil {
		return r.detect
	}
	return codex.Detect
}

func (r *CodexReporter) resolver() func(context.Context, provider.CapabilitySet) (provider.CapabilitySet, error) {
	if r.resolve != nil {
		return r.resolve
	}
	return codex.Resolve
}

func (r *CodexReporter) prober() func(context.Context, []string) (map[string]provider.Support, error) {
	if r.probe != nil {
		return r.probe
	}
	return codex.Capabilities
}
