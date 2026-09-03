package codexselect

import (
	"errors"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/provider"
)

func active() codexstore.Custody {
	return codexstore.Custody{
		Captured: true, IdentityVerified: true,
		Origin: codexstore.OriginLoggedInSlot, Authority: codexstore.AuthorityCodexInSlot,
		VerifiedAt: time.Now(),
	}
}

func held() codexstore.Custody {
	return codexstore.Custody{
		Captured: true, IdentityVerified: true,
		Origin: codexstore.OriginCopiedNative, Authority: codexstore.AuthorityNativeHome,
		VerifiedAt: time.Now(),
	}
}

// cand builds a healthy candidate that a test then spoils.
func cand(slot int, accountID string, headroom float64) Candidate {
	ref := provider.AccountRef{Provider: provider.Codex, AccountID: accountID, WorkspaceID: "ws-1"}
	pool, _ := provider.PoolOf(ref)
	return Candidate{
		Slot:    codexstore.Slot{Slot: slot, AccountID: accountID, WorkspaceID: "ws-1", Custody: active()},
		Account: ref, Pool: pool,
		Usage: Usage{
			Pool: pool, Headroom: headroom,
			Freshness: FreshnessRead, PolledAt: time.Now(),
		},
		HomePresent: true, Owned: true,
	}
}

// Two slots for ONE account are one allowance, not two.
//
// The Phase 11A measurement in selector form: a selector that counted
// them separately would report more capacity than exists and would
// "switch" from an exhausted account to itself.
func TestTwoSlotsForOneAccountAreOneAllowance(t *testing.T) {
	a := cand(1, "user-same", 40)
	b := cand(2, "user-same", 40) // same account, second grant

	d := Select([]Candidate{a, b}, Options{})
	if d.Selected == 0 {
		t.Fatalf("nothing selected: %v", d.Err)
	}
	// One of them, and the other recorded as collapsed rather than
	// silently dropped -- a reader must be able to see why their second
	// slot was not a second option.
	var collapsed int
	for _, c := range d.Considered {
		if c.CollapsedInto != 0 {
			collapsed++
			if c.CollapsedInto != d.Selected {
				t.Errorf("slot %d collapsed into %d, but %d was selected", c.Slot, c.CollapsedInto, d.Selected)
			}
		}
	}
	if collapsed != 1 {
		t.Errorf("%d candidates were collapsed, want 1", collapsed)
	}

	// And an EXHAUSTED account does not become eligible by having a
	// second credential.
	ea := cand(1, "user-empty", 0)
	eb := cand(2, "user-empty", 0)
	d2 := Select([]Candidate{ea, eb}, Options{})
	if d2.Selected != 0 {
		t.Errorf("an exhausted account was selected via its second grant: slot %d", d2.Selected)
	}
	var none *ErrNoneEligible
	if !errors.As(d2.Err, &none) {
		t.Errorf("err = %v, want ErrNoneEligible", d2.Err)
	}
}

// Unknown or stale usage never outranks a fresh healthy slot.
//
// The inverse is the trap: "I could not measure it" reading as "plenty
// of room" is how a selector sends work to an exhausted account.
func TestUnknownUsageNeverOutranksAFreshReading(t *testing.T) {
	good := cand(1, "user-a", 10) // fresh, nearly out
	unknown := cand(2, "user-b", 0)
	unknown.Usage.Freshness = FreshnessUnknown
	stale := cand(3, "user-c", 0)
	stale.Usage.Freshness = FreshnessStale

	d := Select([]Candidate{unknown, stale, good}, Options{})
	if d.Selected != 1 {
		t.Fatalf("selected slot %d, want the fresh one (1). reason=%s err=%v", d.Selected, d.Reason, d.Err)
	}
	// The unmeasurable ones are reported as such rather than as empty.
	for _, c := range d.Considered {
		if c.Slot == 2 && c.Eligible != ReasonQuotaUnknown {
			t.Errorf("unknown usage reported as %q", c.Eligible)
		}
		if c.Slot == 3 && c.Eligible != ReasonQuotaUnknown {
			t.Errorf("stale usage reported as %q", c.Eligible)
		}
	}
	// A stale reading with a HIGH headroom is still not actionable.
	rich := cand(4, "user-d", 99)
	rich.Usage.Freshness = FreshnessStale
	d2 := Select([]Candidate{rich, good}, Options{})
	if d2.Selected != 1 {
		t.Errorf("a stale 99%% reading beat a fresh 10%% one: slot %d", d2.Selected)
	}
}

// When everything is unknown, nothing is selected.
//
// Not "pick one and hope": §9 says a policy is required, and the
// honest default is to refuse and say so.
// When nothing is measurable, cux chooses anyway -- deterministically,
// and saying that quota was not consulted.
//
// This test used to require the opposite: no reading anywhere meant no
// selection. That was defensible as a ranking rule and wrong as a
// product rule. A fresh install has polled no usage, so `cux codex run`
// without --slot refused every time while `--slot 1` ran perfectly. An
// unknown reading must never OUTRANK a known one; when there are no
// known ones there is nothing to outrank.
func TestWhenEverythingIsUnknownAChoiceIsStillMadeAndLabelled(t *testing.T) {
	a := cand(1, "user-a", 0)
	a.Usage.Freshness = FreshnessUnknown
	b := cand(2, "user-b", 0)
	b.Usage.Freshness = FreshnessUnknown

	d := Select([]Candidate{a, b}, Options{})
	if d.Selected == 0 {
		t.Fatalf("nothing was chosen (%v); both slots are usable, merely unmeasured", d.Err)
	}
	if d.Reason != ReasonQuotaNotConsulted {
		t.Errorf("reason = %q, want %q", d.Reason, ReasonQuotaNotConsulted)
	}
	// Deterministic: the lowest slot, every time.
	if d.Selected != 1 {
		t.Errorf("selected %d; the choice must be deterministic (lowest slot)", d.Selected)
	}
	again := Select([]Candidate{b, a}, Options{})
	if again.Selected != d.Selected {
		t.Errorf("order changed the answer: %d then %d", d.Selected, again.Selected)
	}
}

// A held slot is never selected, however much headroom it reports.
func TestAHeldSlotIsNeverSelected(t *testing.T) {
	h := cand(1, "user-a", 100)
	h.Slot.Custody = held()
	ok := cand(2, "user-b", 5)

	d := Select([]Candidate{h, ok}, Options{})
	if d.Selected != 2 {
		t.Fatalf("selected slot %d; a held slot must never run authenticated work", d.Selected)
	}
	for _, c := range d.Considered {
		if c.Slot == 1 && c.Eligible != ReasonNotActive {
			t.Errorf("the held slot was reported as %q", c.Eligible)
		}
	}
}

// Broken, unowned and homeless slots are excluded with a reason.
func TestUnusableSlotsAreExcludedWithAReason(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*Candidate)
		want  Ineligible
	}{
		{"auth refused", func(c *Candidate) { c.Usage.AuthRejected = true }, ReasonAuthBroken},
		{"home gone", func(c *Candidate) { c.HomePresent = false }, ReasonNoHome},
		{"owned elsewhere", func(c *Candidate) { c.Owned = false }, ReasonNotOwned},
		{"disabled", func(c *Candidate) { c.Disabled = true }, ReasonDisabled},
		{"no identity", func(c *Candidate) {
			c.Account = provider.AccountRef{Provider: provider.Codex, Email: "x@y.test"}
		}, ReasonNoIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := cand(1, "user-a", 100)
			tc.spoil(&bad)
			good := cand(2, "user-b", 1)

			d := Select([]Candidate{bad, good}, Options{})
			if d.Selected != 2 {
				t.Fatalf("selected slot %d, want 2", d.Selected)
			}
			for _, c := range d.Considered {
				if c.Slot == 1 && c.Eligible != tc.want {
					t.Errorf("reported %q, want %q", c.Eligible, tc.want)
				}
			}
		})
	}
}

// An explicit slot wins, and is never silently replaced.
//
// §33: a user who asked for N and got M has been lied to about which
// account paid.
func TestAnExplicitSlotIsNeverSilentlyReplaced(t *testing.T) {
	small := cand(1, "user-a", 5)
	big := cand(2, "user-b", 95)

	d := Select([]Candidate{small, big}, Options{Explicit: 1})
	if d.Selected != 1 {
		t.Fatalf("explicit slot 1 became %d", d.Selected)
	}
	if d.Reason != ReasonExplicit {
		t.Errorf("reason = %q", d.Reason)
	}

	// An explicit slot that is UNUSABLE fails loudly rather than
	// running somewhere else.
	broken := cand(1, "user-a", 5)
	broken.Slot.Custody = held()
	d2 := Select([]Candidate{broken, big}, Options{Explicit: 1})
	if d2.Selected != 0 {
		t.Fatalf("an unusable explicit slot ran on slot %d instead", d2.Selected)
	}
	if d2.Err == nil {
		t.Error("no error explaining the refusal")
	}
	// An explicit slot that does not exist, likewise.
	d3 := Select([]Candidate{small, big}, Options{Explicit: 9})
	if d3.Selected != 0 || d3.Err == nil {
		t.Errorf("a nonexistent explicit slot selected %d (err %v)", d3.Selected, d3.Err)
	}
}

// Stickiness stops thrashing between near-equal accounts.
func TestStickinessStopsThrashing(t *testing.T) {
	a := cand(1, "user-a", 74)
	b := cand(2, "user-b", 75)

	// One point of difference does not move.
	d := Select([]Candidate{a, b}, Options{Current: 1})
	if d.Selected != 1 {
		t.Fatalf("moved to slot %d over one point of headroom", d.Selected)
	}
	if d.Reason != ReasonStayedPut {
		t.Errorf("reason = %q", d.Reason)
	}

	// A material difference does move.
	rich := cand(2, "user-b", 95)
	d2 := Select([]Candidate{a, rich}, Options{Current: 1})
	if d2.Selected != 2 {
		t.Fatalf("stayed on slot 1 with 21 points less headroom")
	}
	if d2.Reason != ReasonMoreHeadroom {
		t.Errorf("reason = %q", d2.Reason)
	}

	// And an exhausted current slot is left even without the margin.
	empty := cand(1, "user-a", 0)
	d3 := Select([]Candidate{empty, cand(2, "user-b", 3)}, Options{Current: 1})
	if d3.Selected != 2 {
		t.Errorf("stayed on an exhausted slot: %d", d3.Selected)
	}
}

// Stickiness applies to the POOL, so two slots of one account never
// thrash against each other.
func TestStickinessAppliesToThePoolNotTheSlot(t *testing.T) {
	a := cand(1, "user-same", 50)
	b := cand(2, "user-same", 50)
	d := Select([]Candidate{a, b}, Options{Current: 1})
	if d.Selected != 1 || d.Reason != ReasonStayedPut {
		t.Errorf("moved between two credentials of one account: slot %d (%s)", d.Selected, d.Reason)
	}
}

// The same candidates in any order give the same answer.
//
// A selector that could return either of two slots is one whose bugs
// are unreproducible.
func TestSelectionIsDeterministic(t *testing.T) {
	a := cand(1, "user-a", 50)
	b := cand(2, "user-b", 50) // exact tie
	c := cand(3, "user-c", 50)

	first := Select([]Candidate{a, b, c}, Options{})
	for _, order := range [][]Candidate{{c, b, a}, {b, a, c}, {c, a, b}} {
		got := Select(order, Options{})
		if got.Selected != first.Selected {
			t.Fatalf("order changed the answer: %d vs %d", got.Selected, first.Selected)
		}
	}
}

// The decision carries no secret.
func TestADecisionCarriesNoSecret(t *testing.T) {
	c := cand(1, "user-a", 50)
	c.Account.Email = "person@example.test"
	d := Select([]Candidate{c}, Options{})
	rendered := d.Pool.Key() + string(d.Reason) + d.Pool.String()
	if contains(rendered, "example.test") {
		t.Errorf("the decision's pool identity is built from an email: %s", rendered)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// An idle slot's expired access token is not a broken credential.
//
// Phase 11's finding, in selector form. cux polls usage with the
// slot's short-lived ACCESS token; Codex refreshes it only when Codex
// runs; so an active slot nobody has used lately has an expired one
// while its refresh token is perfectly good.
//
// Calling that auth-broken excludes a healthy account for being idle,
// and the exclusion sustains itself: excluded means never selected,
// never selected means never run, never run means never refreshed.
func TestAnIdleSlotsExpiredAccessTokenIsNotABrokenCredential(t *testing.T) {
	idle := cand(1, "user-a", 0)
	idle.Usage.Freshness = FreshnessUnknown
	idle.Usage.AuthRejected = true
	idle.Usage.StaleAccessToken = true

	if got := idle.Eligible(); got != ReasonQuotaUnknown {
		t.Errorf("an idle slot reads as %q, want quota-unknown", got)
	}

	// A refusal cux CANNOT explain that way is still auth-broken: the
	// pair is what makes either meaningful.
	broken := cand(2, "user-b", 0)
	broken.Usage.Freshness = FreshnessUnknown
	broken.Usage.AuthRejected = true
	if got := broken.Eligible(); got != ReasonAuthBroken {
		t.Errorf("an unexplained refusal reads as %q, want auth-broken", got)
	}
}

// And an idle slot is chosen when nothing better is known.
//
// The consequence that matters: a slot excluded for ever can never
// become measurable again, because running it is what refreshes the
// token.
func TestAnIdleSlotIsStillReachableWhenNothingBetterIsKnown(t *testing.T) {
	idle := cand(1, "user-a", 0)
	idle.Usage.Freshness = FreshnessUnknown
	idle.Usage.AuthRejected = true
	idle.Usage.StaleAccessToken = true

	// Alone and unmeasurable, it IS now selected, and labelled as chosen
	// without a quota reading.
	//
	// This assertion was inverted at V1 closure. Eligibility already
	// classified a rejected-but-stale token as merely unmeasurable --
	// "not known bad, only unmeasurable", and explicitly "a candidate for
	// a selector that has nothing better" -- but the selector never was
	// that selector, so `cux codex run` refused on a fresh install where
	// no usage had been polled. The eligibility comment described a
	// behaviour the selector did not have.
	d := Select([]Candidate{idle}, Options{})
	if d.Selected != 1 {
		t.Errorf("an unmeasurable but usable slot was refused: %v", d.Err)
	}
	if d.Reason != ReasonQuotaNotConsulted {
		t.Errorf("reason = %q, want %q", d.Reason, ReasonQuotaNotConsulted)
	}
	// But EXPLICITLY named, it runs: the user asked, the credential is
	// not known bad, and running it is what makes it measurable again.
	d2 := Select([]Candidate{idle}, Options{Explicit: 1})
	if d2.Selected != 1 {
		t.Fatalf("an explicitly named idle slot was refused: %v", d2.Err)
	}
}

// An explicit slot is still refused for safety, not for ignorance.
//
// The pair to the test above: the narrower bar must not become no bar.
func TestExplicitChoiceIsStillRefusedForSafety(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*Candidate)
	}{
		{"held", func(c *Candidate) { c.Slot.Custody = held() }},
		{"home gone", func(c *Candidate) { c.HomePresent = false }},
		{"owned elsewhere", func(c *Candidate) { c.Owned = false }},
		{"credential known bad", func(c *Candidate) { c.Usage.AuthRejected = true }},
		{"exhausted", func(c *Candidate) { c.Usage.Headroom = 0 }},
		{"disabled", func(c *Candidate) { c.Disabled = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := cand(1, "user-a", 50)
			tc.spoil(&c)
			d := Select([]Candidate{c}, Options{Explicit: 1})
			if d.Selected != 0 {
				t.Errorf("an explicit %s slot was accepted", tc.name)
			}
			if d.Err == nil {
				t.Error("no reason given")
			}
		})
	}
}

// Unknown quota is not exhausted quota.
//
// Ranking needs a reading, so an unmeasured slot cannot join the
// comparison -- and an unknown reading must never outrank a known one.
// But when NOTHING is known there is no comparison to protect, and
// refusing leaves a working slot unused.
//
// The product reproduction: on a fresh install no usage has been polled,
// so `cux codex run` without --slot refused every time with "no eligible
// Codex slot among 1 considered / quota-unknown", while `--slot 1` ran
// perfectly.
func TestUnknownQuotaIsNotExhaustedQuota(t *testing.T) {
	c := cand(1, "acct-1", 0)
	c.Usage.Freshness = FreshnessUnknown

	d := Select([]Candidate{c}, Options{})
	if d.Selected != 1 {
		t.Fatalf("selected %d (%v); an unmeasured but usable slot must be chosen "+
			"rather than refused", d.Selected, d.Err)
	}
	if d.Reason != ReasonQuotaNotConsulted {
		t.Errorf("reason = %q, want %q — the user must be told the choice was not "+
			"informed by quota", d.Reason, ReasonQuotaNotConsulted)
	}
}

// A known reading still wins. The fallback applies only when there is
// nothing to compare against.
func TestAMeasuredSlotBeatsAnUnmeasuredOne(t *testing.T) {
	un := cand(1, "acct-1", 0)
	un.Usage.Freshness = FreshnessUnknown
	known := cand(2, "acct-2", 40)

	d := Select([]Candidate{un, known}, Options{})
	if d.Selected != 2 {
		t.Fatalf("selected %d; the measured slot must win", d.Selected)
	}
	if d.Reason == ReasonQuotaNotConsulted {
		t.Error("reported quota-not-consulted while a reading existed")
	}
}

// Safety reasons still refuse. Only "cux has not measured this" falls
// through.
func TestTheFallbackDoesNotRescueAnUnsafeSlot(t *testing.T) {
	c := cand(1, "acct-1", 0)
	c.Usage.Freshness = FreshnessUnknown
	c.Slot.Custody = held() // held, not active: a safety reason

	if d := Select([]Candidate{c}, Options{}); d.Selected != 0 {
		t.Fatalf("selected held slot %d; only an unmeasured slot may fall through", d.Selected)
	}
}

// A credential cux knows was refused is NOT merely unmeasurable, and the
// fallback must not rescue it.
//
// The distinction is the one eligibility already draws: a token refused
// after nothing refreshed it is unmeasurable; a token refused while
// fresh is broken. Only the first may fall through.
func TestTheFallbackDoesNotRescueABrokenCredential(t *testing.T) {
	broken := cand(1, "user-a", 0)
	broken.Usage.Freshness = FreshnessUnknown
	broken.Usage.AuthRejected = true
	broken.Usage.StaleAccessToken = false // refused while fresh: known bad

	if got := broken.Eligible(); got != ReasonAuthBroken {
		t.Fatalf("eligibility = %q, want %q", got, ReasonAuthBroken)
	}
	if d := Select([]Candidate{broken}, Options{}); d.Selected != 0 {
		t.Fatalf("a slot with a refused credential was auto-selected: %d", d.Selected)
	}
}
