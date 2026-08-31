package memory

import (
	"fmt"
	"strings"
)

// Turning what a session says it learned into candidate memory.
//
// # The contract, and why it is explicit
//
// §23 offers two modes: cux reviews what a model proposes, or cux
// extracts only from explicit structured output. This is the second,
// and §57 rules out the alternative -- there is no transcript mining
// here and none is planned. cux never reads a session's conversation
// looking for things worth keeping; a session states, in fields, what
// it believes it learned, and those fields are the whole input.
//
// §38 bounds it further, as an architecture rule rather than a default:
// no reasoning, no scratchpad, no chain of thought. What may be
// proposed is a claim and a short reason for it. cux cannot ask for the
// rest and could not store it if offered.
//
// # Why everything here arrives as a proposal
//
// §24: the conservative default for the first phase is that automatic
// extraction does not become durable knowledge until somebody accepts
// it. The store enforces that -- entryStatus forces a model source to
// StatusProposed -- so this function could not bypass it even by
// trying.

// Proposals is what a session claims it learned, by kind.
//
// A map rather than six named fields, so a caller cannot silently drop
// a kind by forgetting to copy it across, and so the bounds below apply
// uniformly.
type Proposals map[Kind][]string

// MaxProposalsPerKind bounds one submission.
//
// A session that believes it learned thirty separate decisions has not;
// it has produced a summary of its own transcript, which is the thing
// this must not become.
const MaxProposalsPerKind = 10

// Propose records candidate knowledge from a session.
//
// Returns what was stored and what was refused, separately, because a
// caller that reported only the successes would hide a credential
// refusal -- the one outcome a user most needs to see.
//
// Partial acceptance is deliberate: one bad line among six should not
// discard the other five, and a session that has already ended cannot
// be asked to try again.
func (s *Store) Propose(p Proposals, prov Provenance) (stored []Entry, refused []error) {
	if !prov.Source.Model() && prov.Source != SourceImported {
		// Guard against the wrong door being used. A human entry goes
		// through Remember, where it becomes knowledge immediately;
		// routing it here would silently demote it to a proposal the
		// user then has to accept.
		refused = append(refused, fmt.Errorf(
			"memory: %q is not a proposing source; use Remember for what a person states", prov.Source))
		return nil, refused
	}
	for _, k := range Kinds {
		items := p[k]
		if len(items) > MaxProposalsPerKind {
			refused = append(refused, fmt.Errorf(
				"%w: %d %s proposals in one submission, limit %d; a session that learned "+
					"that many has summarised its transcript rather than extracted knowledge",
				ErrTooLarge, len(items), k.Describe(), MaxProposalsPerKind))
			items = items[:MaxProposalsPerKind]
		}
		for _, text := range items {
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			e, err := s.Remember(Entry{Kind: k, Text: text, Provenance: prov})
			if err != nil {
				refused = append(refused, fmt.Errorf("%s: %w", k.Describe(), err))
				continue
			}
			stored = append(stored, e)
		}
	}
	return stored, refused
}

// Pending returns proposals awaiting review, newest first.
func (s *Store) Pending() ([]Entry, error) {
	all, err := s.Entries()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range all {
		if e.Status == StatusProposed {
			out = append(out, e)
		}
	}
	return out, nil
}
