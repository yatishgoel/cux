package switcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/store"
)

// The verified-swap contract's failure matrix.
//
// The test that matters most is
// TestSwapDoesNotReportAppliedWhenRuntimeStillUsesOldAccount: it stands
// up a runtime that accepts every write and adopts none of them, which is
// exactly the shape of a runtime that caches auth at construction. If
// that test can be made to pass while the contract reports success, the
// contract has failed at its one job.

// ---------------------------------------------------------------------
// Test doubles
// ---------------------------------------------------------------------

// nonAdoptingVerifier models a runtime that accepts credential writes but
// keeps serving requests from the account it loaded at construction.
//
// Deliberately not named after any provider: the production contract is
// provider-neutral, and this double exists to demonstrate why the
// distinction between written and applied has to exist at all.
type nonAdoptingVerifier struct {
	stillUsing string // email the runtime is really serving
	calls      int
}

func (v *nonAdoptingVerifier) VerifyApplied(target store.Account, _ string) (SwapResult, error) {
	v.calls++
	return SwapResult{
		Outcome:      SwapWritten,
		Verification: VerifyUnverified,
		Detail:       "the runtime is still serving " + v.stillUsing,
	}, nil
}

// restartingVerifier models a runtime that will adopt the change, but
// only after the supervisor restarts it. Claude never produces this;
// the contract must be able to express it before such a runtime arrives.
type restartingVerifier struct{}

func (restartingVerifier) VerifyApplied(store.Account, string) (SwapResult, error) {
	return SwapResult{
		Outcome:      SwapNeedsRestart,
		Verification: VerifyPersisted,
		Detail:       "this runtime adopts credentials only at startup",
	}, nil
}

// brokenVerifier models the verification mechanism itself failing — a
// locked keychain, an unreadable file. Distinct from observing the wrong
// account.
type brokenVerifier struct{}

func (brokenVerifier) VerifyApplied(store.Account, string) (SwapResult, error) {
	return SwapResult{
			Outcome:      SwapWritten,
			Verification: VerifyUnverified,
			Detail:       "could not read live credentials to verify",
		},
		errors.New("keychain is locked")
}

// alwaysAppliesVerifier claims success on no evidence whatsoever — the
// naive disk-only implementer. The transaction must refuse it.
type alwaysAppliesVerifier struct{}

func (alwaysAppliesVerifier) VerifyApplied(store.Account, string) (SwapResult, error) {
	return SwapResult{Outcome: SwapApplied, Verification: VerifyUnverified}, nil
}

// forgetfulVerifier is a provider author who forgot a case and fell off
// the end of a function. Go does not warn about this.
type forgetfulVerifier struct{}

func (forgetfulVerifier) VerifyApplied(store.Account, string) (SwapResult, error) {
	return SwapResult{}, nil
}

// vouchingButBrokenVerifier vouches for the change while simultaneously
// reporting that its own mechanism could not run — logically incoherent,
// and something the transaction must not trust.
type vouchingButBrokenVerifier struct{}

func (vouchingButBrokenVerifier) VerifyApplied(store.Account, string) (SwapResult, error) {
	return SwapResult{Outcome: SwapApplied, Verification: VerifyPersisted},
		errors.New("keychain is locked")
}

// ---------------------------------------------------------------------
// The central regression test
// ---------------------------------------------------------------------

// SWAP-001: a runtime that accepts the writes but keeps using the old
// account must never be reported as applied.
//
// This is the regression test for the failure the whole contract exists
// to prevent: files written, cux says "switched", every subsequent
// request still served by the exhausted account, and nothing anywhere
// that ever contradicts the false success.
func TestSwapDoesNotReportAppliedWhenRuntimeStillUsesOldAccount(t *testing.T) {
	isolate(t)
	seedPool(t)

	before, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	activeBefore := before.ActiveSlot

	verifier := &nonAdoptingVerifier{stillUsing: "alice@example.com"}
	res, err := switchToWith("2", fixedVerifier(verifier))

	if verifier.calls != 1 {
		t.Fatalf("verifier called %d times, want exactly 1", verifier.calls)
	}
	if err == nil {
		t.Fatal("a switch the runtime did not adopt returned a nil error")
	}
	if res.Applied() {
		t.Fatal("a switch the runtime did not adopt reported Applied")
	}
	if !strings.Contains(res.Detail, "still serving") {
		t.Errorf("Detail = %q, want it to name what the runtime is really using", res.Detail)
	}

	// Live state must be back where it started, so the machine is not
	// left in a configuration nobody asked for.
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity = %q after a non-applied swap, want the original", got)
	}
	if got := liveToken(t); got != "tok-alice" {
		t.Errorf("live token = %q after a non-applied swap, want the original", got)
	}
	if res.Outcome != SwapFailed {
		t.Errorf("outcome = %v, want SwapFailed once live state is restored", res.Outcome)
	}

	// ActiveSlot must NOT have moved. It names the account cux has
	// evidence is serving requests, never merely the last one written.
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveSlot != activeBefore {
		t.Errorf("ActiveSlot = %d after a non-applied swap, want %d (unchanged)", st.ActiveSlot, activeBefore)
	}
}

// SWAP-002: a runtime that needs a restart is representable, and is not
// confused with either success or failure.
func TestSwapReportsNeedsRestartWithoutClaimingApplied(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(restartingVerifier{}))

	if res.Applied() {
		t.Fatal("a needs-restart result reported Applied")
	}
	if !res.NeedsRestart() {
		t.Fatalf("outcome = %v, want SwapNeedsRestart", res.Outcome)
	}
	// NOT an error: the write is correct and the caller's job is to
	// restart. Applied() stays the only predicate meaning "tell the user
	// their account changed", and it is false here.
	if err != nil {
		t.Errorf("a needs-restart result returned error %v; it is a legitimate outcome", err)
	}
	// The write must NOT be rolled back — the restart exists to pick it up.
	if got := liveEmail(t); got != "bob@example.com" {
		t.Errorf("live identity = %q; a needs-restart write must persist for the restart", got)
	}
	// Verification ran successfully even though the change is not in
	// effect — the two are independent axes.
	if res.Verification != VerifyPersisted {
		t.Errorf("verification = %v, want persisted", res.Verification)
	}
}

// SWAP-003: the verification MECHANISM failing is distinct from
// observing the wrong account. A locked keychain must not be reported as
// a swap that did not apply for the wrong reason — but it must still
// never be reported as applied.
func TestSwapDistinguishesVerifierFailureFromWrongAccount(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(brokenVerifier{}))

	if res.Applied() {
		t.Fatal("a switch whose verification could not run reported Applied")
	}
	if err == nil {
		t.Fatal("expected an error when verification could not run")
	}
	if !strings.Contains(err.Error(), "could not verify") {
		t.Errorf("error = %v, want it to say verification could not run", err)
	}
	if !strings.Contains(err.Error(), "keychain is locked") {
		t.Errorf("error = %v, want the underlying cause preserved", err)
	}
}

// SWAP-004: the happy path through the real Claude verifier.
func TestSwapAppliedThroughTheClaudeVerifier(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(claudeVerifierFor()))
	if err != nil {
		t.Fatalf("SwitchTo returned %v", err)
	}
	if !res.Applied() {
		t.Fatalf("outcome = %v (%s), want applied", res.Outcome, res.Detail)
	}
	if res.Verification != VerifyPersisted {
		t.Errorf("verification = %v, want persisted", res.Verification)
	}
	// seedPool's accounts carry no UUID/OrgUUID (the legacy shape), so the
	// seat comparison necessarily degrades to email — and that degradation
	// must be REPORTED, not silently passed off as a full seat match.
	if !strings.Contains(res.Detail, "email only") {
		t.Errorf("Detail = %q, want it to report the email-only degradation", res.Detail)
	}
	if got := liveEmail(t); got != "bob@example.com" {
		t.Errorf("live identity = %q, want bob@example.com", got)
	}
}

// SWAP-012: a full seat (email + org + account uuid) verifies cleanly,
// with no degradation reported. The counterpart to SWAP-004, which
// exercises the legacy shape.
func TestClaudeVerifierReportsNoDegradationForAFullSeat(t *testing.T) {
	isolate(t)

	writeLiveSeat(t, "alice@example.com", "u-alice", "org-A", "tok-x")
	target := store.Account{Slot: 1, Email: "alice@example.com", UUID: "u-alice", OrgUUID: "org-A"}

	// A single-slot pool so the cross-check has something to load.
	st := &store.State{ActiveSlot: 1, Sequence: []int{1}, Accounts: map[int]store.Account{1: target}}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	res, err := claudeVerifierFor().VerifyApplied(target, blobFor("tok-x"))
	if err != nil {
		t.Fatalf("verifier returned %v", err)
	}
	if !res.Applied() {
		t.Fatalf("outcome = %v (%s), want applied", res.Outcome, res.Detail)
	}
	if res.Detail != "" {
		t.Errorf("Detail = %q, want empty for a fully-specified seat", res.Detail)
	}
}

// SWAP-013: a verifier that forgets a case returns the zero SwapResult.
// The transaction must roll back and refuse rather than commit.
//
// This is the "naive provider author" scenario: Go will not warn them,
// and nothing outside the transaction catches it.
func TestForgetfulVerifierIsRefusedNotCommitted(t *testing.T) {
	isolate(t)
	seedPool(t)

	before, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}

	res, err := switchToWith("2", fixedVerifier(forgetfulVerifier{}))
	if err == nil {
		t.Fatal("a verifier returning the zero result was treated as success")
	}
	if res.Applied() {
		t.Fatal("the zero result committed")
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity = %q, want rolled back", got)
	}
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveSlot != before.ActiveSlot {
		t.Errorf("ActiveSlot moved to %d on a zero result", st.ActiveSlot)
	}
}

// SWAP-014: the contract floor. A verifier may choose WHICH evidence
// justifies applying; it may not claim application on NO evidence.
//
// The mirror of SWAP-013: this verifier is confident rather than
// forgetful, and must still be refused.
func TestVerifierClaimingAppliedWithNoEvidenceIsRefused(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(alwaysAppliesVerifier{}))
	if err == nil {
		t.Fatal("a verifier claiming Applied with VerifyUnverified was accepted")
	}
	if res.Applied() {
		t.Fatal("Applied on no evidence level was committed")
	}
	if !strings.Contains(res.Detail, "no evidence level") {
		t.Errorf("Detail = %q, want it to name the contract violation", res.Detail)
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity = %q, want rolled back", got)
	}
}

// SWAP-015: a verifier that vouches while reporting its own mechanism
// failed is a contract violation, not a provider decision.
func TestVerifierVouchingDespiteMechanismFailureIsRefused(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(vouchingButBrokenVerifier{}))
	if err == nil {
		t.Fatal("a verifier that vouched while erroring was accepted")
	}
	if res.Applied() {
		t.Fatal("committed despite the verifier reporting a mechanism failure")
	}
	if !strings.Contains(res.Detail, "mechanism failed") {
		t.Errorf("Detail = %q, want it to name the contract violation", res.Detail)
	}
}

// SWAP-005: the Claude verifier catches a live credential store that does
// not hold what was written — the partial-write / failed-rollback hole.
func TestClaudeVerifierCatchesDivergentCredentialStore(t *testing.T) {
	isolate(t)
	seedPool(t)

	// Identity file names bob, credential store holds alice's token.
	setLive(t, "bob@example.com", "u-bob", "tok-alice")

	target := store.Account{Slot: 2, Email: "bob@example.com", UUID: "u-bob"}
	// Verify against a blob we claim to have written for bob.
	res, err := claudeVerifierFor().VerifyApplied(target, blobFor("tok-bob"))
	if err != nil {
		t.Fatalf("verifier returned %v, want a clean non-applied result", err)
	}
	if res.Applied() {
		t.Fatal("verifier accepted a credential store holding a different account's token")
	}
	if !strings.Contains(res.Detail, "does not hold") && !strings.Contains(res.Detail, "belongs to slot") {
		t.Errorf("Detail = %q, want it to name the divergence", res.Detail)
	}
}

// SWAP-006: seat identity, not email. Two accounts sharing an email in
// different organizations must not verify against each other.
func TestClaudeVerifierUsesSeatIdentityNotEmail(t *testing.T) {
	isolate(t)

	// Live: same email, organization A.
	writeLiveSeat(t, "alice@example.com", "u-alice", "org-A", "tok-x")

	// Target: same email, organization B.
	target := store.Account{Slot: 2, Email: "alice@example.com", UUID: "u-alice", OrgUUID: "org-B"}

	res, err := claudeVerifierFor().VerifyApplied(target, blobFor("tok-x"))
	if err != nil {
		t.Fatalf("verifier returned %v", err)
	}
	if res.Applied() {
		t.Fatal("verifier matched two different seats because they share an email")
	}
	if !strings.Contains(res.Detail, "organization") {
		t.Errorf("Detail = %q, want it to name the organization mismatch", res.Detail)
	}
}

// SWAP-007: an unresolvable target fails before anything is written.
func TestSwapUnknownTargetFailsBeforeWriting(t *testing.T) {
	isolate(t)
	seedPool(t)

	before := liveEmail(t)
	res, err := switchToWith("99", fixedVerifier(&nonAdoptingVerifier{}))

	if !errors.Is(err, store.ErrAccountMissing) {
		t.Fatalf("error = %v, want ErrAccountMissing", err)
	}
	if res.Outcome != SwapFailed {
		t.Errorf("outcome = %v, want SwapFailed", res.Outcome)
	}
	if res.LiveStateChanged() {
		t.Error("LiveStateChanged() = true for a target that was never written")
	}
	if got := liveEmail(t); got != before {
		t.Errorf("live identity changed to %q", got)
	}
}

// SWAP-008: a tokenless target is refused before any live write, so the
// verifier is never even reached.
func TestSwapTokenlessTargetNeverReachesTheVerifier(t *testing.T) {
	isolate(t)
	seedPool(t)

	if err := os.WriteFile(
		filepath.Join(paths.AccountDir(2, "bob@example.com"), "credentials.json"),
		[]byte(`{"mcpOAuth":{"some":"thing"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	verifier := &nonAdoptingVerifier{}
	res, err := switchToWith("2", fixedVerifier(verifier))

	if err == nil {
		t.Fatal("a tokenless target was accepted")
	}
	if verifier.calls != 0 {
		t.Errorf("verifier was called %d times for a target that never got written", verifier.calls)
	}
	if res.LiveStateChanged() {
		t.Error("LiveStateChanged() = true although nothing was written")
	}
}

// SWAP-009: concurrent switches remain serialised. The verification step
// runs inside the same locked transaction, so two callers cannot
// interleave a write with the other's verification.
func TestConcurrentSwitchesRemainSerialised(t *testing.T) {
	isolate(t)
	seedPool(t)

	const n = 8
	done := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			target := "1"
			if i%2 == 0 {
				target = "2"
			}
			_, err := SwitchTo(target)
			done <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent switch failed: %v", err)
		}
	}

	// Whatever won, the live surfaces must agree with ActiveSlot.
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := st.Accounts[st.ActiveSlot].Email
	if got := liveEmail(t); got != want {
		t.Fatalf("ActiveSlot names %q but the live identity is %q — the transaction interleaved", want, got)
	}
}

// SWAP-010: the result exposes the accounts even on a failure, so a
// caller reporting an error can still name what it was trying to do.
func TestSwapResultCarriesAccountsOnFailure(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := switchToWith("2", fixedVerifier(&nonAdoptingVerifier{stillUsing: "alice@example.com"}))
	if err == nil {
		t.Fatal("expected an error")
	}
	if res.To.Email != "bob@example.com" {
		t.Errorf("res.To.Email = %q, want bob@example.com", res.To.Email)
	}
	if res.From.Email != "alice@example.com" {
		t.Errorf("res.From.Email = %q, want alice@example.com", res.From.Email)
	}
}

// SWAP-011: the enum's zero value is the safe one. A zero SwapResult must
// never read as a successful, verified switch.
func TestZeroSwapResultIsNotApplied(t *testing.T) {
	var zero SwapResult
	if zero.Applied() {
		t.Fatal("the zero SwapResult reports Applied")
	}
	if zero.NeedsRestart() {
		t.Fatal("the zero SwapResult reports NeedsRestart")
	}
	if zero.LiveStateChanged() {
		t.Fatal("the zero SwapResult reports live state changed")
	}
	if zero.Verification != VerifyUnverified {
		t.Fatal("the zero VerificationLevel is not Unverified")
	}
	if zero.Outcome != SwapFailed {
		t.Fatal("the zero SwapOutcome is not SwapFailed")
	}
}

// writeLiveSeat writes a live credential blob plus an oauthAccount block
// carrying a full seat identity (email + accountUuid + organizationUuid).
func writeLiveSeat(t *testing.T, email, uuid, orgUUID, token string) {
	t.Helper()
	if err := os.WriteFile(paths.ClaudeCredentials(), []byte(blobFor(token)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := `{"oauthAccount":{"emailAddress":"` + email +
		`","accountUuid":"` + uuid +
		`","organizationUuid":"` + orgUUID + `"}}`
	if err := os.WriteFile(paths.ClaudeConfig(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}
