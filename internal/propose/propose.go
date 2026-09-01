// Package propose moves a reviewed candidate onto a remote.
//
// # Why its own package
//
// internal/integrate must not depend on a remote (§54): a repository
// with no GitHub still has candidates, verification, review and an
// integration decision. internal/remote must not depend on candidates
// either -- it is a model of branches, pull requests and checks, and
// giving it opinions about reviews would make it un-reusable.
//
// So the bridge lives here, importing both, and neither imports the
// other.
//
// # It performs nothing without being asked
//
// Every function is either a READ or an explicitly named write, and the
// three writes -- push, propose, merge -- are separate calls with
// separate preconditions. Nothing here chains them.
package propose

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/integrate"
	"github.com/yatishgoel/cux/internal/remote"
)

// BranchPrefix is where cux puts its integration branches.
//
// A fixed prefix so ownership is legible: a branch under it was created
// by this flow, and a branch outside it is somebody else's. The 16A
// audit found thirteen pre-existing remote branches, so a name
// collision is not hypothetical.
const BranchPrefix = "cux/candidate/"

// BranchFor names the integration branch for a candidate.
//
// Derived from the candidate id, which is derived from the git facts.
// So two captures of one commit produce one branch, and a different
// commit cannot land on the same name by accident.
func BranchFor(c integrate.Candidate) string {
	id := strings.TrimPrefix(c.ID, "cand-")
	return BranchPrefix + id
}

// OwnedByCux reports whether a branch name is one this flow creates.
//
// §6 and §40: cux does not delete or rewrite branches it does not own,
// and this is the whole test for ownership. Deliberately syntactic --
// a claim based on a naming convention cux controls, rather than on
// guessing from commit metadata.
func OwnedByCux(branch string) bool { return strings.HasPrefix(branch, BranchPrefix) }

// Title is the pull request's title.
//
// # Why it is derived and not generated
//
// §11: an agent that writes its own PR title can write a misleading
// one, and a reviewer scanning a list of pull requests reads titles.
// This takes the objective a human typed, trims it, and adds nothing.
func Title(objective string, c integrate.Candidate) string {
	t := strings.TrimSpace(objective)
	if t == "" {
		t = "integrate " + c.TaskID
	}
	if len(t) > 72 {
		r := []rune(t)
		if len(r) > 72 {
			t = strings.TrimSpace(string(r[:71])) + "…"
		}
	}
	return t
}

// Body renders the pull request body.
//
// Bounded machine facts (§10). No credentials, no transcript, no chain
// of thought, no diff -- the diff is what the pull request already
// shows, and duplicating it into the body would be the one unbounded
// field here.
func Body(objective string, c integrate.Candidate, p integrate.Policy) string {
	var b strings.Builder
	if objective != "" {
		fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(objective))
	}
	fmt.Fprintf(&b, "## What cux verified\n\n")
	fmt.Fprintf(&b, "- candidate `%s`\n", c.ID)
	fmt.Fprintf(&b, "- commit `%s`\n", short(c.Facts.Head))
	fmt.Fprintf(&b, "- against `%s` on `%s`\n", short(c.Facts.MergeBase), c.Facts.Target)
	fmt.Fprintf(&b, "- %d changed file(s)\n", len(c.Facts.ChangedFiles))
	if c.Facts.Dirty {
		fmt.Fprintf(&b, "- **the worktree was dirty at capture**\n")
	}

	vs := c.Verified(p.Checks)
	if len(vs.Fresh) > 0 {
		fmt.Fprintf(&b, "\n### Checks cux ran against `%s`\n\n", short(c.Facts.Head))
		for _, v := range vs.Fresh {
			mark := "❌"
			if v.Passed {
				mark = "✅"
			}
			fmt.Fprintf(&b, "- %s `%s`\n", mark, v.Name)
		}
	}
	rs := c.Reviewed()
	if len(rs.Fresh) > 0 {
		fmt.Fprintf(&b, "\n### Review\n\n")
		for _, r := range rs.Fresh {
			fmt.Fprintf(&b, "- **%s** — %s\n", r.Verdict, r.Reviewer.Describe())
		}
		fmt.Fprintf(&b, "\n%d independent approval(s) of this exact commit.\n", rs.Independent())
	}
	if len(c.Facts.ChangedFiles) > 0 {
		fmt.Fprintf(&b, "\n### Files\n\n")
		for _, f := range c.Facts.ChangedFiles {
			fmt.Fprintf(&b, "- `%s`\n", f)
		}
	}
	fmt.Fprintf(&b, "\n---\nPrepared by cux from candidate `%s`. "+
		"Everything above was read from the repository or recorded when a check ran; "+
		"nothing here is a model's account of what it did.\n", c.ID)
	return b.String()
}

// Plan is what cux would do remotely, without doing any of it.
//
// §44: a dry run that is a separate code path is a dry run that drifts
// from the real one. This is the ONLY thing that decides what the
// remote steps are; the executing functions consume it.
type Plan struct {
	Repo      string
	Candidate string
	HeadSHA   string
	Branch    string
	Target    string
	Title     string
	Body      string

	// BranchState is what the remote has now.
	BranchState remote.BranchRef

	// ExistingPR is the open pull request for this branch, if any.
	ExistingPR *remote.PullRequest

	// Checks are what the remote reports for the candidate's commit.
	Checks remote.Checks

	// Blockers are why the plan cannot proceed. Empty means the next
	// step is available -- not that a merge is.
	Blockers []string

	// NextStep names what would happen if this were executed.
	NextStep Step

	At time.Time
}

// Step is one remote boundary.
type Step string

const (
	StepNothing Step = "nothing"
	StepPush    Step = "push"
	StepOpenPR  Step = "open-pull-request"
	StepAwaitCI Step = "wait-for-ci"
	StepMerge   Step = "merge"
	StepDone    Step = "done"
)

// Build reads the remote and works out what would happen next.
//
// Reads only. Every call in it is a Reader method, so this cannot
// mutate anything even by mistake.
func Build(ctx context.Context, r remote.Reader, slug, objective string, c integrate.Candidate, p integrate.Policy, d integrate.Decision) (Plan, error) {
	pl := Plan{
		Repo: slug, Candidate: c.ID, HeadSHA: c.Facts.Head,
		Branch: BranchFor(c), Target: c.Facts.Target,
		Title: Title(objective, c), Body: Body(objective, c, p),
		At: time.Now().UTC(),
	}
	if c.Facts.Head == "" {
		pl.Blockers = append(pl.Blockers, "the candidate has no commit")
		pl.NextStep = StepNothing
		return pl, nil
	}
	// The local decision comes first. A candidate that is not ready
	// locally does not get a branch on the remote, let alone a pull
	// request -- §23: remote CI success must never erase a failed local
	// required check, and the cheapest way to honour that is to refuse
	// before anything is published.
	for _, b := range d.Blockers {
		pl.Blockers = append(pl.Blockers, b.Detail)
	}

	br, err := r.Branch(ctx, slug, pl.Branch)
	if err != nil {
		return Plan{}, fmt.Errorf("reading %s: %w", pl.Branch, err)
	}
	pl.BranchState = br

	if br.Exists() && br.SHA != c.Facts.Head {
		pl.Blockers = append(pl.Blockers, fmt.Sprintf(
			"%s already exists at %s, which is not this candidate's %s",
			pl.Branch, short(br.SHA), short(c.Facts.Head)))
	}

	pr, err := r.PullRequestFor(ctx, slug, pl.Branch)
	if err != nil {
		return Plan{}, fmt.Errorf("looking for a pull request on %s: %w", pl.Branch, err)
	}
	pl.ExistingPR = pr

	// §14: adopt an existing PR only if every part of its identity
	// matches. A PR on the right branch proposing a different commit is
	// not this candidate's.
	if pr != nil {
		if pr.HeadSHA != c.Facts.Head {
			pl.Blockers = append(pl.Blockers, fmt.Sprintf(
				"#%d proposes %s, not this candidate's %s",
				pr.Number, short(pr.HeadSHA), short(c.Facts.Head)))
		}
		if pr.BaseRef != c.Facts.Target {
			pl.Blockers = append(pl.Blockers, fmt.Sprintf(
				"#%d targets %s, not %s", pr.Number, pr.BaseRef, c.Facts.Target))
		}
	}

	checks, err := r.ChecksFor(ctx, slug, c.Facts.Head)
	if err != nil {
		return Plan{}, fmt.Errorf("reading checks for %s: %w", short(c.Facts.Head), err)
	}
	pl.Checks = checks

	pl.NextStep = nextStep(pl, c, pr, checks)
	return pl, nil
}

func nextStep(pl Plan, c integrate.Candidate, pr *remote.PullRequest, checks remote.Checks) Step {
	if len(pl.Blockers) > 0 {
		return StepNothing
	}
	if pr != nil && pr.State == remote.PRMerged {
		return StepDone
	}
	if !pl.BranchState.Exists() || pl.BranchState.SHA != c.Facts.Head {
		return StepPush
	}
	if pr == nil {
		return StepOpenPR
	}
	if !pr.State.Open() {
		return StepNothing
	}
	if !checks.FreshFor(c.Facts.Head) || len(checks.Runs) == 0 || checks.Pending() {
		return StepAwaitCI
	}
	if len(checks.Failed()) > 0 {
		return StepNothing
	}
	return StepMerge
}

// Describe renders the plan for a human, as a dry run.
func (p Plan) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "candidate %s → %s\n\n", p.Candidate, p.Repo)
	fmt.Fprintf(&b, "  commit    %s\n", short(p.HeadSHA))
	fmt.Fprintf(&b, "  branch    %s", p.Branch)
	switch {
	case !p.BranchState.Exists():
		b.WriteString(" (does not exist; would be created)\n")
	case p.BranchState.SHA == p.HeadSHA:
		b.WriteString(" (already at this commit)\n")
	default:
		fmt.Fprintf(&b, " (exists at %s)\n", short(p.BranchState.SHA))
	}
	fmt.Fprintf(&b, "  target    %s\n", p.Target)
	if p.ExistingPR != nil {
		fmt.Fprintf(&b, "  pr        #%d %s, head %s\n",
			p.ExistingPR.Number, p.ExistingPR.State, short(p.ExistingPR.HeadSHA))
	} else {
		b.WriteString("  pr        none\n")
	}
	fmt.Fprintf(&b, "  checks    %s\n", p.Checks.Describe())

	if len(p.Blockers) > 0 {
		b.WriteString("\n  not proceeding:\n")
		for _, x := range p.Blockers {
			fmt.Fprintf(&b, "    ✗ %s\n", x)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "\n  next step %s\n", p.NextStep)
	switch p.NextStep {
	case StepPush:
		fmt.Fprintf(&b, "    would push %s to %s (needs your approval)\n", short(p.HeadSHA), p.Branch)
	case StepOpenPR:
		fmt.Fprintf(&b, "    would open a pull request %s → %s (needs your approval)\n", p.Branch, p.Target)
		fmt.Fprintf(&b, "    title: %s\n", p.Title)
	case StepAwaitCI:
		b.WriteString("    waiting for the remote's checks on this exact commit\n")
	case StepMerge:
		b.WriteString("    would merge (needs your approval)\n")
	case StepDone:
		b.WriteString("    already merged\n")
	}
	b.WriteString("\n  Nothing above has been done. Each remote step is a separate approval.\n")
	return b.String()
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	if sha == "" {
		return "(none)"
	}
	return sha
}
