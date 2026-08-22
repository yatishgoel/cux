package switcher

import (
	"errors"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/claudecfg"
	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// Tests for fail-closed verifier dispatch.
//
// SwapApplied is a claim about a runtime's auth-loading semantics. The
// Claude verifier makes that claim on evidence — both credential
// surfaces on disk name the target — that a runtime caching auth at
// construction would produce identically. So handing Claude's verifier to
// an unexamined provider does not merely risk a wrong answer; it
// guarantees a confident one.

// CAP-VERIFY-001: an unknown provider gets an error, never Claude's
// verifier.
//
// The single highest-value assertion in this slice.
func TestUnknownProviderCannotFallBackToClaudeVerifier(t *testing.T) {
	claude, err := VerifierFor(provider.Claude)
	if err != nil {
		t.Fatalf("Claude has no verifier: %v", err)
	}

	for _, id := range []provider.ID{
		provider.Unknown,
		provider.Codex,
		provider.ID("gemini"),
		provider.ID("CLAUDE"),
		provider.ID("claude "),
		provider.ID("claude|codex"),
	} {
		t.Run(string(id), func(t *testing.T) {
			v, err := VerifierFor(id)
			// Checked before the nil assertion, not after: the previous
			// version tested `v == claude` only once `v != nil` had
			// already failed the test, so the line the file called its
			// highest-value assertion could never be evaluated.
			if v == claude {
				t.Fatalf("VerifierFor(%q) fell back to Claude's verifier", id)
			}
			if err == nil {
				t.Fatalf("VerifierFor(%q) returned a verifier; an unregistered provider must be an error", id)
			}
			if v != nil {
				t.Fatalf("VerifierFor(%q) returned a non-nil verifier alongside its error", id)
			}
		})
	}
}

// CAP-VERIFY-002: the zero-value provider does not resolve to Claude.
//
// Called out separately from the loop above because the zero value is
// the one that arrives by accident — a struct literal that omits the
// field, a value read from data that had none — rather than by a typo.
func TestZeroProviderDoesNotResolveToClaude(t *testing.T) {
	var zero provider.ID
	if _, err := VerifierFor(zero); err == nil {
		t.Fatal("the zero-value provider resolved to a verifier")
	}
	if !strings.Contains(errText(VerifierFor(zero)), "no swap verifier") {
		t.Errorf("error = %q, want it to say no verifier exists", errText(VerifierFor(zero)))
	}
}

func errText(_ ApplicationVerifier, err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// CAP-VERIFY-003: Codex is refused with a reason, not merely as unknown.
//
// Codex is a provider cux knows about and has no swap semantics for, and
// the error should say so — a future implementer reading "unknown
// provider" for a provider named in the codebase would reasonably think
// registration was the missing piece, when the missing piece is that
// Codex cannot use Claude's answer at all.
func TestCodexIsRefusedWithAReason(t *testing.T) {
	_, err := VerifierFor(provider.Codex)
	if err == nil {
		t.Fatal("Codex resolved to a verifier")
	}
	if !strings.Contains(err.Error(), "caches credentials") {
		t.Errorf("error = %q, want it to explain why Claude's verifier cannot serve Codex", err)
	}
}

// CAP-VERIFY-004: a provider with no verifier cannot report Applied, and
// leaves the live login untouched.
//
// The transaction-level half. Selection happens before staging, so a
// refused provider must not have written anything, must not have moved
// ActiveSlot, and must not return a result any caller would narrate as
// a completed switch.
func TestProviderWithoutVerifierCannotReportApplied(t *testing.T) {
	isolate(t)
	seedPool(t)

	liveBefore, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	oauthBefore, _, err := claudecfg.ReadOAuthBlock()
	if err != nil {
		t.Fatal(err)
	}
	stateBefore, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}

	sentinel := errors.New("no verifier for this provider")
	refuse := func(store.Account) (ApplicationVerifier, error) { return nil, sentinel }

	res, err := switchToWith("2", refuse)
	if err == nil {
		t.Fatal("a switch with no usable verifier succeeded")
	}
	if !errors.Is(err, sentinel) {
		t.Errorf("error = %v, want the selector's error preserved", err)
	}
	if res.Applied() {
		t.Fatal("a switch with no usable verifier reported Applied")
	}
	if res.NeedsRestart() {
		t.Fatal("a switch with no usable verifier reported NeedsRestart")
	}
	if res.LiveStateChanged() {
		t.Fatal("a switch refused before staging reported that live state changed")
	}

	liveAfter, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	if liveAfter != liveBefore {
		t.Error("the live credential store was written despite no verifier being available")
	}
	oauthAfter, _, err := claudecfg.ReadOAuthBlock()
	if err != nil {
		t.Fatal(err)
	}
	if string(oauthAfter) != string(oauthBefore) {
		t.Error("the identity file was written despite no verifier being available")
	}
	stateAfter, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if stateAfter.ActiveSlot != stateBefore.ActiveSlot {
		t.Errorf("ActiveSlot moved to %d despite no verifier being available", stateAfter.ActiveSlot)
	}
}

// CAP-VERIFY-005: the production path selects by the target's provider.
//
// Without this, VerifierFor could be correct and unused — the failure
// mode the previous NOTE-comment warned about, one level up.
func TestProductionSelectorRoutesByTheTargetsProvider(t *testing.T) {
	a := store.Account{Slot: 1, Email: "a@x.test", UUID: "u1", OrgUUID: "o1"}
	if got := a.Ref().Provider; got != provider.Claude {
		t.Fatalf("a stored account resolved to provider %q", got)
	}

	v, err := verifierForAccount(a)
	if err != nil {
		t.Fatalf("the production selector refused a Claude account: %v", err)
	}
	if v == nil {
		t.Fatal("the production selector returned no verifier and no error")
	}

	// And it is Claude's, not some other one.
	if _, ok := v.(claudeVerifier); !ok {
		t.Errorf("the production selector returned %T, want claudeVerifier", v)
	}
}

// CAPVERIFY-006: a selector returning neither a verifier nor an error is
// refused before anything is written.
//
// The seam is a general func type, so fixedVerifier(nil) type-checks. A
// nil interface would not be noticed until VerifyApplied is called,
// which is after both credential surfaces have been written — the panic
// would leave live credentials naming the target while ActiveSlot still
// names the old account, manufacturing the identity divergence the
// verifier's third check exists to detect.
func TestNilVerifierIsRefusedBeforeAnyWrite(t *testing.T) {
	isolate(t)
	seedPool(t)

	liveBefore, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}

	res, err := switchToWith("2", fixedVerifier(nil))
	if err == nil {
		t.Fatal("a selector returning (nil, nil) produced a successful switch")
	}
	if res.Applied() || res.LiveStateChanged() {
		t.Fatalf("a refused switch reported outcome %v", res.Outcome)
	}
	liveAfter, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	if liveAfter != liveBefore {
		t.Error("credentials were written despite the selector returning no verifier")
	}
}

// CAPVERIFY-007: the production selector is coupled to Ref, not to a
// constant.
//
// The previous version asserted a.Ref().Provider == provider.Claude,
// which keeps passing after a half-done migration gives store.Account a
// provider field without wiring Ref. This asserts the coupling instead:
// whatever Ref answers is what dispatch is asked about, so if Ref ever
// returns a provider with no verifier, selection fails rather than
// silently using Claude's.
func TestSelectorAsksVerifierForWhateverRefAnswers(t *testing.T) {
	a := store.Account{Slot: 1, Email: "a@x.test", UUID: "u1", OrgUUID: "o1"}

	fromSelector, selErr := verifierForAccount(a)
	fromDispatch, dispErr := VerifierFor(a.Ref().Provider)

	if (selErr == nil) != (dispErr == nil) {
		t.Fatalf("selector and VerifierFor disagree: %v vs %v", selErr, dispErr)
	}
	if selErr != nil {
		return // both refused, consistently
	}
	if fromSelector != fromDispatch {
		t.Fatal("the selector returned a verifier VerifierFor would not have chosen for the same provider")
	}
}
