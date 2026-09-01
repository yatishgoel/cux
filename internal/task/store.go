package task

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/redact"
	"github.com/yatishgoel/cux/internal/work"
)

// StoreVersion is the on-disk format, refused rather than guessed at
// when unrecognised -- following codexstore and memory, and not
// following the four stores in this tree that shipped without one.
const StoreVersion = 1

// MutateTimeout is how long a write waits for the project's lock.
const MutateTimeout = 10 * time.Second

var (
	ErrVersion    = errors.New("task: unrecognised store version")
	ErrCorrupt    = errors.New("task: the store could not be read")
	ErrNoProject  = errors.New("task: no project")
	ErrNotFound   = errors.New("task: no such task")
	ErrFull       = errors.New("task: this project has too many tasks")
	ErrCredential = errors.New("task: refusing to store a credential")

	// ErrStale means the caller acted on a version somebody has since
	// replaced. §56: the operation FAILS rather than overwriting.
	ErrStale = errors.New("task: the task changed since you read it")

	// ErrOwned means somebody else holds the task.
	ErrOwned = errors.New("task: already owned")
)

// Doc is one project's task state, as stored.
type Doc struct {
	Version int             `json:"version"`
	Project work.ProjectKey `json:"project"`
	Tasks   []Task          `json:"tasks"`

	// Workspaces is the execution-workspace lease table.
	//
	// Here rather than in its own file because a claim and the
	// workspace lease it needs must land together or not at all: a task
	// that is Running while another task holds its checkout is exactly
	// the two-writers state §27 refuses.
	Workspaces []WorkspaceLease `json:"workspaces,omitempty"`

	UpdatedAt time.Time `json:"updatedAt"`
}

// WorkspaceLease records that one task holds one execution workspace
// for writing.
type WorkspaceLease struct {
	// Path is the canonical execution workspace: a worktree, or the
	// checkout root.
	Path string `json:"path"`

	// TaskID is the single writer.
	TaskID string `json:"taskId"`

	// Session is who is running there.
	Session provider.SessionRef `json:"session,omitempty"`

	At time.Time `json:"at"`
}

// Store is one project's task state on disk.
type Store struct {
	ws      work.WorkspaceRef
	project work.ProjectKey
	dir     string
	file    string
	lock    string
}

// Open prepares access to a project's tasks.
//
// Creates nothing. Keyed by work.ProjectID for the same reason memory
// is: two worktrees of one repository coordinate over ONE task list,
// which is the entire point -- a task in worktree A must be visible to
// an agent standing in worktree B, or neither can avoid the other.
func Open(ws work.WorkspaceRef) (*Store, error) {
	if ws.ID == "" {
		return nil, ErrNoProject
	}
	project := work.ProjectID(ws)
	dir, err := paths.WorkspaceMemoryDir(project)
	if err != nil {
		return nil, err
	}
	file, err := paths.WorkspaceTaskFile(project)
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
//
// Safe because every write goes through atomicfile. Reading under the
// lock would make `cux tasks` queue behind a claim for no gain -- and
// a reader that needs a consistent view for a decision does not read,
// it calls Update, where the read happens inside the lock.
func (s *Store) Read() (Doc, error) {
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return Doc{Version: StoreVersion, Project: s.project}, nil
	}
	if err != nil {
		return Doc{}, fmt.Errorf("task: read %s: %w", s.file, err)
	}
	return decode(b, s.file)
}

func decode(b []byte, path string) (Doc, error) {
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (the file has been left alone)", ErrCorrupt, path, err)
	}
	if probe.Version != StoreVersion {
		return Doc{}, fmt.Errorf("%w: %s is version %d, this cux understands %d (left alone)",
			ErrVersion, path, probe.Version, StoreVersion)
	}
	var d Doc
	if err := json.Unmarshal(b, &d); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (the file has been left alone)", ErrCorrupt, path, err)
	}
	return d, nil
}

// Update performs a locked read-modify-write.
//
// EVERY mutation goes through this, including the claim. That is what
// makes a claim atomic: the read, the ownership check and the write
// happen inside one flock, so two processes racing for one task
// serialise and the loser sees the winner's version.
//
// fn must not do I/O; it runs with the lock held.
func (s *Store) Update(fn func(*Doc) error) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("task: create %s: %w", s.dir, err)
	}
	lk, err := lockfile.Acquire(s.lock, MutateTimeout)
	if err != nil {
		return fmt.Errorf("task: acquire lock: %w", err)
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
	if len(doc.Tasks) > MaxTasks {
		return fmt.Errorf("%w: %d tasks, limit %d", ErrFull, len(doc.Tasks), MaxTasks)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("task: encode: %w", err)
	}
	return atomicfile.Write(s.file, append(data, '\n'), 0o600)
}

// Create adds a task.
func (s *Store) Create(t Task) (Task, error) {
	t.Title = strings.TrimSpace(t.Title)
	t.Detail = strings.TrimSpace(t.Detail)
	if err := screen(t); err != nil {
		return Task{}, err
	}
	now := time.Now().UTC()
	if t.ID == "" {
		id, err := newID()
		if err != nil {
			return Task{}, err
		}
		t.ID = id
	}
	t.Project = s.project
	if t.State == StateUnknown {
		t.State = StateReady
	}
	// A task arrives unowned. Creating one already claimed would let a
	// caller mint ownership without going through the atomic path.
	t.Owner = Owner{}
	t.Result = nil
	t.Version = 1
	t.CreatedAt, t.UpdatedAt = now, now
	t.record(EventCreated, provider.SessionRef{}, "", now)
	if err := t.check(); err != nil {
		return Task{}, err
	}
	err := s.Update(func(d *Doc) error {
		for _, e := range d.Tasks {
			if e.ID == t.ID {
				return fmt.Errorf("task: %s already exists", t.ID)
			}
		}
		if len(d.Tasks) >= MaxTasks {
			return fmt.Errorf("%w: %d tasks", ErrFull, len(d.Tasks))
		}
		d.Tasks = append(d.Tasks, t)
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

// screen refuses a task carrying anything credential-shaped.
//
// Same scanner, same fail-closed policy as durable memory, and for the
// same reason: a task record outlives the session that wrote it, so a
// stored [REDACTED] would be a permanent note that a credential reached
// a store that promised to hold none. §48.
func screen(t Task) error {
	for _, f := range []struct{ what, text string }{
		{"title", t.Title},
		{"detail", t.Detail},
		{"blocker detail", t.BlockerDetail},
	} {
		if found := redact.Scan(f.text); len(found) > 0 {
			return fmt.Errorf("%w: the %s looks like it contains %s; describe what "+
				"happened instead", ErrCredential, f.what, strings.Join(found, " and "))
		}
	}
	if t.Result != nil {
		if found := redact.Scan(t.Result.Summary); len(found) > 0 {
			return fmt.Errorf("%w: the result summary looks like it contains %s",
				ErrCredential, strings.Join(found, " and "))
		}
	}
	return nil
}

func newID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("task: generate id: %w", err)
	}
	return "t-" + hex.EncodeToString(b[:]), nil
}

// Get returns one task.
func (s *Store) Get(id string) (Task, error) {
	d, err := s.Read()
	if err != nil {
		return Task{}, err
	}
	for _, t := range d.Tasks {
		if t.ID == id {
			return t, nil
		}
	}
	return Task{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// List returns every task, newest first.
func (s *Store) List() ([]Task, error) {
	d, err := s.Read()
	if err != nil {
		return nil, err
	}
	out := append([]Task(nil), d.Tasks...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// mutate applies fn to one task under the lock, enforcing CAS.
//
// expect is the version the caller last saw. A caller that passes 0
// declares it does not care -- used only for operations that cannot
// race meaningfully, never for a claim.
func (s *Store) mutate(id string, expect int, fn func(*Doc, *Task) error) (Task, error) {
	var out Task
	err := s.Update(func(d *Doc) error {
		for i := range d.Tasks {
			if d.Tasks[i].ID != id {
				continue
			}
			t := &d.Tasks[i]
			if expect != 0 && t.Version != expect {
				return fmt.Errorf("%w: you read version %d, the store holds %d",
					ErrStale, expect, t.Version)
			}
			if err := fn(d, t); err != nil {
				return err
			}
			t.Version++
			t.UpdatedAt = time.Now().UTC()
			if err := t.check(); err != nil {
				return err
			}
			out = *t
			return nil
		}
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	})
	if err != nil {
		return Task{}, err
	}
	return out, nil
}
