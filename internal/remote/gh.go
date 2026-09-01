package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// The GitHub adapter, over the `gh` CLI.
//
// # Why gh and not the HTTP API
//
// §52. Authentication already works through it -- keyring-backed, with
// the token never passing through cux -- and building OAuth or token
// management to avoid a subprocess would add the one thing this project
// most wants to not have: another credential to hold.
//
// # Structured JSON, never prose
//
// Every call asks for --json or hits `gh api`. Nothing here parses
// human-readable output, because that output is not a contract and
// changes between gh releases.
//
// # No response bodies in errors
//
// §42, and #101 is the precedent: the Claude usage source interpolated
// raw response bodies into error strings, which is a disclosure path
// through an error. classify() below maps a failure to a typed error
// and a short reason, and never carries the remote's body.

// GH is the GitHub adapter.
type GH struct {
	// Bin is the gh binary. Empty means "gh" on PATH.
	Bin string

	// Timeout bounds one call.
	Timeout time.Duration
}

// NewGH returns an adapter with sensible bounds.
func NewGH() *GH { return &GH{Timeout: 60 * time.Second} }

var (
	_ Reader = (*GH)(nil)
	_ Writer = (*GH)(nil)
)

func (g *GH) bin() string {
	if g.Bin != "" {
		return g.Bin
	}
	return "gh"
}

// run executes gh and returns stdout.
//
// stderr is captured for classification and NEVER returned to a caller
// verbatim: it is the one place a remote's response body could reach an
// error string.
func (g *GH) run(ctx context.Context, args ...string) ([]byte, error) {
	to := g.Timeout
	if to <= 0 {
		to = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()

	cmd := exec.CommandContext(cctx, g.bin(), args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("%w: %s timed out", ErrNetwork, args[0])
		}
		return nil, classify(stderr.String(), err)
	}
	return out, nil
}

// classify maps gh's failure onto a typed error.
//
// §41: "GitHub failed" is not a diagnosis. The returned error names a
// CATEGORY and a short fixed phrase -- never the remote's own text,
// which may contain anything.
func classify(stderr string, err error) error {
	s := strings.ToLower(stderr)
	switch {
	case strings.Contains(s, "not logged") || strings.Contains(s, "authentication") ||
		strings.Contains(s, "gh auth login"):
		return fmt.Errorf("%w: run `gh auth login`", ErrAuth)
	case strings.Contains(s, "rate limit") || strings.Contains(s, "secondary rate"):
		return fmt.Errorf("%w: wait and try again", ErrRateLimit)
	case strings.Contains(s, "403") || strings.Contains(s, "forbidden") ||
		strings.Contains(s, "must have admin") || strings.Contains(s, "resource not accessible"):
		return fmt.Errorf("%w: this account cannot do that on this repository", ErrPermission)
	case strings.Contains(s, "protected branch") || strings.Contains(s, "required status") ||
		strings.Contains(s, "review required"):
		return fmt.Errorf("%w: the remote refused it", ErrProtected)
	case strings.Contains(s, "404") || strings.Contains(s, "not found") ||
		strings.Contains(s, "could not resolve") ||
		// 422 "No commit found for SHA" -- the ordinary answer for a
		// commit that has not been pushed yet, which is exactly when a
		// dry run is most useful. Absence, not a failure.
		strings.Contains(s, "no commit found for sha"):
		return fmt.Errorf("%w", ErrNotFound)
	case strings.Contains(s, "non-fast-forward") || strings.Contains(s, "stale info") ||
		strings.Contains(s, "rejected"):
		return fmt.Errorf("%w: the branch moved", ErrMoved)
	case strings.Contains(s, "merge conflict") || strings.Contains(s, "not mergeable"):
		return fmt.Errorf("%w", ErrConflict)
	case strings.Contains(s, "dial tcp") || strings.Contains(s, "connection") ||
		strings.Contains(s, "timeout") || strings.Contains(s, "no such host"):
		return fmt.Errorf("%w", ErrNetwork)
	}
	// Unclassified. The exit status, and nothing the remote wrote.
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Errorf("remote: gh exited %d", ee.ExitCode())
	}
	return fmt.Errorf("remote: gh could not run: %v", err)
}

// Repository describes a repository.
func (g *GH) Repository(ctx context.Context, slug string) (Repo, error) {
	out, err := g.run(ctx, "repo", "view", slug, "--json",
		"name,owner,isPrivate,isFork,defaultBranchRef,mergeCommitAllowed,squashMergeAllowed,rebaseMergeAllowed,deleteBranchOnMerge")
	if err != nil {
		return Repo{}, err
	}
	var w struct {
		Name             string                 `json:"name"`
		Owner            struct{ Login string } `json:"owner"`
		IsPrivate        bool                   `json:"isPrivate"`
		IsFork           bool                   `json:"isFork"`
		DefaultBranchRef struct{ Name string }  `json:"defaultBranchRef"`
		MergeCommit      bool                   `json:"mergeCommitAllowed"`
		SquashMerge      bool                   `json:"squashMergeAllowed"`
		RebaseMerge      bool                   `json:"rebaseMergeAllowed"`
		DeleteOnMerge    bool                   `json:"deleteBranchOnMerge"`
	}
	if err := json.Unmarshal(out, &w); err != nil {
		return Repo{}, fmt.Errorf("remote: could not read the repository description: %w", err)
	}
	return Repo{
		Host: "github.com", Owner: w.Owner.Login, Name: w.Name,
		DefaultBranch: w.DefaultBranchRef.Name,
		Squash:        w.SquashMerge, MergeCommit: w.MergeCommit, Rebase: w.RebaseMerge,
		DeleteBranchOnMerge: w.DeleteOnMerge,
		Private:             w.IsPrivate, Fork: w.IsFork,
	}, nil
}

// Branch reads one branch. Absence is an answer, not an error.
func (g *GH) Branch(ctx context.Context, slug, name string) (BranchRef, error) {
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/git/ref/heads/%s", slug, name),
		"--jq", ".object.sha")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return BranchRef{Name: name, ReadAt: time.Now().UTC()}, nil
		}
		return BranchRef{}, err
	}
	return BranchRef{Name: name, SHA: trim(string(out)), ReadAt: time.Now().UTC()}, nil
}

// PullRequestFor finds an open PR for a head branch.
func (g *GH) PullRequestFor(ctx context.Context, slug, headRef string) (*PullRequest, error) {
	out, err := g.run(ctx, "pr", "list", "--repo", slug, "--head", headRef,
		"--state", "open", "--json", "number", "--limit", "5")
	if err != nil {
		return nil, err
	}
	var list []struct{ Number int }
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("remote: could not read the pull request list: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}
	if len(list) > 1 {
		// §14: more than one is a situation for a person, not something
		// to pick from.
		return nil, fmt.Errorf("remote: %d open pull requests already propose %s; "+
			"cux will not choose between them", len(list), headRef)
	}
	pr, err := g.PullRequest(ctx, slug, list[0].Number)
	if err != nil {
		return nil, err
	}
	return &pr, nil
}

// PullRequest reads one by number.
func (g *GH) PullRequest(ctx context.Context, slug string, number int) (PullRequest, error) {
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/pulls/%d", slug, number))
	if err != nil {
		return PullRequest{}, err
	}
	var w struct {
		Number    int    `json:"number"`
		HTMLURL   string `json:"html_url"`
		State     string `json:"state"`
		Draft     bool   `json:"draft"`
		Merged    bool   `json:"merged"`
		MergeSHA  string `json:"merge_commit_sha"`
		Mergeable *bool  `json:"mergeable"`
		Head      struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(out, &w); err != nil {
		return PullRequest{}, fmt.Errorf("remote: could not read pull request %d: %w", number, err)
	}
	state := PRState(w.State)
	if w.Merged {
		state = PRMerged
	}
	return PullRequest{
		Number: w.Number, URL: w.HTMLURL, State: state, Draft: w.Draft,
		HeadSHA: w.Head.SHA, HeadRef: w.Head.Ref,
		BaseRef: w.Base.Ref, BaseSHA: w.Base.SHA,
		Merged: w.Merged, MergeCommitSHA: w.MergeSHA, Mergeable: w.Mergeable,
		ReadAt: time.Now().UTC(),
	}, nil
}

// ChecksFor reads the checks for one exact commit.
//
// # check-runs, not the combined status
//
// The 16A audit found this repository publishes check-runs and nothing
// publishes commit statuses -- so the combined-status endpoint reports
// "pending" with zero entries for a commit whose CI finished
// successfully. An adapter reading that would wait forever.
//
// Commit statuses are read too, because a different repository may use
// them, and merged in. An empty combined status contributes nothing
// rather than a pending.
func (g *GH) ChecksFor(ctx context.Context, slug, sha string) (Checks, error) {
	if sha == "" {
		return Checks{}, errors.New("remote: cannot read checks without a commit")
	}
	c := Checks{SHA: sha, ReadAt: time.Now().UTC()}

	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/commits/%s/check-runs", slug, sha),
		"--paginate")
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The remote does not have this commit. That is the normal
			// state before a push, and "no checks" is the honest
			// answer -- reporting an error here would make the dry run
			// impossible at the one moment somebody most wants it.
			//
			// Not the same as "the checks passed": Checks with no runs
			// never reaches merge, because propose.nextStep requires
			// at least one.
			return c, nil
		}
		return Checks{}, err
	}
	var runs struct {
		CheckRuns []struct {
			Name        string                `json:"name"`
			Status      string                `json:"status"`
			Conclusion  string                `json:"conclusion"`
			HTMLURL     string                `json:"html_url"`
			CompletedAt string                `json:"completed_at"`
			App         struct{ Slug string } `json:"app"`
		} `json:"check_runs"`
	}
	if err := json.Unmarshal(out, &runs); err != nil {
		return Checks{}, fmt.Errorf("remote: could not read check runs: %w", err)
	}
	for _, r := range runs.CheckRuns {
		ck := Check{Name: r.Name, SHA: sha, App: r.App.Slug, URL: r.HTMLURL,
			Conclusion: conclusionOf(r.Status, r.Conclusion)}
		if t, perr := time.Parse(time.RFC3339, r.CompletedAt); perr == nil {
			ck.CompletedAt = t
		}
		c.Runs = append(c.Runs, ck)
	}

	// Commit statuses, for remotes that use them. An empty list adds
	// nothing -- notably NOT a pending, which is what the combined
	// endpoint's own `state` field would have said.
	sout, serr := g.run(ctx, "api", fmt.Sprintf("repos/%s/commits/%s/status", slug, sha))
	if serr == nil {
		var st struct {
			Statuses []struct {
				Context   string `json:"context"`
				State     string `json:"state"`
				TargetURL string `json:"target_url"`
			} `json:"statuses"`
		}
		if json.Unmarshal(sout, &st) == nil {
			for _, s := range st.Statuses {
				c.Runs = append(c.Runs, Check{
					Name: s.Context, SHA: sha, URL: s.TargetURL,
					Conclusion: statusConclusion(s.State),
				})
			}
		}
	}

	// Required checks. Unreadable on this repository -- the protection
	// endpoint 403s on a private repository on this plan -- and
	// RequirementsKnown stays false, which blocks rather than assuming.
	rout, rerr := g.run(ctx, "api",
		fmt.Sprintf("repos/%s/branches/%s/protection/required_status_checks", slug, "main"),
		"--jq", ".contexts[]?")
	if rerr == nil {
		for _, line := range strings.Split(trim(string(rout)), "\n") {
			if line = trim(line); line != "" {
				c.Required = append(c.Required, line)
			}
		}
		c.RequirementsKnown = true
	}
	return c, nil
}

func conclusionOf(status, conclusion string) CheckConclusion {
	if status != "completed" {
		return CheckPending
	}
	switch conclusion {
	case "success":
		return CheckSuccess
	case "failure", "timed_out", "action_required", "startup_failure":
		return CheckFailure
	case "cancelled", "stale":
		return CheckCancelled
	case "skipped":
		return CheckSkipped
	case "neutral":
		return CheckNeutral
	}
	// An unfamiliar conclusion is treated as pending rather than as a
	// pass. A future GitHub adding one must not silently satisfy a
	// merge gate.
	return CheckPending
}

func statusConclusion(state string) CheckConclusion {
	switch state {
	case "success":
		return CheckSuccess
	case "failure", "error":
		return CheckFailure
	}
	return CheckPending
}

// PushBranch publishes a commit.
//
// git, not gh: this is a local repository operation and gh has no verb
// for it. The refspec names the exact SHA, so nothing symbolic can move
// between the decision and the push.
func (g *GH) PushBranch(ctx context.Context, p PushRequest) (BranchRef, error) {
	if err := guardPush(p); err != nil {
		return BranchRef{}, err
	}
	to := g.Timeout
	if to <= 0 {
		to = 60 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()

	cmd := exec.CommandContext(cctx, "git", pushArgs(p)...)
	cmd.Dir = p.Dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return BranchRef{}, fmt.Errorf("%w: the push timed out", ErrNetwork)
		}
		return BranchRef{}, classify(stderr.String(), err)
	}
	return BranchRef{Name: p.Branch, SHA: p.SHA, ReadAt: time.Now().UTC()}, nil
}

// CreatePullRequest opens a proposal.
func (g *GH) CreatePullRequest(ctx context.Context, p PRRequest) (PullRequest, error) {
	args := []string{"pr", "create", "--repo", p.Slug,
		"--head", p.HeadRef, "--base", p.BaseRef,
		"--title", p.Title, "--body", p.Body}
	if p.Draft {
		args = append(args, "--draft")
	}
	out, err := g.run(ctx, args...)
	if err != nil {
		return PullRequest{}, err
	}
	// gh prints the URL. The number is the last path segment, and the
	// PR is then READ BACK rather than assembled from what was sent --
	// so HeadSHA comes from the remote, which is the only version that
	// matters.
	url := trim(string(out))
	i := strings.LastIndex(url, "/")
	if i < 0 {
		return PullRequest{}, fmt.Errorf("remote: could not tell which pull request was created")
	}
	n, cerr := strconv.Atoi(trim(url[i+1:]))
	if cerr != nil {
		return PullRequest{}, fmt.Errorf("remote: could not tell which pull request was created")
	}
	return g.PullRequest(ctx, p.Slug, n)
}

// Merge combines a pull request into its base.
//
// No --admin. §31: the authenticated user has it on this repository,
// which is exactly why it must not be an ordinary path -- a protected
// branch refusing a merge is information, and bypassing it converts
// that information into silence.
func (g *GH) Merge(ctx context.Context, m MergeRequest) (PullRequest, error) {
	if !m.Method.Valid() {
		return PullRequest{}, fmt.Errorf("%w: %q", ErrUnsupported, m.Method)
	}
	args := []string{"pr", "merge", strconv.Itoa(m.Number), "--repo", m.Slug}
	switch m.Method {
	case Squash:
		args = append(args, "--squash")
	case MergeCommit:
		args = append(args, "--merge")
	case Rebase:
		args = append(args, "--rebase")
	}
	if m.ExpectedHead != "" {
		// gh refuses if the head has moved, which is the same check cux
		// makes -- belt and braces, and the remote's version is
		// authoritative at the moment of the merge.
		args = append(args, "--match-head-commit", m.ExpectedHead)
	}
	if m.DeleteBranch {
		args = append(args, "--delete-branch")
	}
	if _, err := g.run(ctx, args...); err != nil {
		return PullRequest{}, err
	}
	return g.PullRequest(ctx, m.Slug, m.Number)
}

// pushArgs builds the git command for one push.
//
// # Its own function because the arguments ARE the safety property
//
// A bare --force rewrites whatever is there. --force-with-lease naming
// the expected SHA is refused by git when the remote moved, which is
// the same guarantee cux checks itself -- and having both means a race
// between cux's read and its push is caught by git even though cux
// could not see it.
//
// Inline, none of that was testable: a sabotage replacing the lease
// with a bare --force survived the whole suite, because every test used
// the fake remote and never reached these strings.
func pushArgs(p PushRequest) []string {
	args := []string{"push", "origin", p.SHA + ":refs/heads/" + p.Branch}
	if p.ExpectedOld != "" {
		// A lease, never a bare force. §4: force-with-lease must not
		// become casual history rewriting, and the lease is what keeps
		// it from being one.
		args = append(args, "--force-with-lease=refs/heads/"+p.Branch+":"+p.ExpectedOld)
	}
	return args
}
