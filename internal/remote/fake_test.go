package remote

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// A deterministic fake remote.
//
// §50: no test depends on live GitHub. The live run is acceptance, and
// everything that must be true under a race, a permission failure or a
// branch that moves mid-flight is proved here, where the timing is the
// test's to choose.
//
// It also records every write, so a test can assert that a dry run or a
// refused precondition mutated NOTHING -- which is not observable from
// the return value alone.
type fakeRemote struct {
	mu sync.Mutex

	repo     Repo
	branches map[string]string // name → sha
	prs      map[int]*PullRequest
	checks   map[string]Checks // sha → checks
	nextPR   int

	// writes records what was attempted, in order.
	writes []string

	// beforePush, beforeMerge run inside the call, so a test can move
	// the remote between a read and a write.
	beforePush  func(f *fakeRemote)
	beforeMerge func(f *fakeRemote)

	// failWith, when set, is returned by the next write.
	failWith error
}

func newFake() *fakeRemote {
	return &fakeRemote{
		repo: Repo{Host: "github.com", Owner: "acme", Name: "demo",
			DefaultBranch: "main", Squash: true, MergeCommit: true, Rebase: true},
		branches: map[string]string{"main": "base0000000000000000000000000000000000000"},
		prs:      map[int]*PullRequest{},
		checks:   map[string]Checks{},
		nextPR:   1,
	}
}

func (f *fakeRemote) Repository(_ context.Context, _ string) (Repo, error) {
	return f.repo, nil
}

func (f *fakeRemote) Branch(_ context.Context, _, name string) (BranchRef, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return BranchRef{Name: name, SHA: f.branches[name], ReadAt: time.Now()}, nil
}

func (f *fakeRemote) PullRequestFor(_ context.Context, _, headRef string) (*PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, pr := range f.prs {
		if pr.HeadRef == headRef && pr.State == PROpen {
			c := *pr
			return &c, nil
		}
	}
	return nil, nil
}

func (f *fakeRemote) PullRequest(_ context.Context, _ string, n int) (PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[n]
	if !ok {
		return PullRequest{}, fmt.Errorf("%w: pull request %d", ErrNotFound, n)
	}
	c := *pr
	c.ReadAt = time.Now()
	return c, nil
}

func (f *fakeRemote) ChecksFor(_ context.Context, _, sha string) (Checks, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.checks[sha]
	if !ok {
		return Checks{SHA: sha, ReadAt: time.Now()}, nil
	}
	c.SHA = sha
	c.ReadAt = time.Now()
	return c, nil
}

func (f *fakeRemote) PushBranch(_ context.Context, p PushRequest) (BranchRef, error) {
	if f.beforePush != nil {
		f.beforePush(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, "push "+p.Branch+"="+p.SHA)
	if f.failWith != nil {
		err := f.failWith
		f.failWith = nil
		return BranchRef{}, err
	}
	f.branches[p.Branch] = p.SHA
	return BranchRef{Name: p.Branch, SHA: p.SHA, ReadAt: time.Now()}, nil
}

func (f *fakeRemote) CreatePullRequest(_ context.Context, p PRRequest) (PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, "pr "+p.HeadRef+"→"+p.BaseRef)
	if f.failWith != nil {
		err := f.failWith
		f.failWith = nil
		return PullRequest{}, err
	}
	n := f.nextPR
	f.nextPR++
	pr := &PullRequest{
		Number: n, URL: fmt.Sprintf("https://example.test/pr/%d", n),
		HeadSHA: f.branches[p.HeadRef], HeadRef: p.HeadRef,
		BaseRef: p.BaseRef, BaseSHA: f.branches[p.BaseRef],
		State: PROpen, Draft: p.Draft,
	}
	f.prs[n] = pr
	c := *pr
	return c, nil
}

func (f *fakeRemote) Merge(_ context.Context, m MergeRequest) (PullRequest, error) {
	if f.beforeMerge != nil {
		f.beforeMerge(f)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, fmt.Sprintf("merge %d %s", m.Number, m.Method))
	if f.failWith != nil {
		err := f.failWith
		f.failWith = nil
		return PullRequest{}, err
	}
	pr, ok := f.prs[m.Number]
	if !ok {
		return PullRequest{}, fmt.Errorf("%w: pull request %d", ErrNotFound, m.Number)
	}
	if m.ExpectedHead != "" && pr.HeadSHA != m.ExpectedHead {
		return PullRequest{}, fmt.Errorf("%w: head is %s", ErrMoved, pr.HeadSHA)
	}
	// A squash produces a NEW commit, as the real remote does.
	merged := "merged" + pr.HeadSHA[:10]
	if m.Method == MergeCommit {
		merged = pr.HeadSHA
	}
	pr.State, pr.Merged, pr.MergeCommitSHA = PRMerged, true, merged
	f.branches[pr.BaseRef] = merged
	if m.DeleteBranch {
		delete(f.branches, pr.HeadRef)
	}
	c := *pr
	return c, nil
}

// setBranch moves a branch, as somebody else would.
func (f *fakeRemote) setBranch(name, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches[name] = sha
}

func (f *fakeRemote) setChecks(sha string, c Checks) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks[sha] = c
}

func (f *fakeRemote) wrote() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...)
}

const (
	candSHA  = "cand1111111111111111111111111111111111111"
	otherSHA = "othr2222222222222222222222222222222222222"
	baseSHA  = "base0000000000000000000000000000000000000"
)

func passing(sha string, names ...string) Checks {
	c := Checks{SHA: sha}
	for _, n := range names {
		c.Runs = append(c.Runs, Check{Name: n, SHA: sha, Conclusion: CheckSuccess, App: "github-actions"})
	}
	return c
}
