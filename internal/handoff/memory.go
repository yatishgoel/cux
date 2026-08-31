package handoff

import (
	"github.com/yatishgoel/cux/internal/memory"
)

// Memory in a handoff, in both directions.
//
// # Outbound: an envelope may carry a bounded pack
//
// §27. A new session receiving a handoff needs the project's standing
// decisions as much as it needs the departing session's summary, and
// the two are different things: the pack is what the PROJECT knows, the
// asserted half is what one session claims. They stay in separate
// fields for the same reason verified and asserted do.
//
// # Inbound: an envelope's asserted half is candidate memory
//
// The decisions, negative knowledge, open questions and next actions a
// departing session wrote down are exactly the shapes memory stores.
// They arrive as PROPOSALS -- the store forces that, since the source
// is a model -- so a handoff cannot write project policy on its way
// past.
//
// # §28: reviewing a handoff must not mutate memory
//
// Nothing in this file writes. WithMemory takes a pack and returns a
// new envelope; Candidates returns entries and stores none. Building or
// previewing an envelope a hundred times changes nothing, which is what
// makes a preview safe to look at.

// WithMemory returns a copy of the envelope carrying a memory pack.
//
// The id is recomputed, so an envelope that gained a pack after being
// previewed does not match the approval given for the version without
// one. That is the point: the pack is content leaving cux, and an
// approval that did not cover it is not an approval for it.
func (e Envelope) WithMemory(p memory.Pack) (Envelope, error) {
	e.Memory = &p
	id, err := e.contentID()
	if err != nil {
		return Envelope{}, err
	}
	e.ID = id
	return e, nil
}

// Candidates turns an envelope's asserted half into proposals.
//
// The VERIFIED half is deliberately not mined. Branch, HEAD and changed
// paths describe the source machine at capture time; they are facts
// about a moment, not knowledge about the project, and storing them
// durably would fill memory with the runtime noise §25 rules out.
//
// The objective is not mined either. It belongs to a work item, and
// promoting it to a durable project fact would turn every handoff into
// a permanent record of what somebody was doing that afternoon.
func (e Envelope) Candidates() (memory.Proposals, memory.Provenance) {
	p := memory.Proposals{
		memory.KindDecision:     e.Asserted.Decisions,
		memory.KindNegative:     e.Asserted.NegativeKnowledge,
		memory.KindOpenQuestion: e.Asserted.OpenQuestions,
		memory.KindNextAction:   e.Asserted.NextActions,
	}
	prov := memory.Provenance{
		Source:     memory.SourceHandoff,
		Session:    e.Verified.SourceSession,
		WorkID:     e.WorkID,
		EnvelopeID: e.ID,
		At:         e.Verified.CapturedAt,
	}
	return p, prov
}
