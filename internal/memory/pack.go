package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/work"
)

// A Pack is the bounded, provider-neutral slice of a workspace's memory
// that a session or a handoff consumes.
//
// # Why not just hand over the store
//
// Because a store is unbounded by design and a context window is not.
// §29 and §32: retrieval selects a few high-value entries rather than
// hundreds of project notes, and the truncation has to be deterministic
// so the same workspace produces the same pack twice.
//
// # Why it is not called memory
//
// Neither provider is being given memory. Claude and Codex each
// remember their own conversation and neither can read the other's --
// that is a fact about both runtimes, not a limitation cux works
// around. What a pack does is give a session CONTEXT the project owns.
// A session that receives one has not continued anything, and
// internal/work.Kind exists so nothing in cux can accidentally say
// otherwise.
//
// # Why every item carries its own epistemic status
//
// §36: a receiver must not be told something is definitely true when it
// is asserted, or possibly stale, or a proposal nobody accepted. The
// alternative -- a flat list of sentences -- is precisely how a model
// comes to trust a recollection of a commit hash as much as git's
// answer.

// PackVersion is the pack shape's version, so a receiver can refuse a
// future one rather than misread it.
const PackVersion = 1

// Pack bounds. Deliberately small.
//
// §32 prefers a few high-value entries over hundreds of notes, and the
// per-kind caps are not equal because the kinds are not equally
// expensive to lose. Negative knowledge gets the same room as decisions
// because rediscovering a failed approach costs a whole session;
// facts get less, because a fact is usually cheaper to re-observe than
// to carry stale.
const (
	MaxPackDecisions   = 12
	MaxPackConstraints = 8
	MaxPackFacts       = 10
	MaxPackNegative    = 12
	MaxPackQuestions   = 6
	MaxPackActions     = 6

	// MaxPackTotal is the backstop across every kind.
	MaxPackTotal = 40
)

// PackItem is one entry as a receiver sees it.
//
// A projection, not the entry: the provenance a receiver needs is
// "who said this and did cux check it", not a work id and a session
// reference it cannot resolve.
type PackItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`

	// Because is the short reason, when there is one.
	Because string `json:"because,omitempty"`

	// Verified says cux established this from the machine. False means
	// somebody asserted it -- including when that somebody is a person.
	Verified bool `json:"verified"`

	// Source is who produced it.
	Source Source `json:"source"`

	// Freshness is how much to trust it right now.
	Freshness Freshness `json:"freshness"`
}

// Pack is one bounded selection.
type Pack struct {
	// ID is a content hash. Non-secret, and it binds a preview to an
	// injection: a pack that changed after the user approved it has a
	// different id, so the approval no longer applies.
	ID      string `json:"id"`
	Version int    `json:"version"`

	Workspace work.WorkspaceRef `json:"workspace"`

	Decisions         []PackItem `json:"decisions,omitempty"`
	Constraints       []PackItem `json:"constraints,omitempty"`
	Facts             []PackItem `json:"facts,omitempty"`
	NegativeKnowledge []PackItem `json:"negativeKnowledge,omitempty"`
	OpenQuestions     []PackItem `json:"openQuestions,omitempty"`
	NextActions       []PackItem `json:"nextActions,omitempty"`

	// Omitted counts what was left out, by kind.
	//
	// §32 wants deterministic truncation; this is what stops it being
	// SILENT truncation. A pack that quietly dropped nine decisions
	// reads exactly like a project that made three, and the reader has
	// no way to tell. The sabotage runner learned the same lesson about
	// a partial sweep reporting success.
	Omitted map[Kind]int `json:"omitted,omitempty"`

	BuiltAt time.Time `json:"builtAt"`
}

// PackQuery narrows what goes in.
//
// Deterministic fields only -- no embeddings, no similarity. §30: the
// first retrieval is kind, status, recency and path relevance, and
// vector storage is added only if evidence proves that inadequate.
// Phase 13 is not an AI search-engine project.
type PackQuery struct {
	// Kinds restricts which kinds are included. Empty means all.
	Kinds []Kind

	// Paths, when set, promotes entries anchored to files the work
	// touches. It does not EXCLUDE unanchored entries: a decision with
	// no anchor is usually the most relevant thing in the store, and
	// filtering on path would drop exactly those.
	Paths []string

	// Repo judges staleness. A zero value means staleness cannot be
	// assessed, and everything anchored reads as current.
	Repo RepoState

	// IncludeStale keeps possibly-stale entries, marked as such.
	//
	// Default false: a bounded pack should spend its room on knowledge
	// that still holds. A caller assembling a full picture for a human
	// sets it.
	IncludeStale bool
}

// BuildPack selects a bounded pack from a workspace's memory.
func (s *Store) BuildPack(q PackQuery) (Pack, error) {
	d, err := s.Read()
	if err != nil {
		return Pack{}, err
	}
	return buildPack(d.Workspace, d.Entries, q)
}

func buildPack(ws work.WorkspaceRef, entries []Entry, q PackQuery) (Pack, error) {
	if ws.ID == "" {
		// A pack whose workspace is unnamed cannot be checked against
		// the workspace it is about to be injected into.
		return Pack{}, ErrNoWorkspace
	}
	want := map[Kind]bool{}
	for _, k := range q.Kinds {
		want[k] = true
	}
	touched := map[string]bool{}
	for _, p := range q.Paths {
		touched[p] = true
	}

	byKind := map[Kind][]scored{}
	omitted := map[Kind]int{}

	for _, e := range entries {
		if len(want) > 0 && !want[e.Kind] {
			continue
		}
		// Only current knowledge. A proposal is not knowledge, and a
		// superseded or invalidated entry is history -- shipping either
		// to a session as context is how a model acts on a decision the
		// project already reversed.
		if !e.Status.Current() {
			continue
		}
		f := e.Freshness(q.Repo)
		if (f == FreshPossiblyStale || f == FreshOtherWorktree) && !q.IncludeStale {
			omitted[e.Kind]++
			continue
		}
		byKind[e.Kind] = append(byKind[e.Kind], scored{entry: e, fresh: f, relevant: anyTouched(e, touched)})
	}

	p := Pack{Version: PackVersion, Workspace: ws, BuiltAt: time.Now().UTC()}
	budget := MaxPackTotal
	// Fixed kind order, so the total backstop always spends itself the
	// same way: a pack that dropped a constraint on one run and a fact
	// on the next would not be reproducible, and the hash would be
	// worthless.
	for _, k := range Kinds {
		items := byKind[k]
		sortScored(items)
		cap := packCap(k)
		if cap > budget {
			cap = budget
		}
		if len(items) > cap {
			omitted[k] += len(items) - cap
			items = items[:cap]
		}
		budget -= len(items)
		out := make([]PackItem, 0, len(items))
		for _, it := range items {
			out = append(out, PackItem{
				ID: it.entry.ID, Text: it.entry.Text, Because: it.entry.Because,
				Verified:  it.entry.Provenance.Verified,
				Source:    it.entry.Provenance.Source,
				Freshness: it.fresh,
			})
		}
		p.set(k, out)
	}
	if len(omitted) > 0 {
		p.Omitted = omitted
	}
	id, err := p.contentID()
	if err != nil {
		return Pack{}, err
	}
	p.ID = id
	return p, nil
}

type scored struct {
	entry    Entry
	fresh    Freshness
	relevant bool
}

// sortScored ranks what goes in first, and it is a total order so the
// same input always produces the same pack.
//
// Path relevance, then verified over asserted, then current over
// possibly-stale, then recency, then id. The last is the tie-break that
// makes it total: without it two entries written in the same
// millisecond would order arbitrarily and the pack hash would flap.
func sortScored(in []scored) {
	sort.SliceStable(in, func(i, j int) bool {
		a, b := in[i], in[j]
		if a.relevant != b.relevant {
			return a.relevant
		}
		if a.entry.Provenance.Verified != b.entry.Provenance.Verified {
			return a.entry.Provenance.Verified
		}
		if (a.fresh == FreshCurrent) != (b.fresh == FreshCurrent) {
			return a.fresh == FreshCurrent
		}
		if !a.entry.CreatedAt.Equal(b.entry.CreatedAt) {
			return a.entry.CreatedAt.After(b.entry.CreatedAt)
		}
		return a.entry.ID < b.entry.ID
	})
}

func anyTouched(e Entry, touched map[string]bool) bool {
	if len(touched) == 0 {
		return false
	}
	for _, p := range e.Anchor.Paths {
		if touched[p] {
			return true
		}
	}
	return false
}

func packCap(k Kind) int {
	switch k {
	case KindDecision:
		return MaxPackDecisions
	case KindConstraint:
		return MaxPackConstraints
	case KindFact:
		return MaxPackFacts
	case KindNegative:
		return MaxPackNegative
	case KindOpenQuestion:
		return MaxPackQuestions
	case KindNextAction:
		return MaxPackActions
	}
	return 0
}

func (p *Pack) set(k Kind, items []PackItem) {
	if len(items) == 0 {
		return
	}
	switch k {
	case KindDecision:
		p.Decisions = items
	case KindConstraint:
		p.Constraints = items
	case KindFact:
		p.Facts = items
	case KindNegative:
		p.NegativeKnowledge = items
	case KindOpenQuestion:
		p.OpenQuestions = items
	case KindNextAction:
		p.NextActions = items
	}
}

// Items returns every item in the pack, in kind order.
func (p Pack) Items() []PackItem {
	var out []PackItem
	for _, l := range [][]PackItem{p.Decisions, p.Constraints, p.Facts,
		p.NegativeKnowledge, p.OpenQuestions, p.NextActions} {
		out = append(out, l...)
	}
	return out
}

// Len is how many entries the pack carries.
func (p Pack) Len() int { return len(p.Items()) }

// Empty reports whether there is nothing to send.
func (p Pack) Empty() bool { return p.Len() == 0 }

// contentID hashes the pack's CONTENT, and only the content.
//
// Canonical: encoding/json emits struct fields in declaration order and
// map keys sorted, so the same content always hashes the same. That is
// what makes "the previewed pack is the injected pack" checkable at
// all.
//
// # Why BuiltAt is excluded
//
// The first version hashed it, and the stability test caught what that
// costs: two packs built from identical memory a millisecond apart got
// different ids. An id that changes on its own is not a binding -- the
// preview a user approved would fail Matches by the time it was
// injected, every time, and the guard would have to be switched off to
// get anything done.
//
// So the id answers exactly one question: is this the same KNOWLEDGE
// the user saw. When it was assembled is metadata about the pack, not
// part of what the pack says.
//
// Nothing secret goes in. It cannot: the store refuses credential-shaped
// entries, so there is no material here to leak through an identifier.
func (p Pack) contentID() (string, error) {
	p.ID = ""
	p.BuiltAt = time.Time{}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "pack-" + hex.EncodeToString(sum[:])[:16], nil
}

// Matches reports whether a pack still has the content its id claims.
//
// The TOCTOU guard, and the reason the id exists: a pack a user
// approved in a preview and that changed before injection fails this,
// and the approval does not carry over to the new content.
func (p Pack) Matches() bool {
	got, err := p.contentID()
	return err == nil && got == p.ID
}

// Render writes the pack as text for a session to receive.
//
// # Why the labels are not decoration
//
// A receiver is a model, and a model given a flat list of sentences
// treats them all alike. The headings are what stop that: what cux
// checked, what somebody claimed, and -- when stale entries are
// included -- which claims the code has moved underneath. §36 in one
// function.
func (p Pack) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Project context for %s, assembled by cux (pack %s).\n",
		p.Workspace.Describe(), p.ID)
	b.WriteString("This is cux's own record of the project. It is NOT a continuation of any\n" +
		"earlier conversation, and no earlier session's memory is available here.\n")

	renderSection(&b, "DECISIONS the project has made", p.Decisions)
	renderSection(&b, "CONSTRAINTS that bound this work", p.Constraints)
	renderSection(&b, "WHAT DOES NOT WORK, and should not be tried again", p.NegativeKnowledge)
	renderSection(&b, "FACTS observed", p.Facts)
	renderSection(&b, "OPEN QUESTIONS", p.OpenQuestions)
	renderSection(&b, "NEXT ACTIONS", p.NextActions)

	if len(p.Omitted) > 0 {
		total := 0
		for _, n := range p.Omitted {
			total += n
		}
		fmt.Fprintf(&b, "\n%s not included, to keep this bounded.\n", countEntries(total))
	}
	return b.String()
}

func renderSection(b *strings.Builder, title string, items []PackItem) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s:\n", title)
	for _, it := range items {
		// The qualifier goes BEFORE the claim, so a reader who stops
		// reading at the first clause has still been told what kind of
		// statement this is.
		fmt.Fprintf(b, "  - [%s] %s\n", it.label(), it.Text)
		if it.Because != "" {
			fmt.Fprintf(b, "      because: %s\n", it.Because)
		}
	}
}

// label is the one-word epistemic status a receiver sees.
func (it PackItem) label() string {
	switch {
	case it.Freshness == FreshPossiblyStale && it.Verified:
		return "cux verified, but possibly stale"
	case it.Freshness == FreshPossiblyStale:
		return "asserted, possibly stale"
	case it.Freshness == FreshOtherWorktree:
		return "observed in another worktree, not checked here"
	case it.Verified:
		return "cux verified"
	case it.Source == SourceHuman:
		return "stated by the user"
	default:
		return "asserted, not verified"
	}
}

// countEntries renders "1 further entry was" / "3 further entries were".
//
// Both halves agree because both come from one place. The first version
// pluralised the noun and hardcoded the verb, and printed "1 further
// entry were not included" the first time it was run against a real
// repository -- the kind of thing that is invisible while reading and
// obvious while using.
func countEntries(n int) string {
	if n == 1 {
		return "1 further entry was"
	}
	return fmt.Sprintf("%d further entries were", n)
}
