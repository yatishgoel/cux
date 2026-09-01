package task

import (
	"errors"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// Moving a task from one native session to another.
//
// # The two states that must never exist
//
// NO AUTHORITATIVE OWNER, and TWO AUTHORITATIVE OWNERS. §17 names both,
// and every ordering question here reduces to avoiding them.
//
// The naive order -- release the source, then start the destination --
// produces the first the moment destination startup fails, and it fails
// routinely: a slot with no quota, an app-server that will not start, a
// user who declines the preview. The task is then unowned, and whatever
// picks it up next has no idea a session was mid-work on it.
//
// The other naive order -- claim the destination, then release the
// source -- produces the second for however long the gap lasts, and a
// crash in the gap makes it permanent.
//
// So the transfer is ONE compare-and-swap. Both halves land in a single
// locked write or neither does, and there is no window.
//
// # What has to be true before that write
//
//	VerifySourceOwnsTask
//	PrepareEnvelope
//	Preview / approval, where required
//	ResolveDestination
//	StartDestinationSession
//	VerifyDestination            <- the destination EXISTS by here
//	Transfer                     <- the single atomic write
//	RecordTransition
//
// Everything above the transfer may fail, and the source keeps the task
// when it does. Nothing here starts a session: this package records
// ownership and knows nothing about app-servers. The caller does the
// starting and passes in a destination that already exists -- which is
// what makes "verify the destination first" enforceable rather than a
// convention.

// Transfer moves ownership from one session to another, atomically.
//
// The destination must already exist. This function cannot check that
// -- it has no way to reach a runtime -- so the caller asserts it by
// having done the work, and the ordering above is what makes the
// assertion meaningful. What this DOES enforce is that the source still
// owns the task at the moment of the write, so a transfer prepared
// against a claim that has since moved fails instead of overwriting.
func (s *Store) Transfer(id string, expect int, from provider.SessionRef, to Owner, kind work.Kind, envelopeID string) (Task, error) {
	if !to.Held() {
		return Task{}, errors.New("task: a transfer needs a destination session; " +
			"transferring to a provider or an account is not a transfer")
	}
	if from == to.Session {
		return Task{}, errors.New("task: source and destination are the same session")
	}
	if kind == work.KindUnknown {
		return Task{}, errors.New("task: a transfer must say what kind of transition it is")
	}
	now := time.Now().UTC()
	to.ClaimedAt, to.LastHeartbeat = now, now
	if to.LeaseUntil.IsZero() {
		to.LeaseUntil = now.Add(DefaultLease)
	}

	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		// The source must still own it. A transfer prepared twenty
		// minutes ago against an owner who has since released, been
		// reclaimed, or finished must not resurrect that claim.
		if err := mustOwn(t, from); err != nil {
			return err
		}
		if t.State.Terminal() {
			return fmt.Errorf("task: %s is %s", id, t.State)
		}

		// The destination's workspace, checked BEFORE the swap. A
		// transfer into a checkout somebody else is writing would
		// resolve the ownership question and create the collision
		// question in the same breath.
		ws, err := executionWorkspace(t, to)
		if err != nil {
			return err
		}
		if t.Intent.Writes() && ws != "" {
			if holder, taken := workspaceHolder(d, ws, id); taken {
				return fmt.Errorf("%w: the destination workspace %s is held by task %s",
					ErrOwned, ws, holder)
			}
		}
		revokeWorkspace(d, t.ID)
		if t.Intent.Writes() && ws != "" {
			grantWorkspace(d, ws, id, to.Session, now)
		}

		// The one write. Release and claim are the same statement, so
		// there is no moment with nobody and no moment with two.
		t.Owner = to
		t.State = StateClaimed
		t.Blocker, t.BlockerDetail = BlockNone, ""

		tr := work.Transition{
			Kind: kind, At: now,
			From: from, To: to.Session,
			ToAccount:  to.Account,
			Reason:     "task-transfer",
			EnvelopeID: envelopeID,
		}
		t.Lineage = append(t.Lineage, tr)
		if len(t.Lineage) > MaxLineage {
			t.Lineage = t.Lineage[len(t.Lineage)-MaxLineage:]
		}
		t.record(EventTransferred, to.Session, string(kind), now)
		return nil
	})
}

// PrepareHandoff records that a transfer is being prepared.
//
// Changes no ownership. It exists so the audit trail shows the attempt
// even when the transfer never completes -- a task that was nearly
// handed off three times and is still with its original owner is a fact
// worth being able to see, and without this it looks like nothing
// happened.
func (s *Store) PrepareHandoff(id string, from provider.SessionRef, note string) (Task, error) {
	return s.mutate(id, 0, func(_ *Doc, t *Task) error {
		if err := mustOwn(t, from); err != nil {
			return err
		}
		t.record(EventHandoffPrepared, from, note, time.Now().UTC())
		return nil
	})
}

// TransferKind decides what a move between two sessions IS.
//
// # Why this is not the caller's choice
//
// Phase 12 fixed the vocabulary because calling the wrong thing
// "resume" is the most available way for cux to claim continuity it
// does not have -- a user who reads "resumed on account B" believes the
// model still knows what was said, and will not repeat context they
// think is already there.
//
// The rule that makes this decidable rather than a judgement:
//
//   - Different providers: always a Handoff. A Claude transcript is not
//     a Codex thread and nothing carries across.
//   - Codex to Codex, different account: a Handoff, because #19 is
//     UNRUN and native cross-account thread continuity is unproven. It
//     becomes SwitchAccount the day that changes, and not before.
//   - Claude to Claude, different account: SwitchAccount, which is what
//     the credential swap does.
//   - Same account, different session: a Handoff. A new session is a
//     new conversation whoever pays for it.
func TransferKind(from, to provider.SessionRef, fromAcct, toAcct provider.AccountRef) work.Kind {
	if from.Provider != to.Provider {
		return work.Handoff
	}
	sameAccount := fromAcct.AccountID != "" && fromAcct.AccountID == toAcct.AccountID
	if sameAccount {
		return work.Handoff
	}
	if from.Provider == provider.Claude {
		return work.SwitchAccount
	}
	// Codex, across accounts. Unproven, so not claimed.
	return work.Handoff
}
