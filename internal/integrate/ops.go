package integrate

import (
	"errors"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Attaching evidence to a candidate, and moving its stage.
//
// Every one of these refuses evidence about a different commit. That is
// the phase's central mechanic and it is enforced here rather than by
// callers: §13 and §4 both reduce to "a result from another SHA cannot
// attach", and a rule enforced at every call site is one that is
// eventually not.

// AttachVerification records a check result against a candidate.
func (s *Store) AttachVerification(id string, v Verification) (Candidate, error) {
	return s.mutate(id, 0, func(c *Candidate) error {
		if v.Head == "" {
			return errors.New("integrate: a verification must name the commit it ran against")
		}
		if v.Head != c.Facts.Head {
			// Refused, not stored-as-stale. A caller trying to attach a
			// result from another commit has a bug, and quietly filing
			// it would leave that bug producing records that look like
			// evidence.
			return fmt.Errorf("integrate: that result is for %s but %s is %s; "+
				"a check has to run against the commit it vouches for",
				short(v.Head), c.ID, short(c.Facts.Head))
		}
		if v.CandidateID == "" {
			v.CandidateID = c.ID
		}
		if v.CandidateID != c.ID {
			return fmt.Errorf("integrate: that result belongs to %s, not %s", v.CandidateID, c.ID)
		}
		c.Verifications = append(c.Verifications, v)
		if len(c.Verifications) > MaxVerifications {
			c.Verifications = c.Verifications[len(c.Verifications)-MaxVerifications:]
		}
		kind := EventVerified
		note := v.Name
		if !v.Passed {
			kind = EventVerificationFail
			note = v.Name + " failed"
		}
		c.record(kind, provider.SessionRef{}, note, time.Now().UTC())
		return nil
	})
}

// AttachReview records a review against a candidate.
//
// Refuses a review of a different commit, and refuses a model review
// from the session that wrote the work.
func (s *Store) AttachReview(id string, r Review) (Candidate, error) {
	return s.mutate(id, 0, func(c *Candidate) error {
		if r.Head != c.Facts.Head {
			return fmt.Errorf("integrate: that review is of %s but %s is %s; a review "+
				"has to be of the commit it approves",
				short(r.Head), c.ID, short(c.Facts.Head))
		}
		if err := r.check(c.Author); err != nil {
			return err
		}
		if r.CandidateID == "" {
			r.CandidateID = c.ID
		}
		if r.At.IsZero() {
			r.At = time.Now().UTC()
		}
		c.Reviews = append(c.Reviews, r)
		if len(c.Reviews) > MaxReviews {
			c.Reviews = c.Reviews[len(c.Reviews)-MaxReviews:]
		}
		switch r.Verdict {
		case RequestChanges:
			// The candidate itself does not change -- §23. It records
			// that changes were asked for, and a NEW candidate is how
			// they arrive.
			c.Stage = StageChangesRequested
			c.record(EventChangesRequested, r.Reviewer.Session, r.Reviewer.Describe(), r.At)
		case Reject:
			c.Stage = StageRejected
			c.record(EventRejected, r.Reviewer.Session, r.Reviewer.Describe(), r.At)
		case Approve:
			c.record(EventReviewed, r.Reviewer.Session, "approve", r.At)
		default:
			c.record(EventReviewed, r.Reviewer.Session, string(r.Verdict), r.At)
		}
		return nil
	})
}

// SetRemote records what the remote says about a candidate.
//
// The adapter's only way in. Nothing here contacts a remote.
func (s *Store) SetRemote(id string, rs RemoteState) (Candidate, error) {
	return s.mutate(id, 0, func(c *Candidate) error {
		if rs.FetchedAt.IsZero() {
			rs.FetchedAt = time.Now().UTC()
		}
		c.Remote = &rs
		if rs.Stage == RemoteOpen || rs.Stage == RemoteDraft {
			if c.Stage != StageIntegrated {
				c.Stage = StageProposed
			}
			c.record(EventProposed, provider.SessionRef{}, rs.Describe(), rs.FetchedAt)
		}
		return nil
	})
}

// ApplyDecision records a decision's outcome on the candidate's stage.
//
// Separate from Decide, which reads only. §26: weighing evidence and
// advancing a candidate are different acts, and a function that did
// both would make "cux checked" and "cux moved it forward" the same
// event -- so a dry run would be impossible.
func (s *Store) ApplyDecision(id string, expect int, d Decision) (Candidate, error) {
	return s.mutate(id, expect, func(c *Candidate) error {
		if d.CandidateID != c.ID {
			return fmt.Errorf("integrate: that decision is about %s, not %s", d.CandidateID, c.ID)
		}
		if d.Head != c.Facts.Head {
			return fmt.Errorf("integrate: that decision is about %s but %s is now %s",
				short(d.Head), c.ID, short(c.Facts.Head))
		}
		if c.Stage.Closed() {
			return fmt.Errorf("integrate: %s is %s", c.ID, c.Stage.Describe())
		}
		if !d.Ready {
			// A decision that says "not ready" never DEMOTES a
			// candidate below what its evidence shows: the reasons are
			// in the decision, and rewriting the stage on every failed
			// check would lose the fact that it was once reviewed.
			if d.Drift.Drift.Blocks() {
				c.record(EventDrift, provider.SessionRef{}, d.Drift.Describe(), d.At)
			}
			return nil
		}
		c.Stage = StageReady
		c.record(EventReady, provider.SessionRef{}, "", d.At)
		return nil
	})
}

// MarkIntegrated records that the target now contains this work.
//
// # Why it takes the observed target SHA
//
// §39. An API returning 200 is not integration; the target containing
// the commit is. The caller passes what it observed after FETCHING, and
// this refuses anything that does not look like the work landed --
// which is the difference between "GitHub said merged" and "the branch
// has it".
func (s *Store) MarkIntegrated(id string, expect int, observedTarget string, contains bool) (Candidate, error) {
	if observedTarget == "" {
		return Candidate{}, errors.New("integrate: marking a candidate integrated needs " +
			"the target's observed commit, fetched rather than assumed")
	}
	if !contains {
		return Candidate{}, fmt.Errorf("integrate: %s does not contain the candidate's "+
			"work; an API result is not integration", short(observedTarget))
	}
	return s.mutate(id, expect, func(c *Candidate) error {
		if c.Stage == StageIntegrated {
			return nil
		}
		c.Stage = StageIntegrated
		c.record(EventIntegrated, provider.SessionRef{},
			"target at "+short(observedTarget), time.Now().UTC())
		return nil
	})
}

// Abandon gives up on a candidate.
func (s *Store) Abandon(id string, expect int, note string) (Candidate, error) {
	return s.mutate(id, expect, func(c *Candidate) error {
		if c.Stage == StageIntegrated {
			return fmt.Errorf("integrate: %s is already integrated", c.ID)
		}
		c.Stage = StageAbandoned
		c.record(EventAbandoned, provider.SessionRef{}, note, time.Now().UTC())
		return nil
	})
}
