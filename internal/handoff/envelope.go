// Package handoff builds the structured envelope that lets a NEW native
// session continue work a different one started.
//
// # A handoff is not a resume
//
// Nothing here continues a conversation. The destination model has
// never seen the source session and never will; what it gets is a
// bounded summary cux assembled. Phase 12 fixed the vocabulary for
// exactly this reason -- see internal/work.Kind.
//
// # Verified and asserted are kept apart
//
// The envelope has two halves and they have different epistemic
// status. VERIFIED facts are captured by cux from the machine: the
// branch, the HEAD, the dirty files. ASSERTED context comes from a
// model or a human: the objective, the decisions, what was tried and
// failed.
//
// They are never merged into one blob, because a receiver that cannot
// tell them apart will trust a model's recollection of a commit hash
// exactly as much as git's. A model saying "HEAD is abc" does not make
// it so, and §48 is explicit: machine capture owns the factual fields.
package handoff

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// Verified is what cux established for itself.
//
// Every field here is machine-captured. Nothing in this struct may be
// set from model output, and Envelope.Build is the only constructor.
type Verified struct {
	Workspace work.WorkspaceRef `json:"workspace"`

	// Branch, Head and Dirty describe the repository at capture time.
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	Dirty  bool   `json:"dirty"`

	// ChangedFiles are PATHS, never contents. §27: shipping arbitrary
	// uncommitted source across a vendor boundary by default is not
	// something a user asked for.
	ChangedFiles []string `json:"changedFiles,omitempty"`

	// Source is the native session this work is leaving, and the
	// account that paid for it.
	SourceProvider provider.ID         `json:"sourceProvider"`
	SourceSession  provider.SessionRef `json:"sourceSession"`
	SourceAccount  provider.AccountRef `json:"sourceAccount"`

	CapturedAt time.Time `json:"capturedAt"`
}

// Asserted is what somebody claimed.
//
// A model or a human wrote this. It may be wrong, and the receiver is
// told so by the field it arrives in.
type Asserted struct {
	// Objective is what this work is for, in one or two sentences.
	Objective string `json:"objective,omitempty"`

	// Decisions are choices already made and worth not re-litigating.
	Decisions []string `json:"decisions,omitempty"`

	// NegativeKnowledge is what was tried and did not work.
	//
	// Disproportionately valuable and the first thing lost in an
	// unstructured summary: a receiver that does not know approach X
	// failed will try approach X.
	NegativeKnowledge []string `json:"negativeKnowledge,omitempty"`

	// OpenQuestions are what nobody has settled.
	OpenQuestions []string `json:"openQuestions,omitempty"`

	// NextActions are what to do next.
	NextActions []string `json:"nextActions,omitempty"`
}

// Envelope is one handoff.
type Envelope struct {
	// ID is a content hash. Non-secret, and it binds a preview to an
	// execution: an envelope that changed after approval has a
	// different id, so the approval no longer applies.
	ID string `json:"id"`

	Version  int      `json:"version"`
	WorkID   string   `json:"workId"`
	Verified Verified `json:"verified"`
	Asserted Asserted `json:"asserted"`

	// Memory is the project knowledge cux is sending along, when any.
	//
	// A separate field from Asserted and not merged into it: the pack
	// is what the PROJECT knows, carrying its own per-item provenance
	// and freshness, while Asserted is what one departing session
	// claims. Flattening them would let a session's recollection arrive
	// with the same standing as a decision the project accepted.
	//
	// A pointer so an envelope without one serialises without the key
	// at all, and so the absence is visible rather than an empty
	// struct that reads like an empty project.
	Memory *memory.Pack `json:"memory,omitempty"`

	// Redactions counts what was removed, so a reviewer knows the
	// envelope was filtered rather than merely clean.
	Redactions int `json:"redactions"`
}

// EnvelopeVersion is the shape's version, so a receiver can refuse a
// future one rather than misread it.
const EnvelopeVersion = 1

// Bounds keep an envelope an envelope.
//
// §20: a handoff is not a transcript. Without limits the objective
// becomes a design document and the decisions become the conversation,
// and then cux is shipping across a vendor boundary exactly the content
// it promised it would not.
const (
	MaxObjective   = 2000
	MaxItems       = 20
	MaxItemLength  = 500
	MaxChangedFile = 200
)

// ErrTooLarge means a field exceeded its bound.
var ErrTooLarge = errors.New("handoff: field exceeds its bound")

// Build assembles an envelope from machine-captured facts and asserted
// context, redacting the asserted half.
//
// The verified half is NOT redacted, and does not need to be: it holds
// a branch name, a commit hash, and file paths cux read from git. It is
// also not accepted from a caller who might have had a model write it
// -- Capture is the only thing that produces one.
func Build(workID string, v Verified, a Asserted) (Envelope, error) {
	if workID == "" {
		return Envelope{}, errors.New("handoff: no work id")
	}
	if v.CapturedAt.IsZero() {
		return Envelope{}, errors.New("handoff: the verified half was not machine-captured")
	}
	clean, removed := redactAsserted(a)
	if err := checkBounds(clean); err != nil {
		return Envelope{}, err
	}
	if len(v.ChangedFiles) > MaxChangedFile {
		// Truncated rather than refused: a large change set is a fact
		// about the work, not a mistake, and the count is what matters
		// to a receiver.
		v.ChangedFiles = v.ChangedFiles[:MaxChangedFile]
	}
	e := Envelope{
		Version: EnvelopeVersion, WorkID: workID,
		Verified: v, Asserted: clean, Redactions: removed,
	}
	id, err := e.contentID()
	if err != nil {
		return Envelope{}, err
	}
	e.ID = id
	return e, nil
}

// contentID hashes the envelope's content, excluding the id itself.
//
// Canonical because it goes through encoding/json with sorted map keys
// and fixed field order, so the same content always hashes the same --
// which is what makes "the previewed envelope is the executed
// envelope" checkable.
func (e Envelope) contentID() (string, error) {
	e.ID = ""
	b, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "env-" + hex.EncodeToString(sum[:])[:16], nil
}

// Matches reports whether an envelope still has the content its id
// claims.
//
// The TOCTOU guard: an envelope approved in a preview and mutated
// before execution fails this, and the approval does not carry over.
func (e Envelope) Matches() bool {
	got, err := e.contentID()
	return err == nil && got == e.ID
}

func checkBounds(a Asserted) error {
	if len(a.Objective) > MaxObjective {
		return fmt.Errorf("%w: objective is %d characters, limit %d", ErrTooLarge, len(a.Objective), MaxObjective)
	}
	for name, list := range map[string][]string{
		"decisions": a.Decisions, "negativeKnowledge": a.NegativeKnowledge,
		"openQuestions": a.OpenQuestions, "nextActions": a.NextActions,
	} {
		if len(list) > MaxItems {
			return fmt.Errorf("%w: %s has %d entries, limit %d", ErrTooLarge, name, len(list), MaxItems)
		}
		for _, s := range list {
			if len(s) > MaxItemLength {
				return fmt.Errorf("%w: an entry in %s is %d characters, limit %d",
					ErrTooLarge, name, len(s), MaxItemLength)
			}
		}
	}
	return nil
}

// Summary renders the envelope for a human to review before it is sent.
//
// Verified and asserted are visually separated, because the whole point
// of keeping them apart is lost if the preview runs them together.
func (e Envelope) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "handoff %s (work %s)\n\n", e.ID, e.WorkID)
	fmt.Fprintf(&b, "VERIFIED by cux, from the machine:\n")
	fmt.Fprintf(&b, "  workspace   %s\n", e.Verified.Workspace.Describe())
	if e.Verified.Branch != "" {
		fmt.Fprintf(&b, "  branch      %s\n", e.Verified.Branch)
	}
	if e.Verified.Head != "" {
		fmt.Fprintf(&b, "  head        %s\n", short(e.Verified.Head))
	}
	fmt.Fprintf(&b, "  dirty       %v", e.Verified.Dirty)
	if n := len(e.Verified.ChangedFiles); n > 0 {
		fmt.Fprintf(&b, " (%d changed file(s), paths only)", n)
	}
	fmt.Fprintf(&b, "\n  from        %s session %s\n", e.Verified.SourceProvider, short(e.Verified.SourceSession.ID))

	fmt.Fprintf(&b, "\nASSERTED by the source, and not verified:\n")
	if e.Asserted.Objective != "" {
		fmt.Fprintf(&b, "  objective   %s\n", e.Asserted.Objective)
	}
	section(&b, "decisions", e.Asserted.Decisions)
	section(&b, "not working", e.Asserted.NegativeKnowledge)
	section(&b, "open", e.Asserted.OpenQuestions)
	section(&b, "next", e.Asserted.NextActions)
	if e.Memory != nil && !e.Memory.Empty() {
		// Shown in full, as its own section. A preview that summarised
		// the pack as "12 entries" would be asking the user to approve
		// content they cannot see -- and the pack is the part of this
		// envelope that leaves cux carrying the project's own record.
		fmt.Fprintf(&b, "\nPROJECT MEMORY cux is sending (pack %s):\n", e.Memory.ID)
		for _, line := range strings.Split(strings.TrimRight(e.Memory.Render(), "\n"), "\n") {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	if e.Redactions > 0 {
		fmt.Fprintf(&b, "\n%d value(s) were redacted as credential-shaped.\n", e.Redactions)
	}
	return b.String()
}

func section(b *strings.Builder, label string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "  %s\n", label)
	for _, s := range items {
		fmt.Fprintf(b, "    - %s\n", s)
	}
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12] + "…"
	}
	return s
}
