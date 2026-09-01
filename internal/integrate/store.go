package integrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/redact"
	"github.com/yatishgoel/cux/internal/work"
)

// StoreVersion is the on-disk format, refused rather than guessed at.
const StoreVersion = 1

// MutateTimeout matches every other lock user.
const MutateTimeout = 10 * time.Second

var (
	ErrVersion   = errors.New("integrate: unrecognised store version")
	ErrCorrupt   = errors.New("integrate: the store could not be read")
	ErrNoProject = errors.New("integrate: no project")
	ErrNotFound  = errors.New("integrate: no such candidate")
	ErrFull      = errors.New("integrate: this project has too many candidates")
	ErrStale     = errors.New("integrate: the candidate changed since you read it")
)

// Doc is one project's integration state.
type Doc struct {
	Version    int             `json:"version"`
	Project    work.ProjectKey `json:"project"`
	Candidates []Candidate     `json:"candidates"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

// Store is one project's candidates on disk.
type Store struct {
	ws      work.WorkspaceRef
	project work.ProjectKey
	dir     string
	file    string
	lock    string
}

// Open prepares access to a project's candidates.
func Open(ws work.WorkspaceRef) (*Store, error) {
	if ws.ID == "" {
		return nil, ErrNoProject
	}
	project := work.ProjectID(ws)
	dir, err := paths.WorkspaceMemoryDir(project)
	if err != nil {
		return nil, err
	}
	file, err := paths.WorkspaceCandidateFile(project)
	if err != nil {
		return nil, err
	}
	lk, err := paths.WorkspaceMemoryLockFile(project)
	if err != nil {
		return nil, err
	}
	return &Store{ws: ws, project: project, dir: dir, file: file, lock: lk}, nil
}

// OpenFor prepares access for the project containing dir.
func OpenFor(dir string) (*Store, error) { return Open(work.Workspace(dir)) }

func (s *Store) Workspace() work.WorkspaceRef { return s.ws }
func (s *Store) Project() work.ProjectKey     { return s.project }

// Read loads the store without the lock.
func (s *Store) Read() (Doc, error) {
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return Doc{Version: StoreVersion, Project: s.project}, nil
	}
	if err != nil {
		return Doc{}, fmt.Errorf("integrate: read %s: %w", s.file, err)
	}
	return decode(b, s.file)
}

func decode(b []byte, path string) (Doc, error) {
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (left alone)", ErrCorrupt, path, err)
	}
	if probe.Version != StoreVersion {
		return Doc{}, fmt.Errorf("%w: %s is version %d, this cux understands %d (left alone)",
			ErrVersion, path, probe.Version, StoreVersion)
	}
	var d Doc
	if err := json.Unmarshal(b, &d); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (left alone)", ErrCorrupt, path, err)
	}
	return d, nil
}

// Update performs a locked read-modify-write.
func (s *Store) Update(fn func(*Doc) error) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("integrate: create %s: %w", s.dir, err)
	}
	lk, err := lockfile.Acquire(s.lock, MutateTimeout)
	if err != nil {
		return fmt.Errorf("integrate: acquire lock: %w", err)
	}
	defer lk.Unlock() //nolint:errcheck

	doc, err := s.Read()
	if err != nil {
		return err
	}
	if err := fn(&doc); err != nil {
		return err
	}
	doc.Version = StoreVersion
	doc.Project = s.project
	doc.UpdatedAt = time.Now().UTC()
	if len(doc.Candidates) > MaxCandidates {
		return fmt.Errorf("%w: %d candidates, limit %d", ErrFull, len(doc.Candidates), MaxCandidates)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("integrate: encode: %w", err)
	}
	return atomicfile.Write(s.file, append(data, '\n'), 0o600)
}

// CaptureOptions says what to capture.
type CaptureOptions struct {
	// TaskID is the task whose work this is.
	TaskID string

	// Author is the session that produced it.
	Author provider.SessionRef

	// Dir is the worktree the work happened in.
	Dir string

	// Target is the branch this is meant to land on. Required: a
	// candidate with no target is not a proposal, and guessing "main"
	// for a repository that uses something else would be inventing a
	// fact (§7).
	Target string

	// Base is the commit the work started from. Optional -- when empty,
	// the merge base with the target is used, which is the right answer
	// for a branch and the honest one for anything else.
	Base string

	// Summary is the author's own account. Asserted, and labelled.
	Summary string
}

// Capture reads the repository and records an immutable candidate.
//
// # This is the only way a Candidate comes into existence
//
// The 15A audit found task.Result's factual fields were whatever the
// caller passed, including a Verified boolean it set itself. There is
// no equivalent here: GitFacts is filled from git by this function, and
// no exported constructor takes one. A caller can lie in Summary, which
// is labelled asserted and rendered as such.
func (s *Store) Capture(opt CaptureOptions) (Candidate, error) {
	if opt.TaskID == "" {
		return Candidate{}, errors.New("integrate: a candidate must name its task")
	}
	if opt.Target == "" {
		return Candidate{}, errors.New("integrate: a candidate must name the branch it " +
			"is meant to land on; cux will not guess one")
	}
	opt.Summary = trim(opt.Summary)
	if found := redact.ScanJoin(opt.Summary); found != "" {
		return Candidate{}, fmt.Errorf("%w: the summary looks like it contains %s",
			ErrCredential, found)
	}
	if len(opt.Summary) > MaxSummary {
		return Candidate{}, fmt.Errorf("%w: summary is %d characters, limit %d",
			ErrTooLarge, len(opt.Summary), MaxSummary)
	}

	facts := captureFacts(opt)

	// A target that does not resolve is not a target.
	//
	// Found by running this: a repository whose default branch was
	// `master` accepted `--target main` and produced a candidate with
	// no merge base, no changed files and nothing a reviewer could
	// look at -- which would then have been judged, and every emptiness
	// would have read as "a small change".
	//
	// §7 says a candidate must know its target. Refusing here is the
	// difference between knowing it and having been told a string.
	if facts.Head != "" && facts.TargetAt == "" {
		return Candidate{}, fmt.Errorf("integrate: this repository has no %q to integrate "+
			"into. If it is a remote branch, fetch it first; if the branch is called "+
			"something else, say so with --target", opt.Target)
	}

	now := time.Now().UTC()
	c := Candidate{
		ID:        computeID(s.project, opt.TaskID, facts),
		Project:   s.project,
		TaskID:    opt.TaskID,
		Author:    opt.Author,
		Facts:     facts,
		Summary:   opt.Summary,
		Stage:     StageCaptured,
		Version:   1,
		CreatedAt: now, UpdatedAt: now,
	}
	c.record(EventCaptured, opt.Author, short(facts.Head), now)
	if err := c.check(); err != nil {
		return Candidate{}, err
	}

	err := s.Update(func(d *Doc) error {
		// Generations, and supersession. §43: one task, many
		// candidates, and the earlier ones stay exactly as they were.
		var latest *Candidate
		for i := range d.Candidates {
			if d.Candidates[i].ID == c.ID {
				// The same work captured twice is the same candidate.
				// Returning the existing one keeps identity meaningful
				// and avoids two records claiming one commit.
				c = d.Candidates[i]
				return nil
			}
			if d.Candidates[i].TaskID != opt.TaskID {
				continue
			}
			if latest == nil || d.Candidates[i].Generation > latest.Generation {
				latest = &d.Candidates[i]
			}
		}
		if latest != nil {
			c.Generation = latest.Generation + 1
			c.Supersedes = latest.ID
			if !latest.Stage.Closed() {
				latest.Stage = StageSuperseded
				latest.UpdatedAt = now
				latest.Version++
				latest.record(EventSuperseded, opt.Author, "superseded by "+c.ID, now)
			}
		} else {
			c.Generation = 1
		}
		if len(d.Candidates) >= MaxCandidates {
			return fmt.Errorf("%w: %d candidates", ErrFull, len(d.Candidates))
		}
		d.Candidates = append(d.Candidates, c)
		return nil
	})
	if err != nil {
		return Candidate{}, err
	}
	return c, nil
}

// captureFacts reads git. Nothing else fills a GitFacts.
func captureFacts(opt CaptureOptions) GitFacts {
	dir := opt.Dir
	f := GitFacts{Target: opt.Target, CapturedAt: time.Now().UTC()}
	ws := work.Workspace(dir)
	if !ws.Git {
		return f
	}
	f.Worktree = ws.Root
	if ws.Worktree != "" {
		f.Worktree = ws.Worktree
	}
	head, branch := work.Head(dir)
	f.Head, f.Branch = head, branch
	f.TargetAt = work.RevParse(dir, opt.Target)

	if opt.Base != "" {
		f.Base = work.RevParse(dir, opt.Base)
	}
	if f.TargetAt != "" && f.Head != "" {
		f.MergeBase = work.MergeBase(dir, f.Head, f.TargetAt)
	}
	if f.Base == "" {
		// No explicit base: the merge base is what the diff is really
		// against, and saying so beats inventing one.
		f.Base = f.MergeBase
	}

	status := work.StatusLines(dir)
	f.Dirty = len(status) > 0
	for _, line := range status {
		if len(line) > 3 {
			f.DirtyPaths = append(f.DirtyPaths, line[3:])
		}
	}
	f.DirtyPaths = bound(sortedCopy(f.DirtyPaths), MaxDirtyPaths)

	if f.MergeBase != "" && f.Head != "" {
		f.ChangedFiles = bound(sortedCopy(work.ChangedBetween(dir, f.MergeBase, f.Head)), MaxChangedFiles)
		f.Commits = bound(work.CommitsBetween(dir, f.MergeBase, f.Head), MaxCommits)
	}
	return f
}

// Get returns one candidate.
func (s *Store) Get(id string) (Candidate, error) {
	d, err := s.Read()
	if err != nil {
		return Candidate{}, err
	}
	for _, c := range d.Candidates {
		if c.ID == id {
			return c, nil
		}
	}
	return Candidate{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// List returns every candidate, newest first.
func (s *Store) List() ([]Candidate, error) {
	d, err := s.Read()
	if err != nil {
		return nil, err
	}
	out := append([]Candidate(nil), d.Candidates...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// ForTask returns a task's candidates, oldest generation first.
func (s *Store) ForTask(taskID string) ([]Candidate, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, c := range all {
		if c.TaskID == taskID {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Generation < out[j].Generation })
	return out, nil
}

// mutate applies fn to one candidate under the lock, with CAS.
func (s *Store) mutate(id string, expect int, fn func(*Candidate) error) (Candidate, error) {
	var out Candidate
	err := s.Update(func(d *Doc) error {
		for i := range d.Candidates {
			if d.Candidates[i].ID != id {
				continue
			}
			c := &d.Candidates[i]
			if expect != 0 && c.Version != expect {
				return fmt.Errorf("%w: you read version %d, the store holds %d",
					ErrStale, expect, c.Version)
			}
			if err := fn(c); err != nil {
				return err
			}
			c.Version++
			c.UpdatedAt = time.Now().UTC()
			if err := c.check(); err != nil {
				return err
			}
			out = *c
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	})
	if err != nil {
		return Candidate{}, err
	}
	return out, nil
}
