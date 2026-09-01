package task

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/redact"
	"github.com/yatishgoel/cux/internal/work"
)

// Claiming, holding and releasing a task.
//
// # Why a claim is not a field assignment
//
// Two sessions in one project will race for the same ready task, and
// "last write wins" resolves that by giving it to both -- each writes
// its own name and each reads back its own name. The failure is silent
// and the damage is two agents editing one checkout.
//
// So a claim is a compare-and-swap inside a file lock: the caller says
// which version it read, the store checks that version is still current
// AND that nobody holds the task, and only then writes. The loser gets
// ErrOwned or ErrStale and knows it lost.

// DefaultLease is how long a claim vouches for itself unaided.
//
// Long enough that an ordinary turn does not need to renew mid-thought,
// short enough that a dead owner is noticed in a reasonable time. It is
// not a deadline for the work -- §5 -- it is how long the claim is
// self-evidently live before something has to go and look.
const DefaultLease = 15 * time.Minute

// Claim takes an unowned task, atomically.
//
// expect is the version the caller read. Passing 0 is refused here even
// though mutate allows it: a claim is exactly the operation where not
// caring about the version is the bug.
func (s *Store) Claim(id string, expect int, by Owner) (Task, error) {
	if expect <= 0 {
		return Task{}, errors.New("task: a claim must say which version it read, " +
			"or it is not a claim")
	}
	if !by.Held() {
		return Task{}, errors.New("task: a claim needs a session; a provider or an " +
			"account is not an owner")
	}
	now := time.Now().UTC()
	by.ClaimedAt = now
	by.LastHeartbeat = now
	if by.LeaseUntil.IsZero() {
		by.LeaseUntil = now.Add(DefaultLease)
	}

	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		if t.State.Terminal() {
			return fmt.Errorf("task: %s is %s", id, t.State)
		}
		// The check that makes this a claim. Note it compares SESSIONS:
		// the same session re-claiming is a no-op refresh, a different
		// session is a conflict even under the same account.
		if t.Owner.Held() && t.Owner.Session != by.Session {
			return fmt.Errorf("%w: %s holds %s", ErrOwned, t.Owner.Describe(), id)
		}
		if blocked, why := dependenciesUnmet(d, t); blocked {
			return fmt.Errorf("task: %s depends on %s, which is not done", id, why)
		}
		// A write-intent task needs its execution workspace, and taking
		// the task without the workspace is how two writers end up in
		// one checkout.
		if t.Intent.Writes() {
			ws, err := executionWorkspace(t, by)
			if err != nil {
				return err
			}
			if ws != "" {
				if holder, taken := workspaceHolder(d, ws, id); taken {
					return fmt.Errorf("%w: %s is held by task %s", ErrOwned, ws, holder)
				}
				grantWorkspace(d, ws, id, by.Session, now)
			}
		}
		t.Owner = by
		t.State = StateClaimed
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.record(EventClaimed, by.Session, "", now)
		return nil
	})
}

// executionWorkspace is where a task will actually run.
//
// Empty when neither the task nor the owner says, which means "wherever
// the process happens to be" -- and cux does not lease a workspace it
// cannot name, because a lease keyed on "" would collide with every
// other unnamed one.
//
// # Why a disagreement is an error rather than a precedence rule
//
// The first version preferred the task's pin and ignored the owner's.
// A test caught what that costs: a caller whose session runs in
// /repo/main, taking a task pinned to /repo/elsewhere, gets a lease on
// /repo/elsewhere -- so cux protects a directory nobody is working in
// while the one being written to is left open to a second writer.
//
// Silently choosing one of two contradictory answers is worse than
// having no answer, because the caller believes it was heard.
func executionWorkspace(t *Task, o Owner) (string, error) {
	switch {
	case t.Workspace == "":
		return o.Workspace, nil
	case o.Workspace == "" || o.Workspace == t.Workspace:
		return t.Workspace, nil
	}
	return "", fmt.Errorf("task: %s is pinned to %s but the session is running in %s; "+
		"cux will not lease one directory while work happens in another",
		t.ID, t.Workspace, o.Workspace)
}

func workspaceHolder(d *Doc, path, self string) (string, bool) {
	for _, l := range d.Workspaces {
		if l.Path == path && l.TaskID != self {
			// A lease whose task is finished or released is not a
			// holder; it is a record nobody cleaned up.
			for _, t := range d.Tasks {
				if t.ID == l.TaskID {
					if t.State.Owned() {
						return l.TaskID, true
					}
					return "", false
				}
			}
			// The task is gone entirely; the lease is orphaned.
			return "", false
		}
	}
	return "", false
}

func grantWorkspace(d *Doc, path, taskID string, sess provider.SessionRef, at time.Time) {
	for i := range d.Workspaces {
		if d.Workspaces[i].Path == path {
			d.Workspaces[i] = WorkspaceLease{Path: path, TaskID: taskID, Session: sess, At: at}
			return
		}
	}
	d.Workspaces = append(d.Workspaces, WorkspaceLease{Path: path, TaskID: taskID, Session: sess, At: at})
}

func revokeWorkspace(d *Doc, taskID string) {
	out := d.Workspaces[:0]
	for _, l := range d.Workspaces {
		if l.TaskID != taskID {
			out = append(out, l)
		}
	}
	d.Workspaces = out
}

func dependenciesUnmet(d *Doc, t *Task) (bool, string) {
	for _, dep := range t.DependsOn {
		for _, other := range d.Tasks {
			if other.ID == dep && other.State != StateDone {
				return true, dep
			}
		}
	}
	return false, ""
}

// Start moves a claimed task to running.
func (s *Store) Start(id string, expect int, by provider.SessionRef) (Task, error) {
	return s.mutate(id, expect, func(_ *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		t.State = StateRunning
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.Owner.LastHeartbeat = time.Now().UTC()
		t.record(EventStarted, by, "", t.Owner.LastHeartbeat)
		return nil
	})
}

// Heartbeat extends a lease.
//
// No version check: a heartbeat cannot meaningfully race anything, and
// requiring one would make the common path fail whenever a blocker was
// recorded between beats. It does check ownership, which is the part
// that matters.
func (s *Store) Heartbeat(id string, by provider.SessionRef, extend time.Duration) (Task, error) {
	if extend <= 0 {
		extend = DefaultLease
	}
	now := time.Now().UTC()
	return s.mutate(id, 0, func(_ *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		t.Owner.LastHeartbeat = now
		t.Owner.LeaseUntil = now.Add(extend)
		return nil
	})
}

// Block records that an owned task cannot proceed.
func (s *Store) Block(id string, expect int, by provider.SessionRef, why Blocker, detail string) (Task, error) {
	if why == BlockNone {
		return Task{}, errors.New("task: blocking needs a reason")
	}
	if !why.Valid() {
		return Task{}, fmt.Errorf("task: %q is not a blocker", string(why))
	}
	detail = strings.TrimSpace(detail)
	if found := redact.ScanJoin(detail); found != "" {
		return Task{}, fmt.Errorf("%w: the blocker detail looks like it contains %s", ErrCredential, found)
	}
	return s.mutate(id, expect, func(_ *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		t.State = StateBlocked
		t.Blocker, t.BlockerDetail = why, detail
		t.record(EventBlocked, by, string(why), time.Now().UTC())
		return nil
	})
}

// Unblock returns a blocked task to running.
func (s *Store) Unblock(id string, expect int, by provider.SessionRef) (Task, error) {
	return s.mutate(id, expect, func(_ *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		if t.State != StateBlocked {
			return fmt.Errorf("task: %s is %s, not blocked", id, t.State)
		}
		t.State = StateRunning
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.record(EventUnblocked, by, "", time.Now().UTC())
		return nil
	})
}

// Release gives up ownership without finishing.
//
// The workspace lease goes with it. A released task that kept its
// checkout would block every other writer forever, for no owner.
func (s *Store) Release(id string, expect int, by provider.SessionRef, note string) (Task, error) {
	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		revokeWorkspace(d, t.ID)
		t.Owner = Owner{}
		t.State = StateReady
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.record(EventReleased, by, note, time.Now().UTC())
		return nil
	})
}

// Finish completes or fails a task.
//
// The result's Verified flag is the caller's to set honestly, and
// nothing here promotes an assertion: §32 keeps "the agent says so" and
// "cux checked" apart, and this function will store either but never
// convert one into the other.
func (s *Store) Finish(id string, expect int, by provider.SessionRef, ok bool, res Result) (Task, error) {
	res.FinishedBy = by
	if res.At.IsZero() {
		res.At = time.Now().UTC()
	}
	res.Summary = strings.TrimSpace(res.Summary)
	if found := redact.ScanJoin(res.Summary); found != "" {
		return Task{}, fmt.Errorf("%w: the result summary looks like it contains %s", ErrCredential, found)
	}
	if len(res.ChangedFiles) > MaxChangedFiles {
		res.ChangedFiles = res.ChangedFiles[:MaxChangedFiles]
	}
	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		if err := mustOwn(t, by); err != nil {
			return err
		}
		revokeWorkspace(d, t.ID)
		t.Result = &res
		if ok {
			t.State = StateDone
			t.record(EventCompleted, by, verifiedNote(res), res.At)
		} else {
			t.State = StateFailed
			t.record(EventFailed, by, "", res.At)
		}
		// Ownership is retained on a finished task as history: who did
		// it is part of the record, and State.Owned() is false for a
		// terminal state so nothing reads it as a live claim.
		t.Blocker, t.BlockerDetail = BlockNone, ""
		return nil
	})
}

func verifiedNote(r Result) string {
	if r.Verified {
		return "verified"
	}
	return "asserted"
}

// Cancel abandons a task deliberately. Available to a person whether or
// not they own it, because abandoning somebody else's stuck task is
// exactly what a human is for.
func (s *Store) Cancel(id string, expect int, note string) (Task, error) {
	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		if t.State.Terminal() {
			return fmt.Errorf("task: %s is already %s", id, t.State)
		}
		revokeWorkspace(d, t.ID)
		t.State = StateCancelled
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.record(EventCancelled, provider.SessionRef{}, note, time.Now().UTC())
		return nil
	})
}

// mustOwn refuses an operation from anybody but the owner.
func mustOwn(t *Task, by provider.SessionRef) error {
	if !t.Owner.Held() {
		return fmt.Errorf("task: %s is unowned", t.ID)
	}
	if t.Owner.Session != by {
		return fmt.Errorf("%w: %s holds %s, not %s",
			ErrOwned, t.Owner.Describe(), t.ID, shortSession(by))
	}
	return nil
}

func shortSession(r provider.SessionRef) string {
	id := r.ID
	if len(id) > 12 {
		id = id[:12]
	}
	if r.Provider != provider.Unknown {
		return string(r.Provider) + " " + id
	}
	return id
}

// Suggest records a policy recommendation.
//
// §20: a recommendation is NOT ownership, and this writes only to the
// Suggested field so nothing can mistake the two. It deliberately does
// not change State.
func (s *Store) Suggest(id string, sg Suggestion) (Task, error) {
	if sg.At.IsZero() {
		sg.At = time.Now().UTC()
	}
	return s.mutate(id, 0, func(_ *Doc, t *Task) error {
		t.Suggested = &sg
		t.record(EventSuggested, provider.SessionRef{}, sg.Reason, sg.At)
		return nil
	})
}

// RecordTransition appends to a task's session lineage.
func (s *Store) RecordTransition(id string, tr work.Transition) (Task, error) {
	if tr.At.IsZero() {
		tr.At = time.Now().UTC()
	}
	return s.mutate(id, 0, func(_ *Doc, t *Task) error {
		t.Lineage = append(t.Lineage, tr)
		if len(t.Lineage) > MaxLineage {
			t.Lineage = t.Lineage[len(t.Lineage)-MaxLineage:]
		}
		return nil
	})
}
