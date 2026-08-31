package memory

import (
	"fmt"
	"time"
)

// Entry lifecycle: proposed -> active -> superseded | invalidated,
// plus a hard delete that leaves nothing behind.
//
// # Why supersede is not overwrite
//
// Project knowledge changes, and the change is itself knowledge. "API X
// requires OAuth" becoming "API X now uses service tokens" is a fact
// about the API's history that a reader needs in order to understand
// why there is OAuth code in the tree. Overwriting in place destroys
// that and leaves no trace it ever happened.
//
// # Why supersede is not the same as invalidate
//
// Superseded means something replaced it. Invalidated means it was
// wrong or stopped mattering and nothing took its place. A reader who
// finds a superseded entry can follow SupersededBy to the current
// answer; a reader who finds an invalidated one knows not to go
// looking.

// Accept moves a proposed entry to active.
//
// # Why a model cannot do this for itself
//
// §46: a model may PROPOSE a decision; that does not mean the project
// adopted it. Remember puts everything model-derived at StatusProposed,
// and this is the only way out of that state -- so an autonomous
// session cannot rewrite architectural policy by asserting confidently.
//
// The acceptance is recorded as a human act: the entry keeps its
// original provenance, so nobody can later mistake an accepted proposal
// for something a person thought of.
func (s *Store) Accept(id string) (Entry, error) {
	return s.mutate(id, func(e *Entry) error {
		if e.Status != StatusProposed {
			return fmt.Errorf("memory: %s is %s, not a proposal", id, e.Status)
		}
		e.Status = StatusActive
		return nil
	})
}

// Reject drops a proposal.
//
// Hard-deleted rather than invalidated. An invalidated entry is a
// record that the project once believed something; a rejected proposal
// is a record that a model once suggested something, which is noise the
// store has no reason to accumulate.
func (s *Store) Reject(id string) error {
	var found bool
	err := s.Update(func(d *Doc) error {
		for i, e := range d.Entries {
			if e.ID != id {
				continue
			}
			if e.Status != StatusProposed {
				return fmt.Errorf("memory: %s is %s, not a proposal; use Invalidate or Forget", id, e.Status)
			}
			d.Entries = append(d.Entries[:i], d.Entries[i+1:]...)
			found = true
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	})
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// Supersede stores a replacement and links the two.
//
// One call rather than a store-then-link pair, because the two halves
// must not be separable: an interrupted sequence that wrote the new
// entry without marking the old one would leave two active entries
// making contradictory claims, with nothing to say which is current.
// Both changes land in one locked write or neither does.
func (s *Store) Supersede(oldID string, replacement Entry) (Entry, error) {
	replacement.Text = trimmed(replacement.Text)
	replacement.Because = trimmed(replacement.Because)
	if err := screen(replacement); err != nil {
		return Entry{}, err
	}
	now := time.Now().UTC()
	replacement.Status = entryStatus(replacement.Provenance.Source, replacement.Status)
	if replacement.Provenance.At.IsZero() {
		replacement.Provenance.At = now
	}
	replacement.CreatedAt, replacement.UpdatedAt = now, now
	replacement.Supersedes = oldID
	if replacement.ID == "" {
		id, err := newID()
		if err != nil {
			return Entry{}, err
		}
		replacement.ID = id
	}
	if err := replacement.check(); err != nil {
		return Entry{}, err
	}

	err := s.Update(func(d *Doc) error {
		if len(d.Entries) >= MaxEntries {
			return fmt.Errorf("%w: %d entries", ErrFull, len(d.Entries))
		}
		for i := range d.Entries {
			if d.Entries[i].ID != oldID {
				continue
			}
			old := &d.Entries[i]
			if old.Status == StatusSuperseded {
				// Superseding twice would leave the first replacement
				// orphaned: SupersededBy would point at the second and
				// the first would still claim to be current.
				return fmt.Errorf("memory: %s was already superseded by %s", oldID, old.SupersededBy)
			}
			if replacement.Kind == KindUnknown {
				replacement.Kind = old.Kind
			}
			old.Status = StatusSuperseded
			old.SupersededBy = replacement.ID
			old.UpdatedAt = now
			d.Entries = append(d.Entries, replacement)
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, oldID)
	})
	if err != nil {
		return Entry{}, err
	}
	return replacement, nil
}

// Invalidate marks an entry as no longer holding, with nothing
// replacing it.
//
// The reason is required. An invalidated entry with no explanation is
// worse than a deleted one: a reader finds a claim marked wrong and
// cannot tell whether it was disproved, became irrelevant, or was
// somebody tidying up.
func (s *Store) Invalidate(id, reason string) (Entry, error) {
	if trimmed(reason) == "" {
		return Entry{}, fmt.Errorf("memory: invalidating %s needs a reason", id)
	}
	if found := scanText(reason); found != "" {
		return Entry{}, fmt.Errorf("%w: the reason looks like it contains %s", ErrCredential, found)
	}
	if len(reason) > MaxBecause {
		return Entry{}, fmt.Errorf("%w: reason is %d characters, limit %d", ErrTooLarge, len(reason), MaxBecause)
	}
	return s.mutate(id, func(e *Entry) error {
		if e.Status == StatusInvalidated {
			return fmt.Errorf("memory: %s is already invalidated", id)
		}
		e.Status = StatusInvalidated
		// Appended rather than replacing Because: why it was believed
		// and why it stopped being believed are both worth keeping, and
		// the second without the first reads as an accusation with no
		// context.
		if e.Because == "" {
			e.Because = "no longer holds: " + trimmed(reason)
		} else {
			e.Because = e.Because + " — no longer holds: " + trimmed(reason)
		}
		if len(e.Because) > MaxBecause {
			e.Because = e.Because[:MaxBecause]
		}
		return nil
	})
}

// Complete marks a next action done.
//
// Its own operation rather than an Invalidate, because "we did this" is
// not "this was wrong", and a NextAction list that cannot distinguish
// them is a list nobody trusts. §47: Open -> Done | Dropped, and
// nothing more elaborate than that until a phase asks for it.
func (s *Store) Complete(id string) (Entry, error) {
	return s.mutate(id, func(e *Entry) error {
		if e.Kind != KindNextAction {
			return fmt.Errorf("memory: %s is a %s, not a next action", id, e.Kind.Describe())
		}
		if e.Status != StatusActive {
			return fmt.Errorf("memory: %s is %s", id, e.Status)
		}
		e.Status = StatusSuperseded
		if e.Because == "" {
			e.Because = "done"
		} else {
			e.Because += " — done"
		}
		return nil
	})
}

// Forget removes an entry permanently.
//
// # When this is the right operation and when it is not
//
// For ordinary outdated knowledge it is the WRONG one: Supersede and
// Invalidate keep the trace that makes the current answer
// understandable. §40 wants hard delete reserved for the two cases
// where a trace is itself the problem -- data that should never have
// been stored, and a user who asks for something gone.
//
// §41 requires the removal to be total: an entry deleted here must not
// survive in an index or a derived cache. It does not, and the reason
// is structural rather than careful: this package derives everything at
// read time and persists no index, so there is exactly one copy to
// remove. Any future cache has to be deleted here too, and
// TestAHardDeleteLeavesNothingBehind is what will notice if it is not.
func (s *Store) Forget(id string) error {
	var found bool
	err := s.Update(func(d *Doc) error {
		for i, e := range d.Entries {
			if e.ID != id {
				continue
			}
			d.Entries = append(d.Entries[:i], d.Entries[i+1:]...)
			found = true
			break
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		// A dangling SupersededBy would point at nothing and read as
		// "replaced by something you cannot see", which is worse than
		// the entry simply being current again.
		for i := range d.Entries {
			if d.Entries[i].SupersededBy == id {
				d.Entries[i].SupersededBy = ""
				if d.Entries[i].Status == StatusSuperseded {
					d.Entries[i].Status = StatusActive
				}
			}
			if d.Entries[i].Supersedes == id {
				d.Entries[i].Supersedes = ""
			}
		}
		return nil
	})
	return err
}

// mutate applies fn to one entry under the lock.
func (s *Store) mutate(id string, fn func(*Entry) error) (Entry, error) {
	var out Entry
	err := s.Update(func(d *Doc) error {
		for i := range d.Entries {
			if d.Entries[i].ID != id {
				continue
			}
			if err := fn(&d.Entries[i]); err != nil {
				return err
			}
			d.Entries[i].UpdatedAt = time.Now().UTC()
			if err := d.Entries[i].check(); err != nil {
				return err
			}
			out = d.Entries[i]
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	})
	if err != nil {
		return Entry{}, err
	}
	return out, nil
}
