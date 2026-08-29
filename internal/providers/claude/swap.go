package claude

import (
	"fmt"

	"github.com/yatishgoel/cux/internal/claudecfg"
	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// Swapper writes Claude Code's live login.
//
// It owns the two surfaces a Claude swap touches — the credential store
// and the oauthAccount block in ~/.claude.json — and nothing else. It
// does not decide whether a write took effect (that is the verifier's),
// does not move cux's record of which account is live, and does not take
// a lock: the transaction holds cux's global lock across everything here
// and passes the state it already loaded.
type Swapper struct{}

// NewSwapper returns the Claude credential swapper.
func NewSwapper() *Swapper { return &Swapper{} }

// Provider is who this swapper writes for. The transaction asserts it
// against the target's own provider before writing anything.
func (s *Swapper) Provider() provider.ID { return provider.Claude }

// Attempt is the credential half of a swap, moved verbatim from the
// transaction in #65.
//
// The order is the contract, not a preference: target backups are read
// and validated BEFORE any live state is touched, so a missing or
// corrupt backup aborts without disturbing the running login; the
// outgoing account's backups are refreshed BEFORE the live write, so a
// token that rotated since the last add is not lost; and credentials go
// before identity, so a half-write leaves the identity file naming the
// account whose credentials are still live rather than the reverse.
func (s *Swapper) Attempt(state *store.State, target store.Account) (
	current store.Account,
	wrote string,
	touched bool,
	undo func() bool,
	err error,
) {
	noop := func() bool { return false }

	// Stage: read target backups before touching anything live.
	targetCreds, err := creds.ReadBackup(provider.Claude, target.Slot, target.Email)
	if err != nil {
		return current, "", false, noop, fmt.Errorf("target credentials missing: %w", err)
	}
	// A slot captured while cux was reading the wrong keychain item holds a
	// blob with no account token (issue #42). Writing it live would sign the
	// user out, and creds.WriteLive now refuses to — but refusing at the
	// bottom of the stack only produces a confusing message, so say what is
	// wrong with the slot and how to repair it while we still know which one
	// it is.
	if _, tokErr := creds.ExtractAccessToken(targetCreds); tokErr != nil {
		return current, "", false, noop, fmt.Errorf(
			"slot %d (%s) has no usable stored login: its saved credentials carry no account token, "+
				"so switching to it would sign you out — run `claude login` as %s, then `cux add` to recapture the slot",
			target.Slot, target.Email, target.Email)
	}
	targetOAuth, err := store.ReadOAuthBlockBackup(target.Slot, target.Email)
	if err != nil {
		return current, "", false, noop, fmt.Errorf("target oauthAccount missing: %w", err)
	}

	// Refresh-backup of current live state. We always do this — the
	// access token may have rotated since the last add, and we don't
	// want to overwrite a fresher copy with a stale one.
	currentLive, liveErr := creds.ReadLive()
	currentRaw, currentParsed, cfgErr := claudecfg.ReadOAuthBlock()
	if liveErr == nil && cfgErr == nil {
		if slot := state.FindByIdentity(currentParsed.EmailAddress, currentParsed.OrganizationUUID); slot != 0 {
			current = state.Accounts[slot]
			// This refresh trusts the same identity/token pairing AddCurrent
			// now verifies, and a mismatched pair here would overwrite a
			// good backup with another account's token (slotSharingToken).
			// Skipping the refresh only forgoes a token rotation; clobbering
			// the slot would corrupt it, so prefer the stale copy and let
			// the switch proceed.
			if bad, _ := slotSharingToken(state, slot, currentLive); bad == 0 {
				if err := creds.WriteBackup(provider.Claude, slot, current.Email, currentLive); err != nil {
					return current, "", false, noop, fmt.Errorf("backing up current creds: %w", err)
				}
				if err := store.WriteOAuthBlockBackup(slot, current.Email, currentRaw); err != nil {
					return current, "", false, noop, fmt.Errorf("backing up current oauth: %w", err)
				}
			}
		}
		// If the live account isn't managed, we silently proceed — we
		// just won't have a backup for it. Better than failing to switch.
	}

	// Snapshot live state so we can restore on failure mid-write.
	rollbackCreds := currentLive
	rollbackOAuth := currentRaw
	// Whole, or false. Claude has two surfaces and both must come back:
	// restoring one and not the other leaves the identity file naming
	// one account while the credential store holds another, which
	// manufactures the very divergence the verifier's third check exists
	// to detect. Evaluated left to right so credentials are attempted
	// first, as they were written first.
	undo = func() bool {
		credsRestored := rollbackCreds != "" && creds.WriteLive(rollbackCreds) == nil
		oauthRestored := len(rollbackOAuth) > 0 && claudecfg.WriteOAuthBlock(rollbackOAuth) == nil
		return credsRestored && oauthRestored
	}

	if err := creds.WriteLive(targetCreds); err != nil {
		return current, targetCreds, true, undo, fmt.Errorf("writing live credentials: %w", err)
	}
	if err := claudecfg.WriteOAuthBlock(targetOAuth); err != nil {
		// Best-effort rollback of the credential write.
		undo()
		return current, targetCreds, true, undo, fmt.Errorf("writing oauthAccount: %w", err)
	}
	return current, targetCreds, true, undo, nil
}

// slotSharingToken reports the slot already holding this token, if any.
//
// skipSlot is the slot the caller is about to write, excluded because
// re-running `cux add` for an account already managed is the normal way
// to refresh its token and would otherwise match itself.
//
// switcher has the same five lines for `cux add`, whose credential half
// has not moved behind the seam. What is actually shared is
// creds.SlotHoldingToken, which both call; what is repeated is turning a
// State into the slot list it takes.
func slotSharingToken(state *store.State, skipSlot int, blob string) (int, string) {
	// Slot order, not map order, so the reported collision is deterministic
	// when more than one slot has been corrupted.
	slots := make([]creds.SlotRef, 0, len(state.Accounts))
	for _, slot := range state.SortedSlots() {
		slots = append(slots, creds.SlotRef{Slot: slot, Email: state.Accounts[slot].Email})
	}
	if ref, ok := creds.SlotHoldingToken(provider.Claude, slots, skipSlot, blob); ok {
		return ref.Slot, ref.Email
	}
	return 0, ""
}
