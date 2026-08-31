// Package codexselect decides which Codex slot should run NEW work.
//
// NEW work only. An existing thread stays pinned to the slot that owns
// it: Phase 11 has not established that a Codex thread can be continued
// under a different account, and #19 -- the experiment that would --
// remains unrun. Selecting for new work and moving existing work are
// different problems and this package does the first one.
package codexselect

import (
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/provider"
)

// Ineligible says why a slot cannot be chosen.
//
// A typed reason rather than a bool, because "not eligible" is the
// answer a user most needs explained: the difference between "log in to
// that slot" and "that account is out of quota until 3pm" is the whole
// of what they should do next.
type Ineligible string

const (
	EligibleYes Ineligible = ""

	// ReasonNotActive: the slot holds a copy of a native login, or
	// nothing. Only a slot Codex logged into may authenticate.
	ReasonNotActive Ineligible = "not-active"

	// ReasonNoIdentity: the slot records no canonical account, so it
	// cannot be attributed, pooled or compared.
	ReasonNoIdentity Ineligible = "no-identity"

	// ReasonNoHome: the recorded home is gone.
	ReasonNoHome Ineligible = "no-home"

	// ReasonNotOwned: another cux root claims this account.
	ReasonNotOwned Ineligible = "not-owned"

	// ReasonQuotaUnknown: cux has no reading it is willing to act on.
	//
	// NOT the same as healthy. §9 of the brief and the whole point of
	// the freshness rule: an unknown reading must never outrank a known
	// good one, because "I could not measure it" is how a selector ends
	// up sending work to an exhausted account.
	ReasonQuotaUnknown Ineligible = "quota-unknown"

	// ReasonExhausted: the pool has no headroom.
	ReasonExhausted Ineligible = "exhausted"

	// ReasonAuthBroken: the provider rejected the credential.
	ReasonAuthBroken Ineligible = "auth-broken"

	// ReasonDisabled: a human turned it off.
	ReasonDisabled Ineligible = "disabled"
)

// Freshness is how much cux trusts a usage reading.
type Freshness string

const (
	// FreshnessUnknown is the zero value: no reading at all. Never
	// treated as zero usage -- a missing reading and an empty account
	// look identical only if you are not paying attention.
	FreshnessUnknown Freshness = ""
	// FreshnessLive came from a running runtime's own event stream.
	FreshnessLive Freshness = "live"
	// FreshnessRead came from asking a server just now.
	FreshnessRead Freshness = "read"
	// FreshnessCached came from a cache and is within the bound.
	FreshnessCached Freshness = "cached"
	// FreshnessStale came from a cache and is past the bound. A
	// reading, but not one to act on.
	FreshnessStale Freshness = "stale"
)

// Actionable reports whether a reading may drive a choice.
//
// Stale and unknown may be SHOWN and may not be ACTED ON. The
// distinction exists because "72% used, an hour ago" is worth printing
// and is not worth routing on.
func (f Freshness) Actionable() bool {
	return f == FreshnessLive || f == FreshnessRead || f == FreshnessCached
}

// Usage is what cux knows about one pool's allowance.
type Usage struct {
	Pool provider.QuotaPoolRef

	// Headroom is 100 minus the highest relevant utilisation, so bigger
	// is better and the units are obvious. Meaningless unless Freshness
	// is actionable.
	Headroom float64

	Freshness Freshness
	PolledAt  time.Time

	// ResetsAt is when the tightest window recovers, if known. Advisory:
	// §10 says provider observation wins over a local clock passing a
	// timestamp, so nothing here becomes eligible merely because a
	// deadline went by.
	ResetsAt time.Time

	// AuthRejected records that the provider refused the credential.
	// Distinct from "no reading": one is an answer.
	AuthRejected bool
}

// Exhausted reports a pool with no room, on evidence cux may act on.
func (u Usage) Exhausted() bool {
	return u.Freshness.Actionable() && u.Headroom <= 0
}

// Candidate is one slot considered for selection.
type Candidate struct {
	Slot    codexstore.Slot
	Account provider.AccountRef
	Pool    provider.QuotaPoolRef
	Usage   Usage

	// Disabled is a human's explicit "not this one".
	Disabled bool

	// HomePresent and Owned are checked by the caller, which is the
	// only thing that can look at a filesystem and an ownership
	// registry. Stated rather than inferred so this package stays
	// pure and testable.
	HomePresent bool
	Owned       bool
}

// Eligible reports whether this candidate may run new work, and if not,
// why.
//
// The order is deliberate: the reasons a human can DO something about
// come first, so the message a user sees is the most actionable true
// one rather than whichever check happened to be written first.
func (c Candidate) Eligible() Ineligible {
	switch {
	case c.Disabled:
		return ReasonDisabled
	case !c.Slot.Custody.Active():
		return ReasonNotActive
	case !c.Account.Identified():
		return ReasonNoIdentity
	case !c.HomePresent:
		return ReasonNoHome
	case !c.Owned:
		return ReasonNotOwned
	case c.Usage.AuthRejected:
		return ReasonAuthBroken
	case !c.Usage.Freshness.Actionable():
		return ReasonQuotaUnknown
	case c.Usage.Exhausted():
		return ReasonExhausted
	}
	return EligibleYes
}

// Explain renders a reason for a human.
func (r Ineligible) Explain(sl codexstore.Slot) string {
	switch r {
	case ReasonDisabled:
		return fmt.Sprintf("slot %d is disabled", sl.Slot)
	case ReasonNotActive:
		return fmt.Sprintf("slot %d is held, not active: run `cux codex login --slot %d`", sl.Slot, sl.Slot)
	case ReasonNoIdentity:
		return fmt.Sprintf("slot %d records no account identity", sl.Slot)
	case ReasonNoHome:
		return fmt.Sprintf("slot %d has no home on disk", sl.Slot)
	case ReasonNotOwned:
		return fmt.Sprintf("another cux installation owns slot %d's account", sl.Slot)
	case ReasonAuthBroken:
		return fmt.Sprintf("slot %d's credential was refused: run `cux codex login --slot %d`", sl.Slot, sl.Slot)
	case ReasonQuotaUnknown:
		return fmt.Sprintf("cux has no usable quota reading for slot %d", sl.Slot)
	case ReasonExhausted:
		return fmt.Sprintf("slot %d's account has no quota left", sl.Slot)
	}
	return ""
}
