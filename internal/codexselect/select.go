package codexselect

import (
	"fmt"
	"sort"

	"github.com/yatishgoel/cux/internal/provider"
)

// Reason is why a slot was chosen. Typed, because a future automatic
// recovery layer has to branch on it and an arbitrary string is not
// something to branch on.
type Reason string

const (
	ReasonExplicit     Reason = "explicit-user-choice"
	ReasonStayedPut    Reason = "stayed-on-current-slot"
	ReasonMoreHeadroom Reason = "more-headroom"
	ReasonOnlyOption   Reason = "only-eligible-slot"
	ReasonNoneEligible Reason = "no-eligible-slot"

	// ReasonQuotaNotConsulted: chosen without a quota reading, because
	// cux has none for any slot. Says so rather than implying the choice
	// was informed.
	ReasonQuotaNotConsulted Reason = "quota-not-consulted"
)

// Decision is a selection, with everything needed to argue with it.
//
// Inspectable on purpose: a selector that says only "slot 2" is a
// selector nobody can debug and nobody can audit later. It holds
// identifiers and percentages -- no token, no email-as-identity, no
// prompt.
type Decision struct {
	// Selected is the chosen slot, zero when nothing is eligible.
	Selected int
	Account  provider.AccountRef
	Pool     provider.QuotaPoolRef

	Reason    Reason
	Headroom  float64
	Freshness Freshness

	// Considered is every candidate and what became of it, in a stable
	// order. This is what makes a surprising choice explicable.
	Considered []Considered

	// Err explains a decision that selected nothing.
	Err error
}

// Considered is one candidate's fate.
type Considered struct {
	Slot      int
	Pool      provider.QuotaPoolRef
	Eligible  Ineligible
	Headroom  float64
	Freshness Freshness
	// CollapsedInto names the slot that represented this one's pool,
	// when two slots share an allowance.
	CollapsedInto int
}

// Options tune a selection.
type Options struct {
	// Explicit is a user's `--slot N`. It wins unless the slot is
	// unusable, and it is never silently replaced: a user who asked for
	// N and got M has been lied to about which account paid.
	Explicit int

	// Current is the slot cux is already using, if any. Stickiness is
	// measured against it.
	Current int

	// StickyMargin is how much more headroom another slot must have
	// before cux moves off Current, in percentage points.
	//
	// Non-zero for a reason: without it, 74% versus 75% free moves
	// every new thread to a different account, which spreads one
	// workload across accounts for no benefit and makes the session
	// list incomprehensible.
	StickyMargin float64
}

// DefaultStickyMargin is deliberately wide. Moving accounts should be
// something a user can explain, not the result of a rounding difference.
const DefaultStickyMargin = 10.0

// ErrNoneEligible means nothing may run new work.
type ErrNoneEligible struct{ Considered []Considered }

func (e *ErrNoneEligible) Error() string {
	return fmt.Sprintf("codexselect: no eligible Codex slot among %d considered", len(e.Considered))
}

// Select chooses a slot for NEW work.
//
// Deterministic: the same candidates in any order produce the same
// answer, because the comparison is total -- headroom, then pool key,
// then slot number. A selector that could return either of two slots is
// a selector whose bugs are unreproducible.
func Select(candidates []Candidate, opts Options) Decision {
	if opts.StickyMargin == 0 {
		opts.StickyMargin = DefaultStickyMargin
	}

	d := Decision{}
	byslot := map[int]Candidate{}
	for _, c := range candidates {
		byslot[c.Slot.Slot] = c
	}

	// --- Explicit choice ------------------------------------------------
	//
	// Checked first and answered on its own terms. A user who names a
	// slot gets that slot or an error -- never another account. §33:
	// silently running on a different account is lying about who paid.
	if opts.Explicit > 0 {
		c, ok := byslot[opts.Explicit]
		if !ok {
			d.Reason = ReasonNoneEligible
			d.Err = fmt.Errorf("codexselect: there is no slot %d", opts.Explicit)
			return d
		}
		// A narrower bar than automatic selection: see
		// Ineligible.BlocksExplicitChoice. The user has already chosen,
		// so cux refuses only for safety or usability -- never merely
		// because it could not read a quota number.
		if why := c.Eligible(); why.BlocksExplicitChoice() {
			d.Reason = ReasonNoneEligible
			d.Err = fmt.Errorf("codexselect: %s", why.Explain(c.Slot))
			d.Considered = []Considered{consider(c, why, 0)}
			return d
		}
		return chosen(c, ReasonExplicit, []Considered{consider(c, c.Eligible(), 0)})
	}

	// --- Collapse pools -------------------------------------------------
	//
	// Two slots for one account are one allowance (Phase 11A), so they
	// compete as one. Without this a selector "switches" from an
	// exhausted account to itself and reports more capacity than
	// exists.
	//
	// The representative is the lowest slot number, which is stable and
	// arbitrary -- the point is that a pool is counted once, not which
	// credential represents it.
	//
	// This sort is ALSO what makes the whole selection deterministic:
	// it totally orders the candidates before anything compares them,
	// so the ranking below cannot depend on the order a caller happened
	// to pass. The tie-breakers in that ranking are redundant given
	// this, and they stay because a later edit that drops this sort
	// should degrade the guarantee rather than lose it outright.
	sorted := append([]Candidate(nil), candidates...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Slot.Slot < sorted[j].Slot.Slot })

	rep := map[string]int{}
	var eligible []Candidate
	for _, c := range sorted {
		why := c.Eligible()
		if why != EligibleYes {
			d.Considered = append(d.Considered, consider(c, why, 0))
			continue
		}
		key := c.Pool.Key()
		if first, seen := rep[key]; seen {
			d.Considered = append(d.Considered, consider(c, EligibleYes, first))
			continue
		}
		rep[key] = c.Slot.Slot
		eligible = append(eligible, c)
		d.Considered = append(d.Considered, consider(c, EligibleYes, 0))
	}

	if len(eligible) == 0 {
		// Unknown quota is not exhausted quota.
		//
		// Ranking needs a reading, so a slot cux cannot measure is not
		// eligible for the comparison above -- and an unknown reading
		// must never outrank a known one. But when NOTHING is known,
		// there is no comparison to protect, and refusing leaves the
		// user with a slot that works and a selector that will not use
		// it. That is the state a fresh install is in: no usage has been
		// polled, so `cux codex run` without --slot refused every time
		// while `--slot 1` ran perfectly.
		//
		// So: fall through to the slots whose ONLY problem is that cux
		// has not measured them, choose deterministically, and say that
		// quota was not consulted rather than implying it was.
		if unmeasured := unmeasuredCandidates(sorted); len(unmeasured) > 0 {
			c := unmeasured[0]
			dd := chosen(c, ReasonQuotaNotConsulted, d.Considered)
			return dd
		}
		d.Reason = ReasonNoneEligible
		d.Err = &ErrNoneEligible{Considered: d.Considered}
		return d
	}

	// --- Rank -----------------------------------------------------------
	sort.Slice(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if a.Usage.Headroom != b.Usage.Headroom {
			return a.Usage.Headroom > b.Usage.Headroom
		}
		if a.Pool.Key() != b.Pool.Key() {
			return a.Pool.Key() < b.Pool.Key()
		}
		return a.Slot.Slot < b.Slot.Slot
	})
	best := eligible[0]

	// --- Stickiness -----------------------------------------------------
	//
	// Stay where cux already is unless the alternative is materially
	// better. Applies to the POOL, not the slot: moving between two
	// slots of one account is movement with no benefit at all.
	if opts.Current > 0 {
		if cur, ok := byslot[opts.Current]; ok && cur.Eligible() == EligibleYes {
			if provider.SamePool(cur.Account, best.Account) {
				return chosen(cur, ReasonStayedPut, d.Considered)
			}
			if best.Usage.Headroom-cur.Usage.Headroom < opts.StickyMargin {
				return chosen(cur, ReasonStayedPut, d.Considered)
			}
		}
	}

	reason := ReasonMoreHeadroom
	if len(eligible) == 1 {
		reason = ReasonOnlyOption
	}
	return chosen(best, reason, d.Considered)
}

func chosen(c Candidate, r Reason, considered []Considered) Decision {
	return Decision{
		Selected: c.Slot.Slot, Account: c.Account, Pool: c.Pool,
		Reason: r, Headroom: c.Usage.Headroom, Freshness: c.Usage.Freshness,
		Considered: considered,
	}
}

func consider(c Candidate, why Ineligible, collapsedInto int) Considered {
	return Considered{
		Slot: c.Slot.Slot, Pool: c.Pool, Eligible: why,
		Headroom: c.Usage.Headroom, Freshness: c.Usage.Freshness,
		CollapsedInto: collapsedInto,
	}
}

// unmeasuredCandidates returns the slots that are usable in every way
// except that cux has no quota reading for them, one per pool, in the
// deterministic order the caller already sorted them into.
//
// Anything that blocks for a reason of SAFETY -- held, disabled, no
// home, owned elsewhere, credential refused, or genuinely exhausted --
// is not here. Only "cux has not measured this" is.
func unmeasuredCandidates(sorted []Candidate) []Candidate {
	seen := map[string]bool{}
	var out []Candidate
	for _, c := range sorted {
		if c.Eligible() != ReasonQuotaUnknown {
			continue
		}
		key := c.Pool.Key()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}
