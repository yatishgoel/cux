package memory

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
	"github.com/yatishgoel/cux/internal/redact"
	"github.com/yatishgoel/cux/internal/work"
)

// StoreVersion is the on-disk format.
//
// Present from the first commit, and REFUSED rather than guessed at
// when unrecognised -- following codexstore, and deliberately not
// following the usage cache, swap history, config or registry, four
// stores in this tree that shipped without a version and now cannot
// change shape without a reader somewhere misreading the old one.
const StoreVersion = 1

// MutateTimeout is how long a write waits for the workspace's lock.
// Matches every other lock user in the tree.
const MutateTimeout = 10 * time.Second

var (
	// ErrVersion means the file was written by a different cux.
	ErrVersion = errors.New("memory: unrecognised store version")

	// ErrCorrupt means the file could not be read as a store.
	ErrCorrupt = errors.New("memory: the store could not be read")

	// ErrCredential means a would-be entry contained something
	// credential-shaped.
	ErrCredential = errors.New("memory: refusing to store a credential")

	// ErrNoWorkspace means the workspace has no usable identity.
	ErrNoWorkspace = errors.New("memory: no workspace")

	// ErrFull means the workspace is at MaxEntries.
	ErrFull = errors.New("memory: this workspace's memory is full")

	// ErrNotFound means no entry has that id.
	ErrNotFound = errors.New("memory: no such entry")
)

// Doc is one workspace's whole memory, as stored.
type Doc struct {
	Version int `json:"version"`

	// Project is the key this file is filed under: the repository
	// rather than the checkout.
	Project work.ProjectKey `json:"project"`

	// Workspace is written INTO the file, not merely used as the
	// directory name.
	//
	// A hash is not self-describing: a directory called r4a9f2c8e1b7d3a6
	// tells a user nothing about which project's knowledge they are
	// looking at, and if the remote is renamed the id changes and the
	// old directory becomes unattributable. The copy inside survives
	// that.
	Workspace work.WorkspaceRef `json:"workspace"`

	Entries []Entry `json:"entries"`

	UpdatedAt time.Time `json:"updatedAt"`
}

// Store is one project's memory on disk.
type Store struct {
	ws work.WorkspaceRef

	// project is the key this store is filed under: the repository,
	// not the checkout. See work.ProjectID.
	//
	// A work.ProjectKey rather than a string, so the storage path
	// cannot be made to depend on an account or a provider without an
	// explicit conversion the architecture tests refuse.
	project work.ProjectKey

	// worktree is which checkout this Store is being used from, "" for
	// the main one. Stamped onto what it writes, and used to decide
	// whether an anchored observation was made HERE.
	worktree string

	dir  string
	file string
	lock string
}

// Open prepares access to a project's memory.
//
// Creates nothing. A project with no memory is not an error and reads
// as empty -- the common case, since most directories will never have
// any.
//
// Keyed by work.ProjectID rather than WorkspaceRef.ID, so two worktrees
// of one repository share the project's decisions. §54: project-level
// knowledge is shared, evidence stays scoped to the worktree that
// produced it.
func Open(ws work.WorkspaceRef) (*Store, error) {
	if ws.ID == "" {
		return nil, ErrNoWorkspace
	}
	project := work.ProjectID(ws)
	dir, err := paths.WorkspaceMemoryDir(project)
	if err != nil {
		return nil, err
	}
	file, err := paths.WorkspaceMemoryFile(project)
	if err != nil {
		return nil, err
	}
	lk, err := paths.WorkspaceMemoryLockFile(project)
	if err != nil {
		return nil, err
	}
	return &Store{ws: ws, project: project, worktree: ws.Worktree, dir: dir, file: file, lock: lk}, nil
}

// Project is the key this store is filed under.
func (s *Store) Project() work.ProjectKey { return s.project }

// OpenFor prepares access to the memory of the workspace containing dir.
func OpenFor(dir string) (*Store, error) { return Open(work.Workspace(dir)) }

// Workspace is the workspace this store belongs to.
func (s *Store) Workspace() work.WorkspaceRef { return s.ws }

// Read loads the store without taking the lock.
//
// Safe because every write goes through atomicfile: a reader sees the
// whole old file or the whole new one. Taking the lock to read would
// make a `cux memory` listing block behind a write for no gain.
func (s *Store) Read() (Doc, error) {
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return Doc{Version: StoreVersion, Workspace: s.ws}, nil
	}
	if err != nil {
		return Doc{}, fmt.Errorf("memory: read %s: %w", s.file, err)
	}
	return decode(b, s.file)
}

// decode parses a store and refuses anything it cannot vouch for.
//
// # Why a bad file is an error and never a reset
//
// §58 is explicit, and the reasoning is worth keeping next to the code:
// the failure modes here -- a half-written file from a kill, a version
// from a newer cux, a hand-edit that broke the JSON -- all look
// identical to "empty" if the response is to start over. Silently
// resetting turns a recoverable problem into permanent loss of the only
// copy of a project's decisions, and it does it quietly.
//
// So the file is left exactly where it is and the error names it, so
// whoever reads the message can look.
func decode(b []byte, path string) (Doc, error) {
	// The version is read on its own first, because a future format may
	// not decode into today's struct at all -- and the useful error is
	// "written by a newer cux", not a field-level JSON complaint.
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (the file has been left alone; nothing was reset)", ErrCorrupt, path, err)
	}
	if probe.Version != StoreVersion {
		return Doc{}, fmt.Errorf("%w: %s is version %d, this cux understands %d (the file has been left alone)",
			ErrVersion, path, probe.Version, StoreVersion)
	}
	var d Doc
	if err := json.Unmarshal(b, &d); err != nil {
		return Doc{}, fmt.Errorf("%w: %s: %v (the file has been left alone; nothing was reset)", ErrCorrupt, path, err)
	}
	return d, nil
}

// Update performs a locked read-modify-write.
//
// Every mutation goes through this. Load-modify-save without the lock
// loses updates, and memory has genuinely concurrent writers by design
// (§19): a Claude session and a Codex session in one workspace may both
// be recording what they learned while the user runs `cux memory` in a
// third terminal.
//
// fn must not do I/O of its own; it runs with the lock held.
func (s *Store) Update(fn func(*Doc) error) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("memory: create %s: %w", s.dir, err)
	}
	lk, err := lockfile.Acquire(s.lock, MutateTimeout)
	if err != nil {
		return fmt.Errorf("memory: acquire lock: %w", err)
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
	// The workspace is refreshed on every write, so a remote added
	// after the first entry is picked up rather than the file keeping a
	// stale description of the project forever.
	doc.Workspace = s.ws
	doc.UpdatedAt = time.Now().UTC()
	if len(doc.Entries) > MaxEntries {
		return fmt.Errorf("%w: %d entries, limit %d", ErrFull, len(doc.Entries), MaxEntries)
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("memory: encode: %w", err)
	}
	return atomicfile.Write(s.file, append(data, '\n'), 0o600)
}

// Remember stores one entry and returns it as stored.
//
// The caller supplies kind, text, because, provenance and anchor; the
// store supplies the id, the timestamps and the status.
func (s *Store) Remember(e Entry) (Entry, error) {
	e.Text = strings.TrimSpace(e.Text)
	e.Because = strings.TrimSpace(e.Because)

	// Refused, not redacted. See the note on screen().
	if err := screen(e); err != nil {
		return Entry{}, err
	}
	e.Status = entryStatus(e.Provenance.Source, e.Status)
	now := time.Now().UTC()
	if e.Provenance.At.IsZero() {
		e.Provenance.At = now
	}
	// Which checkout this was learned in. A decision does not care; an
	// observation anchored to a commit and some files was made on one
	// branch and says nothing certain about another.
	if e.Provenance.Worktree == "" {
		e.Provenance.Worktree = s.worktree
	}
	e.CreatedAt, e.UpdatedAt = now, now
	if e.ID == "" {
		id, err := newID()
		if err != nil {
			return Entry{}, err
		}
		e.ID = id
	}
	if err := e.check(); err != nil {
		return Entry{}, err
	}
	err := s.Update(func(d *Doc) error {
		if len(d.Entries) >= MaxEntries {
			return fmt.Errorf("%w: %d entries", ErrFull, len(d.Entries))
		}
		d.Entries = append(d.Entries, e)
		return nil
	})
	if err != nil {
		return Entry{}, err
	}
	return e, nil
}

// entryStatus decides the status an entry enters at.
//
// # Why a model's own Status is OVERRIDDEN rather than defaulted
//
// The first version of this only filled in a status the caller left
// blank, and a test caught what that allows: a Claude-sourced entry
// arriving with Status set to active was honoured, so an autonomous
// session could adopt its own architectural decision by setting one
// field. §46 says a model may propose and that this does not mean the
// project adopted it -- which is a rule about what the STORE does, not
// about what callers remember to pass.
//
// So the source decides, always. Model-derived knowledge enters at
// proposed no matter what the caller asked for, and Accept is the only
// way out of that state. A human or cux itself may still choose a
// non-default status deliberately.
func entryStatus(src Source, requested Status) Status {
	if src.Model() {
		return StatusProposed
	}
	if requested.Valid() {
		return requested
	}
	return StatusActive
}

// screen refuses an entry carrying anything credential-shaped.
//
// # Why refusal and not redaction
//
// handoff redacts, because a preview is read once by a human who is
// told how many values were filtered. Durable memory is the opposite
// case in the one way that matters: an entry lives until somebody
// deletes it, so a stored [REDACTED] is a permanent record that a
// credential reached a store that promised to hold none. §12 requires
// rejection here, and the honest response to that record is to not have
// it.
//
// The scanner is the same one -- internal/redact, extracted from
// handoff in 13A precisely so the store's bar could not drift below the
// envelope's -- and the error names the RULE that fired, never the
// text, so the refusal is not itself the leak.
func screen(e Entry) error {
	for _, f := range []struct {
		what string
		text string
	}{
		{"text", e.Text},
		{"because", e.Because},
	} {
		if found := redact.Scan(f.text); len(found) > 0 {
			return fmt.Errorf("%w: the %s looks like it contains %s. "+
				"Durable memory refuses credentials rather than storing a redacted copy; "+
				"remove it and describe what happened instead",
				ErrCredential, f.what, strings.Join(found, " and "))
		}
	}
	return nil
}

// newID mints a stable identifier.
//
// Random, not derived from the content: §7 requires an id that survives
// an edit, and a content hash changes identity every time somebody
// fixes a typo -- which would make supersession impossible to express,
// since the link would point at an entry that no longer has that id.
func newID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("memory: generate id: %w", err)
	}
	return "m-" + hex.EncodeToString(b[:]), nil
}

// Entries returns every entry, newest first.
func (s *Store) Entries() ([]Entry, error) {
	d, err := s.Read()
	if err != nil {
		return nil, err
	}
	out := append([]Entry(nil), d.Entries...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// Get returns one entry by id.
func (s *Store) Get(id string) (Entry, error) {
	d, err := s.Read()
	if err != nil {
		return Entry{}, err
	}
	for _, e := range d.Entries {
		if e.ID == id {
			return e, nil
		}
	}
	return Entry{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}
