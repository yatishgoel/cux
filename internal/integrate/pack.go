package integrate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// What a reviewer is given.
//
// # Bounded, and hashed
//
// §18: the objective, the SHAs, the changed paths, a bounded diff, the
// project's own constraints and negative knowledge, and what the checks
// said. No source-session transcript, no chain of thought -- the same
// hard rule as everywhere else, and there is nowhere in these types to
// put either.
//
// Hashed for the same reason a MemoryPack is: what a user approves
// sending and what actually goes must be the same bytes, and an id that
// changes with the content is how that is checkable.
//
// # The diff is the sensitive part
//
// §19. Everything else here is metadata; the diff is the project's
// source code. When a review crosses vendors, THAT is what leaves, and
// ReviewPack.Bytes exists so an approval prompt can say how much.

// MaxDiffBytes bounds what a reviewer is sent.
//
// Generous enough for a real change, small enough that nobody
// accidentally ships a repository. A truncated diff is REPORTED, never
// silently cut -- a reviewer approving code it never saw is the failure
// this phase is arranged around.
const MaxDiffBytes = 200_000

// ReviewPack is one bounded review request.
type ReviewPack struct {
	// ID is a content hash. Binds a preview to what is sent.
	ID string `json:"id"`

	CandidateID string          `json:"candidateId"`
	Project     work.ProjectKey `json:"project"`

	// Head, Base and Target are what is being proposed.
	Head   string `json:"head"`
	Base   string `json:"base"`
	Target string `json:"target"`

	// Author is who wrote it, so a reviewer can be checked against it.
	Author provider.SessionRef `json:"author"`

	// Objective is the task's title. Asserted -- a human wrote it.
	Objective string `json:"objective,omitempty"`

	// Summary is the author's account. Asserted, and labelled.
	Summary string `json:"summary,omitempty"`

	// ChangedFiles are paths, machine-captured.
	ChangedFiles []string `json:"changedFiles,omitempty"`

	// Diff is the change itself, bounded.
	Diff string `json:"diff,omitempty"`

	// DiffTruncated says the reviewer is NOT seeing everything.
	DiffTruncated bool `json:"diffTruncated,omitempty"`

	// Checks is what verification found, so a reviewer is not guessing
	// whether the tests pass.
	Checks []string `json:"checks,omitempty"`

	// Memory is the project's standing knowledge: constraints, what
	// does not work, decisions. A reviewer who does not know the
	// project decided against an approach will approve it.
	Memory *memory.Pack `json:"memory,omitempty"`

	BuiltAt time.Time `json:"builtAt"`
}

// Bytes is how much leaves cux if this pack is sent.
//
// For an approval prompt: "12 KB of diff across 4 files" is something a
// person can weigh, and "a review pack" is not.
func (p ReviewPack) Bytes() int {
	n := len(p.Diff) + len(p.Summary) + len(p.Objective)
	for _, f := range p.ChangedFiles {
		n += len(f)
	}
	if p.Memory != nil {
		n += len(p.Memory.Render())
	}
	return n
}

// contentID hashes the pack's content, excluding the id and the build
// time.
//
// BuiltAt is excluded for the reason the memory pack learned: an id
// that changes on its own can never match an approval given a moment
// earlier, and a guard that always fires gets switched off.
func (p ReviewPack) contentID() (string, error) {
	p.ID = ""
	p.BuiltAt = time.Time{}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "rp-" + hex.EncodeToString(sum[:])[:16], nil
}

// Matches reports whether a pack still has the content its id claims.
func (p ReviewPack) Matches() bool {
	got, err := p.contentID()
	return err == nil && got == p.ID
}

// BuildReviewPack assembles what a reviewer needs.
//
// dir must be a checkout that HAS the candidate's commits -- ordinarily
// the reviewer's own detached worktree, never the author's.
func BuildReviewPack(dir string, c Candidate, objective string, mem *memory.Pack, checks []Verification) (ReviewPack, error) {
	p := ReviewPack{
		CandidateID: c.ID, Project: c.Project,
		Head: c.Facts.Head, Base: c.Facts.MergeBase, Target: c.Facts.Target,
		Author: c.Author, Objective: trim(objective), Summary: c.Summary,
		ChangedFiles: c.Facts.ChangedFiles,
		Memory:       mem,
		BuiltAt:      time.Now().UTC(),
	}
	if p.Base == "" {
		p.Base = c.Facts.Base
	}
	if p.Base != "" && p.Head != "" {
		p.Diff, p.DiffTruncated = work.Diff(dir, p.Base, p.Head, MaxDiffBytes)
	}
	for _, v := range checks {
		p.Checks = append(p.Checks, v.Describe())
	}
	id, err := p.contentID()
	if err != nil {
		return ReviewPack{}, err
	}
	p.ID = id
	return p, nil
}

// Render writes the pack as text for a reviewer.
//
// # The labels are the point
//
// A reviewer is a model, and a model given a flat document treats every
// sentence alike. The headings say which parts cux read from git and
// which parts somebody claimed -- and the last line says the reviewer
// may not change anything, because §21 makes review read-only and a
// model told nothing will try to fix what it finds.
func (p ReviewPack) Render() string {
	var b strings.Builder
	fmt.Fprintf(&b, "CODE REVIEW REQUEST (pack %s)\n\n", p.ID)
	b.WriteString("You are reviewing a change cux captured. You did not write it and you\n")
	b.WriteString("have not seen the conversation that produced it.\n\n")

	fmt.Fprintf(&b, "VERIFIED by cux, from the repository:\n")
	fmt.Fprintf(&b, "  commit    %s\n", short(p.Head))
	fmt.Fprintf(&b, "  against   %s (%s)\n", short(p.Base), p.Target)
	fmt.Fprintf(&b, "  files     %d changed\n", len(p.ChangedFiles))
	for _, f := range bound(p.ChangedFiles, 40) {
		fmt.Fprintf(&b, "    %s\n", f)
	}
	if n := len(p.ChangedFiles); n > 40 {
		fmt.Fprintf(&b, "    … and %d more\n", n-40)
	}
	if len(p.Checks) > 0 {
		b.WriteString("\n  checks cux ran against this exact commit:\n")
		for _, c := range p.Checks {
			fmt.Fprintf(&b, "    %s\n", c)
		}
	}

	if p.Objective != "" || p.Summary != "" {
		b.WriteString("\nASSERTED, and not verified:\n")
		if p.Objective != "" {
			fmt.Fprintf(&b, "  objective %s\n", p.Objective)
		}
		if p.Summary != "" {
			fmt.Fprintf(&b, "  author    %s\n", p.Summary)
		}
	}

	if p.Memory != nil && !p.Memory.Empty() {
		b.WriteString("\nWHAT THE PROJECT ALREADY KNOWS:\n")
		for _, line := range strings.Split(strings.TrimRight(p.Memory.Render(), "\n"), "\n") {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}

	if p.Diff != "" {
		b.WriteString("\nDIFF:\n")
		b.WriteString(p.Diff)
		if p.DiffTruncated {
			b.WriteString("\n\n[TRUNCATED — you are not seeing the whole change. Say so in your\n" +
				"review rather than approving what you could not read.]\n")
		}
	}

	b.WriteString("\nYou are a READ-ONLY reviewer. Do not edit, commit, push or run anything\n")
	b.WriteString("that changes this checkout. If something needs changing, say what and\n")
	b.WriteString("why; somebody else will make the change.\n")
	return b.String()
}
