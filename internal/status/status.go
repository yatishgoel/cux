// Package status holds what cux knows about each provider, side by side.
//
// Internal. There is no CLI surface in this slice and none is implied:
// a read-only diagnostic command, if it earns its place, gets its own
// issue and its own review.
//
// # Why a package rather than a struct in cmd/cux
//
// The rule this exists to keep is that assembling a status snapshot must
// not reach into anything Claude-specific — not paths.ClaudePIDFile, not
// the transcript layout, not wrapper.Runtime, Sessions or EventSource,
// not switcher.Swapper, not the integration installer. In cmd/cux, which
// may import all of those, nothing would stop it. Here the compiler
// does, and ARCH-005 says so out loud.
//
// # Why reporters rather than a Collect that knows both providers
//
// The seam is defined at the consumer and satisfied structurally, as
// every other provider seam in cux is. status names no adapter type and
// no orchestrator type; a caller hands it things that can describe
// themselves.
//
// The asymmetry is real and deliberate: Codex can describe itself from
// its own package, and Claude cannot — what cux knows about Claude lives
// in store and monitor, which this package must not import. So cmd/cux
// builds the Claude reporter and status builds the Codex one.
package status

import (
	"context"
	"sort"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Reporter describes one provider.
//
// Structural: nothing implementing this needs to import status, and
// status imports nothing to define it.
type Reporter interface {
	// Report answers what cux knows. It must not return an error.
	//
	// Deliberate: a provider that cannot be inspected is a FACT about
	// that provider, not a failure of the snapshot. Returning an error
	// would let one unreadable provider abort the whole report, which is
	// exactly the outcome per-provider diagnostics exist to prevent.
	Report(ctx context.Context) ProviderStatus
}

// Presence is whether something is there, including "cux could not tell".
type Presence int

const (
	// Unknown is the zero value: nobody has established this.
	//
	// Zero-is-unknown rather than zero-is-absent, because a report that
	// forgot to fill a field must not read as a confident "no".
	Unknown Presence = iota
	Present
	Absent
)

func (p Presence) String() string {
	switch p {
	case Present:
		return "present"
	case Absent:
		return "absent"
	default:
		return "unknown"
	}
}

// Control is how much cux can drive a provider's runtime.
//
// # This is a projection, not a second model
//
// cux already models runtime control, decomposed and per-provider:
// provider.CapabilitySet names InPlaceCredentialSwap, RestartSwap,
// ResumeByRelaunch, InterruptProcess and the rest over a Support enum
// that distinguishes implemented from config-gated from probe-needed.
//
// The first version of this restated that as a hand-written constant in
// each reporter — ControlFull in cmd/cux, ControlNone in the Codex
// reporter — which is a second vocabulary for the same fact, in a second
// place, free to drift from the first. Review named it as exactly the
// lowest-common-denominator collapse provider/capability.go's own
// preamble rejects, and was right.
//
// So Control is DERIVED from the capability set and nothing sets it by
// hand. It exists because a report needs one word for a person to read;
// the structured answer travels beside it in Declared, and a caller that
// needs to know which swap is available reads that instead of this.
//
// A provider that can restart-swap but not resume is Partial, not Full:
// there is no honest single word for it, so the word says "some".
type Control int

const (
	// ControlUnknown is the zero value.
	ControlUnknown Control = iota

	// ControlNone: cux can observe this provider and cannot drive it.
	ControlNone

	// ControlPartial: cux can drive some of it. Which parts is in
	// Declared; this word only says "do not assume the rest".
	ControlPartial

	// ControlFull: cux can swap this provider's account and resume the
	// session afterwards.
	ControlFull
)

// ControlOf derives the summary from what a provider declares.
//
// Swapping is the capability the word is about: cux exists to move a
// session between accounts, and a provider it cannot swap is one it
// observes. Resuming afterwards is what makes a swap whole, so a
// provider that can swap and cannot resume is Partial.
func ControlOf(caps provider.CapabilitySet) Control {
	if len(caps) == 0 {
		return ControlUnknown
	}
	canSwap := caps.Has(provider.InPlaceCredentialSwap) || caps.Has(provider.RestartSwap)
	canResume := caps.Has(provider.ResumeByRelaunch) || caps.Has(provider.ResumeLiveSession)
	switch {
	case canSwap && canResume:
		return ControlFull
	case canSwap:
		return ControlPartial
	default:
		return ControlNone
	}
}

func (c Control) String() string {
	switch c {
	case ControlNone:
		return "none"
	case ControlPartial:
		return "partial"
	case ControlFull:
		return "full"
	default:
		return "unknown"
	}
}

// Account is one login, provider-qualified.
//
// A ref and nothing else. No token, no credential path, no keychain
// item — an account's identity is what a status report is for, and
// anything more is a leak waiting for a renderer.
type Account struct {
	Ref provider.AccountRef

	// Active marks the account a provider is currently using.
	//
	// A provider with no notion of an active account leaves this false
	// for all of them, which is honest: false means "not the active one",
	// and every account being false means there is no active one.
	Active bool

	// Usage is the most recent reading cux has, or nil if none.
	//
	// Nil is "cux has no reading", which covers both never-polled and
	// could-not-read. The difference belongs in a Diagnostic on the
	// provider, because it is a fact about cux's own state rather than
	// about the account.
	Usage *Usage
}

// Usage is one account's reading, flattened for display.
type Usage struct {
	Windows  []provider.UsageWindow
	PolledAt time.Time

	// AuthExpired records that the provider refused the credential.
	// Distinct from "no windows", which means a reading with nothing in
	// it — an account with room, not an account cux could not read.
	AuthExpired bool
}

// Diagnostic is something that went wrong for ONE provider.
//
// Carried rather than returned, so a Codex failure cannot erase what cux
// knows about Claude.
type Diagnostic struct {
	// Summary is safe to render. It is built from an error's message,
	// which every provider in cux is required to keep free of credential
	// material.
	Summary string
}

// ProviderStatus is everything cux knows about one provider.
type ProviderStatus struct {
	Provider provider.ID

	// Installed is tri-state on purpose. "cux could not tell" and "not
	// installed" are different sentences, and printing the second when
	// the first is true is a lie about the machine.
	Installed Presence

	// Version is what the binary reported, empty if unknown.
	Version string

	// Login is whether a usable login exists.
	Login Presence

	Accounts []Account

	// RuntimeControl is stated, never inferred from silence.
	//
	// #92 is explicit about this: leaving it empty and letting a reader
	// conclude "no runtime control" from an absent field is how a
	// snapshot becomes misleading. Codex answers ControlNone in Phase 6
	// with a reason beside it.
	//
	// Derived from Declared by ControlOf, never assigned by hand — see
	// Control for why.
	RuntimeControl Control

	// Declared is what cux says it can do with this provider,
	// independent of any probe. The structured answer RuntimeControl
	// summarises.
	//
	// Kept apart from Capabilities below, which is what the installed
	// runtime said about ITSELF. #90 required that separation and the
	// two disagree already: Phase 0 called app-server's methods stable
	// and 0.146.0's own help marks it experimental.
	Declared provider.CapabilitySet

	// ControlNote says WHY control is what it is, in words a person can
	// act on. Empty is only acceptable for ControlFull.
	ControlNote string

	// Capabilities is what the installed runtime reported about itself,
	// by the provider's own feature names. Observed, never declared —
	// provider.Capabilities is the declared side and the two are
	// deliberately not merged here.
	Capabilities map[string]provider.Support

	Diagnostics []Diagnostic
}

// Snapshot is every provider, side by side.
type Snapshot struct {
	Providers []ProviderStatus
	TakenAt   time.Time

	// Malformed records reporters the snapshot refused.
	//
	// Not a per-provider Diagnostic, because the defect is that cux
	// could not tell which provider it belonged to. Empty in every
	// correctly wired build.
	Malformed []Diagnostic
}

// Collect asks each reporter and assembles the result.
//
// One reporter panicking or hanging is not handled here: a Reporter is
// cux's own code, and swallowing a panic from it would hide a bug rather
// than a provider problem. What IS handled is the ordinary case of a
// provider cux cannot read, which every reporter reports as a
// diagnostic on itself.
func Collect(ctx context.Context, reporters ...Reporter) Snapshot {
	out := Snapshot{TakenAt: time.Now().UTC()}
	seen := map[provider.ID]bool{}
	for _, r := range reporters {
		if r == nil {
			continue
		}
		st := r.Report(ctx)
		// A reporter that names no provider, or a second one for a
		// provider already reported, is a wiring mistake. Keeping both
		// would leave Provider() returning whichever the sort put first
		// and silently discarding the other — so the mistake is recorded
		// where a reader will see it rather than hidden.
		switch {
		case !st.Provider.Known():
			out.Malformed = append(out.Malformed, Diagnostic{
				Summary: "a reporter returned a status naming no known provider",
			})
			continue
		case seen[st.Provider]:
			out.Malformed = append(out.Malformed, Diagnostic{
				Summary: "more than one reporter described " + string(st.Provider) +
					"; only the first is kept",
			})
			continue
		}
		seen[st.Provider] = true
		out.Providers = append(out.Providers, st)
	}
	// Stable order so two runs render the same. Alphabetical by id
	// rather than by registration, because a caller's argument order is
	// not something a reader should have to know.
	sort.SliceStable(out.Providers, func(i, j int) bool {
		return out.Providers[i].Provider < out.Providers[j].Provider
	})
	return out
}

// Provider returns the status for one provider.
func (s Snapshot) Provider(id provider.ID) (ProviderStatus, bool) {
	for _, p := range s.Providers {
		if p.Provider == id {
			return p, true
		}
	}
	return ProviderStatus{}, false
}

// Keys returns every account key in the snapshot.
//
// Exists to make collision-freedom testable: two providers reporting the
// same email, or the same uuid-shaped id, must still produce distinct
// keys. An account whose ref cannot be keyed is skipped rather than
// given a placeholder that could collide with a real one.
func (s Snapshot) Keys() []string {
	var out []string
	for _, p := range s.Providers {
		for _, a := range p.Accounts {
			k, err := a.Ref.Key()
			if err != nil {
				continue
			}
			out = append(out, string(k))
		}
	}
	return out
}
