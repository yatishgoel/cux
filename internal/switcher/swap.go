package switcher

import (
	"errors"
	"fmt"

	"github.com/yatishgoel/cux/internal/claudecfg"
	"github.com/yatishgoel/cux/internal/creds"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
)

// The verified-swap contract.
//
// Writing credentials to disk is not the same as an agent adopting them.
// Before this contract existed, SwitchTo returned nil once both writes
// landed, and every caller read that as "the target account is now
// serving requests". Nothing re-read what was written and nothing asked
// the agent which account it was using.
//
// That is survivable for Claude Code, which is believed to re-read
// credentials before each API request. It is false for a runtime that
// caches auth at construction, where the same writes would leave every
// subsequent request on the old account while cux reported success.
//
// The vocabulary below is deliberately not interchangeable:
//
//	Requested  a caller asked cux to activate another account
//	Staged     credential and identity data prepared, nothing live touched
//	Written    the desired persistent state was written successfully
//	Applied    cux has provider-specific evidence that the intended
//	           account will serve subsequent requests
//	Verified   the verification mechanism itself ran successfully
//
// Written is not Applied. The whole point of this file is that only a
// provider's own verifier may make that leap, on evidence it understands.

// VerificationLevel records how strongly an account change was confirmed.
// Each level strictly implies the ones below it.
type VerificationLevel int

const (
	// VerifyUnverified — the writes returned no error and nothing was read
	// back. This was cux's entire contract before Phase 3.
	VerifyUnverified VerificationLevel = iota

	// VerifyPersisted — cux re-read both live surfaces and they name the
	// target seat, the live token matches what was written, and no other
	// managed slot holds that token.
	VerifyPersisted

	// VerifyResolvedByProvider — the provider's own credential resolver,
	// run fresh, reports the target seat. Stronger than VerifyPersisted
	// because it does not depend on cux's own selection heuristics
	// matching the provider's.
	VerifyResolvedByProvider

	// VerifyAdopted — the already-running agent process is observably
	// using the target account.
	//
	// Not reachable for Claude Code. Investigation across hook payloads,
	// the statusLine payload, transcript lines, the session files, and the
	// process environment found no account-identity probe of a running
	// process. Recorded here because a future runtime may expose one, and
	// because naming the level cux cannot reach is more honest than
	// pretending the ladder ends lower.
	VerifyAdopted
)

func (v VerificationLevel) String() string {
	switch v {
	case VerifyPersisted:
		return "persisted"
	case VerifyResolvedByProvider:
		return "resolved-by-provider"
	case VerifyAdopted:
		return "adopted"
	default:
		return "unverified"
	}
}

// SwapOutcome is how far a requested account change actually got.
//
// Deliberately an enum rather than a set of booleans. Booleans permit
// combinations with no defined meaning — Applied together with
// RequiresRestart being the obvious one — and every caller would then
// have to know which pairs are legal. One value, one meaning.
type SwapOutcome int

const (
	// SwapFailed — the persistence transaction did not complete. Live
	// state is unchanged: either nothing was written, or what was written
	// was rolled back.
	SwapFailed SwapOutcome = iota

	// SwapWritten — persistent state was written, but cux has no evidence
	// the runtime will act on it. Callers must not describe this as a
	// completed account change.
	SwapWritten

	// SwapNeedsRestart — written, and this runtime is known not to adopt
	// credentials without restarting. The supervisor must restart and
	// resume for the change to take effect.
	//
	// Claude never produces this. It exists because the contract has to be
	// able to express it before a runtime that needs it arrives —
	// retrofitting the concept later is exactly how the silent-no-op bug
	// would get built.
	SwapNeedsRestart

	// SwapApplied — written, and the provider's verifier vouches that the
	// target account will serve subsequent requests, to the strength
	// recorded in SwapResult.Verification.
	SwapApplied
)

func (o SwapOutcome) String() string {
	switch o {
	case SwapWritten:
		return "written"
	case SwapNeedsRestart:
		return "needs-restart"
	case SwapApplied:
		return "applied"
	default:
		return "failed"
	}
}

// SwapResult is the outcome of a requested account change.
type SwapResult struct {
	Outcome      SwapOutcome
	Verification VerificationLevel

	// From and To are populated whenever they are known, including on
	// several failure paths — a caller reporting an error still wants to
	// name the accounts involved. From may be zero when cux could not
	// identify the outgoing account (unreadable live credentials).
	From, To store.Account

	// Noop is set when the target was already the active account. The
	// transaction still runs, so the outcome is a normal SwapApplied.
	Noop bool

	// Detail explains a non-applied outcome in one line, for narration
	// and for the history record. Empty when Outcome is SwapApplied.
	Detail string
}

// Applied reports whether the target account is believed to be serving
// requests. This is the only predicate a caller should use to decide
// whether to tell a user their account changed.
func (r SwapResult) Applied() bool { return r.Outcome == SwapApplied }

// NeedsRestart reports whether the supervisor must restart the agent for
// the written change to take effect.
func (r SwapResult) NeedsRestart() bool { return r.Outcome == SwapNeedsRestart }

// LiveStateChanged reports whether anything was written to the live
// credential or identity surfaces. False only for SwapFailed, where the
// transaction either never wrote or rolled back.
//
// Callers use this to decide whether a failure left the machine in its
// original state or in one that needs attention.
func (r SwapResult) LiveStateChanged() bool { return r.Outcome != SwapFailed }

// ApplicationVerifier decides how far a written account change actually
// got, using evidence only its provider understands.
//
// This is the seam that makes a silent no-op impossible. The transaction
// never converts "the writes succeeded" into SwapApplied on its own —
// it asks a verifier, and each provider's verifier maps its own evidence
// to its own outcome. Given identical evidence that both files on disk
// now name the target, a Claude verifier answers SwapApplied because that
// runtime re-reads credentials per request, while a verifier for a
// runtime that caches auth at construction answers SwapNeedsRestart.
//
// Because the mapping lives with the provider rather than in the
// transaction, no future provider can inherit a wrong answer by default.
type ApplicationVerifier interface {
	// VerifyApplied inspects the live state after a successful write.
	//
	// target is the account that was requested. wroteCreds is the exact
	// credential blob the transaction wrote, so the verifier can compare
	// what is live against what it intended rather than against the
	// backup it came from.
	//
	// A returned error means the verification mechanism itself could not
	// run — a locked keychain, an unreadable file. That is distinct from
	// running successfully and observing the wrong account, which returns
	// a non-applied outcome and a nil error. Conflating the two would
	// turn a locked screen into a reported swap failure.
	VerifyApplied(target store.Account, wroteCreds string) (SwapResult, error)
}

// claudeVerifier verifies that Claude Code's persistent auth state names
// the target seat.
//
// It reaches VerifyPersisted and no further. There is no probe for which
// account a running claude process is using — not in hook payloads, not
// in the statusLine payload, not in transcript turn lines, not in the
// session files, not in the process environment. cux does not invent one.
//
// The leap from "both surfaces name the target" to SwapApplied rests on
// one assumption: that Claude Code re-reads these credentials before its
// next API request. That assumption is load-bearing for every in-place
// swap cux performs, and it is documented nowhere upstream. It is stated
// here rather than left implicit, and it is the reason this mapping lives
// in a Claude-specific verifier instead of in the transaction.
type claudeVerifier struct{}

// claudeVerifierFor returns the application verifier for Claude Code.
//
// Unexported. VerifierFor is the only way to obtain a verifier, so there
// is no constructor sitting beside the guarded door that hands out the
// one verifier that must never reach a foreign runtime.
func claudeVerifierFor() ApplicationVerifier { return claudeVerifier{} }

func (claudeVerifier) VerifyApplied(target store.Account, wroteCreds string) (SwapResult, error) {
	notApplied := func(detail string) SwapResult {
		return SwapResult{Outcome: SwapWritten, Verification: VerifyUnverified, Detail: detail}
	}

	// Check 1 — the live credential store carries the token we wrote.
	//
	// Compared by fingerprint, never by blob: the macOS path returns
	// whatever selectLiveItem picks and the file backends trim trailing
	// newlines, so the bytes legitimately differ. Fingerprints also keep a
	// bearer out of every comparison and error message.
	liveBlob, err := creds.ReadLive()
	switch {
	case errors.Is(err, creds.ErrNoAccountToken):
		// The write landed somewhere the live store does not surface as a
		// login. Decisive, not an unavailable mechanism.
		return notApplied("live credentials carry no account token after the write"), nil
	case err != nil:
		// A locked keychain or a denied prompt. The mechanism could not
		// run; that is not evidence the swap failed.
		return SwapResult{Outcome: SwapWritten, Verification: VerifyUnverified,
			Detail: "could not read live credentials to verify"}, err
	}

	wantFP, okWant := creds.TokenFingerprint(wroteCreds)
	gotFP, okGot := creds.TokenFingerprint(liveBlob)
	if !okWant || !okGot {
		return SwapResult{Outcome: SwapWritten, Verification: VerifyUnverified,
				Detail: "could not fingerprint credentials to verify"},
			errors.New("switcher: credentials carry no comparable token")
	}
	if wantFP != gotFP {
		return notApplied("the live credential store does not hold the account cux just wrote"), nil
	}

	// Check 2 — the identity file names the target SEAT, not merely the
	// target email. Two seats can share an email across organizations,
	// which is why store keys usage on uuid|org rather than email.
	_, parsed, err := claudecfg.ReadOAuthBlock()
	if err != nil {
		return SwapResult{Outcome: SwapWritten, Verification: VerifyUnverified,
			Detail: "could not read the identity file to verify"}, err
	}
	if parsed.EmailAddress != target.Email {
		return notApplied(fmt.Sprintf("identity file names %s, not %s", parsed.EmailAddress, target.Email)), nil
	}
	// Seat fields are checked when the stored account carries them. A
	// legacy slot recorded before store.Account gained UUID/OrgUUID
	// degrades to an email-only comparison — which is exactly the
	// twin-seat hole this check exists to close — so that degradation is
	// reported rather than silently passed off as a full seat match.
	degraded := ""
	if target.OrgUUID != "" {
		if parsed.OrganizationUUID != target.OrgUUID {
			return notApplied("identity file names a different organization for this email"), nil
		}
	} else {
		degraded = "stored account has no organization uuid"
	}
	if target.UUID != "" {
		if parsed.AccountUUID != target.UUID {
			return notApplied("identity file names a different account uuid"), nil
		}
	} else if degraded == "" {
		degraded = "stored account has no account uuid"
	}

	// Check 3 — the two surfaces agree with each other.
	//
	// Checks 1 and 2 each pass if their own file is right. This catches
	// the case where the identity file names the target while the
	// credential store holds a different managed slot's token — the
	// divergence issue #46 was about, and the one a partial write plus a
	// failed rollback would leave behind.
	state, err := store.Load()
	if err != nil {
		// Check 3 cannot run. Two of three pillars is not VerifyPersisted,
		// so say so rather than quietly reporting a weaker result as a
		// full one.
		return SwapResult{Outcome: SwapWritten, Verification: VerifyUnverified,
			Detail: "could not read managed accounts to cross-check the live token"}, err
	}
	// Slot order, not map order, so a reported collision is deterministic
	// when more than one slot is corrupted — matching slotSharingToken.
	refs := make([]creds.SlotRef, 0, len(state.Accounts))
	for _, slot := range state.SortedSlots() {
		refs = append(refs, creds.SlotRef{Slot: slot, Email: state.Accounts[slot].Email})
	}
	if ref, ok := creds.SlotHoldingToken(provider.Claude, refs, target.Slot, liveBlob); ok {
		// The live token came from the target's OWN backup — check 1 just
		// proved that. So this is not swap divergence: two managed slots
		// hold the same account token, which makes their usage figures
		// describe one account under two names and could send a threshold
		// swap onto an exhausted seat. Name the corruption and the repair,
		// not a false owner.
		return notApplied(fmt.Sprintf(
			"slots %d and %d hold the same account token, so cux cannot tell them apart — "+
				"run `claude login` as %s, then `cux add` to recapture that slot",
			target.Slot, ref.Slot, ref.Email)), nil
	}

	// Persistent state is coherent and names the target seat.
	//
	// Reported as applied because Claude Code re-reads these credentials
	// before its next API request — see the type comment. The recorded
	// verification level says exactly how far the evidence goes, so a
	// caller that needs more can tell.
	res := SwapResult{Outcome: SwapApplied, Verification: VerifyPersisted}
	if degraded != "" {
		// Still applied, but the seat comparison was weaker than a full
		// three-field match. Recorded so it is visible rather than
		// indistinguishable from the strong case.
		res.Detail = "seat verified by email only: " + degraded
	}
	return res, nil
}
