package switcher

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// Characterization tests for the SwitchTo transaction.
//
// This is the most important file in the Phase 1 suite. Phase 3 will add
// a verified-application contract (Swap reporting whether it actually
// took effect). These tests establish what "the swap succeeded" means
// TODAY, so that change is provably an addition rather than a silent
// redefinition.
//
// The headline observation, asserted in SWITCH-001: success today means
// "both files were written". Nothing re-reads them, and nothing asks the
// agent whether it adopted them.

// seedPool registers n accounts with usable backups and returns the state.
func seedPool(t *testing.T) *store.State {
	t.Helper()

	// Slot 1 is live and gets captured by AddCurrent.
	setLive(t, "alice@example.com", "u-alice", "tok-alice")
	if _, _, err := AddCurrent(1, "", true, false); err != nil {
		t.Fatalf("AddCurrent slot 1: %v", err)
	}

	// Slot 2 is captured by making it live, then restoring slot 1.
	setLive(t, "bob@example.com", "u-bob", "tok-bob")
	if _, _, err := AddCurrent(2, "", true, false); err != nil {
		t.Fatalf("AddCurrent slot 2: %v", err)
	}
	setLive(t, "alice@example.com", "u-alice", "tok-alice")

	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func liveEmail(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(paths.ClaudeConfig())
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		OAuth struct {
			EmailAddress string `json:"emailAddress"`
		} `json:"oauthAccount"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.OAuth.EmailAddress
}

func liveToken(t *testing.T) string {
	t.Helper()
	blob, err := creds.ReadLive()
	if err != nil {
		t.Fatal(err)
	}
	tok, err := creds.ExtractAccessToken(blob)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// SWITCH-001: the happy path, and what "success" now means.
//
// Both live surfaces are rewritten, the provider's verifier confirms they
// name the target seat, and only THEN does state.ActiveSlot move.
//
// Evolved from
// `TestSwitchToWritesBothSurfacesAndReportsSuccessWithoutVerifying`, which
// pinned the old contract: success meant only that the writes returned no
// error, with no read-back and no evidence the agent adopted anything.
func TestSwitchToVerifiesApplicationBeforeReportingSuccess(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := SwitchTo("2")
	if err != nil {
		t.Fatalf("SwitchTo(\"2\") returned %v", err)
	}
	if !res.Applied() {
		t.Fatalf("outcome = %v (%s), want applied", res.Outcome, res.Detail)
	}
	if res.Verification != VerifyPersisted {
		t.Errorf("verification = %v, want %v", res.Verification, VerifyPersisted)
	}
	from, to := res.From, res.To
	if from.Email != "alice@example.com" {
		t.Errorf("from.Email = %q, want alice@example.com", from.Email)
	}
	if to.Email != "bob@example.com" {
		t.Errorf("to.Email = %q, want bob@example.com", to.Email)
	}

	// Live credential store rewritten.
	if got := liveToken(t); got != "tok-bob" {
		t.Errorf("live token = %q, want tok-bob", got)
	}
	// Identity file rewritten.
	if got := liveEmail(t); got != "bob@example.com" {
		t.Errorf("live oauthAccount email = %q, want bob@example.com", got)
	}
	// State moved.
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveSlot != 2 {
		t.Errorf("ActiveSlot = %d, want 2", st.ActiveSlot)
	}
	if st.Accounts[2].LastUsed.IsZero() {
		t.Error("LastUsed not stamped on the target account")
	}

	// What is still NOT proven, and is recorded rather than implied: no
	// probe exists for which account a RUNNING claude process is using.
	// VerifyPersisted is the ceiling, and res.Verification says so.
	if res.Verification >= VerifyAdopted {
		t.Error("claimed adoption evidence Claude cannot produce")
	}
}

// SWITCH-002: the ordering that makes rollback possible — target backups
// are read and validated BEFORE any live write happens. A target whose
// stored login carries no account token is refused with a slot-specific
// message, and the live surfaces are untouched.
func TestSwitchToRefusesTokenlessTargetBeforeTouchingLiveState(t *testing.T) {
	isolate(t)
	seedPool(t)

	// Corrupt slot 2's backup into a tokenless blob (the issue #42 shape).
	if err := creds.WriteBackup(provider.Claude, 2, "bob@example.com", `{"mcpOAuth":{"some":"thing"}}`); err == nil {
		t.Fatal("WriteBackup accepted a tokenless blob; the guard moved")
	}
	// WriteBackup refuses it, so write the file underneath the API to
	// reproduce a slot captured by an older, buggy cux.
	if err := os.WriteFile(
		paths.AccountDir(2, "bob@example.com")+"/credentials.json",
		[]byte(`{"mcpOAuth":{"some":"thing"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	beforeToken := liveToken(t)
	beforeEmail := liveEmail(t)

	_, err := SwitchTo("2")
	if err == nil {
		t.Fatal("SwitchTo onto a tokenless slot succeeded; the guard is gone")
	}
	if !strings.Contains(err.Error(), "no usable stored login") {
		t.Errorf("error = %v, want it to name the unusable slot", err)
	}

	if got := liveToken(t); got != beforeToken {
		t.Errorf("live token changed to %q despite refusal", got)
	}
	if got := liveEmail(t); got != beforeEmail {
		t.Errorf("live identity changed to %q despite refusal", got)
	}
}

// SWITCH-003: a target with no backup at all is refused, naming the
// missing credentials rather than failing deeper in the write.
func TestSwitchToRefusesTargetWithMissingBackup(t *testing.T) {
	isolate(t)
	seedPool(t)

	if err := creds.DeleteBackup(provider.Claude, 2, "bob@example.com"); err != nil {
		t.Fatal(err)
	}

	_, err := SwitchTo("2")
	if err == nil {
		t.Fatal("SwitchTo with a missing backup succeeded")
	}
	if !strings.Contains(err.Error(), "credentials") {
		t.Errorf("error = %v, want it to mention credentials", err)
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity changed to %q despite refusal", got)
	}
}

// SWITCH-004: an unresolvable identifier fails with ErrAccountMissing and
// changes nothing.
func TestSwitchToUnknownTargetIsAccountMissing(t *testing.T) {
	isolate(t)
	seedPool(t)

	_, err := SwitchTo("99")
	if !errors.Is(err, store.ErrAccountMissing) {
		t.Fatalf("SwitchTo(\"99\") error = %v, want ErrAccountMissing", err)
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity changed to %q", got)
	}
}

// SWITCH-005: switching to the ALREADY-ACTIVE slot is NOT refused at this
// layer — SwitchTo performs the full write cycle onto the same account
// and reports success.
//
// The "already on X, nothing to do" guard lives one level up, in
// wrapper.SlashSwitch. Pinned here so a future Swapper interface does not
// assume the no-op guard is in the transaction.
func TestSwitchToSameSlotIsANoOpWriteNotARefusal(t *testing.T) {
	isolate(t)
	seedPool(t)

	res, err := SwitchTo("1")
	if err != nil {
		t.Fatalf("SwitchTo onto the active slot returned %v, want nil", err)
	}
	if !res.Applied() {
		t.Fatalf("same-slot switch outcome = %v (%s), want applied", res.Outcome, res.Detail)
	}
	if !res.Noop {
		t.Error("same-slot switch should report Noop")
	}
	if res.From.Email != res.To.Email {
		t.Errorf("from %q != to %q for a same-slot switch", res.From.Email, res.To.Email)
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity = %q, want unchanged", got)
	}
}

// SWITCH-006: an empty pool is ErrEmptyState, distinct from a missing
// account.
func TestSwitchToEmptyPoolIsEmptyState(t *testing.T) {
	isolate(t)

	_, err := SwitchTo("1")
	if !errors.Is(err, store.ErrEmptyState) {
		t.Fatalf("SwitchTo on an empty pool error = %v, want ErrEmptyState", err)
	}
}

// SWITCH-007: the opportunistic refresh of the OUTGOING account's backup.
// A successful switch re-captures the live blob under the source slot, so
// a token that rotated since `cux add` is not lost.
func TestSwitchToRefreshesTheOutgoingAccountBackup(t *testing.T) {
	isolate(t)
	seedPool(t)

	// Simulate Claude Code having rotated alice's token in place.
	setLive(t, "alice@example.com", "u-alice", "tok-alice-rotated")

	if _, err := SwitchTo("2"); err != nil {
		t.Fatalf("SwitchTo: %v", err)
	}

	blob, err := creds.ReadBackup(provider.Claude, 1, "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := creds.ExtractAccessToken(blob)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "tok-alice-rotated" {
		t.Fatalf("slot 1 backup token = %q, want the rotated tok-alice-rotated", tok)
	}
}

// SWITCH-008: switching back and forth is stable — no state is lost
// across a round trip, and both slots keep usable backups.
func TestSwitchToRoundTripIsStable(t *testing.T) {
	isolate(t)
	seedPool(t)

	if _, err := SwitchTo("2"); err != nil {
		t.Fatalf("switch to 2: %v", err)
	}
	if _, err := SwitchTo("1"); err != nil {
		t.Fatalf("switch back to 1: %v", err)
	}

	if got := liveToken(t); got != "tok-alice" {
		t.Errorf("live token after round trip = %q, want tok-alice", got)
	}
	if got := liveEmail(t); got != "alice@example.com" {
		t.Errorf("live identity after round trip = %q", got)
	}

	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveSlot != 1 {
		t.Errorf("ActiveSlot = %d, want 1", st.ActiveSlot)
	}
	for _, slot := range []int{1, 2} {
		acct := st.Accounts[slot]
		state, err := creds.CheckBackup(provider.Claude, slot, acct.Email)
		if err != nil {
			t.Errorf("slot %d CheckBackup error: %v", slot, err)
			continue
		}
		if state != creds.BackupOK {
			t.Errorf("slot %d backup state = %v after round trip, want BackupOK", slot, state)
		}
	}
}
