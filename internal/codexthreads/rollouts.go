package codexthreads

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Reading a Codex home's sessions off disk, with no app-server.
//
// # Why this exists next to the protocol
//
// 8G established that thread/list and thread/loaded/list answer
// different questions: loaded/list is what a running server holds in
// memory, list is what is on DISK. This file answers the second one
// without starting anything.
//
// That distinction is the whole reason it is worth having. Starting an
// app-server against a home that holds a REAL credential has not been
// shown to leave that credential alone -- Codex's refresh tokens rotate
// and are single-use, so a server that refreshes on startup would
// invalidate the token the native ~/.codex still holds, logging the
// user out of their own Codex. Proving it does not happen means running
// it once against a real credential, which is the experiment that
// causes the harm it is testing for.
//
// So for a managed home, cux reads the files. No process, no token, no
// network, nothing that can rotate.

// Rollout is one session Codex has written to disk.
type Rollout struct {
	// ID is the session id from the file's own metadata, not from its
	// name. The name carries a uuid too, and they have agreed in every
	// file examined -- but the metadata is the record and the name is a
	// convenience, and a rename must not silently change an identity.
	ID string

	// Path is the rollout file.
	Path string

	// CWD is the directory the session ran in, as recorded.
	CWD string

	// Originator is who created it: codex-tui, an app-server client's
	// name, and so on. cux does not interpret it.
	Originator string

	// CLIVersion is the Codex that wrote it.
	CLIVersion string

	// Started is the session's own recorded start time.
	Started time.Time
}

// sessionMeta is the first line of a rollout file.
type sessionMeta struct {
	Type    string `json:"type"`
	Payload struct {
		SessionID  string `json:"session_id"`
		ID         string `json:"id"`
		Timestamp  string `json:"timestamp"`
		CWD        string `json:"cwd"`
		Originator string `json:"originator"`
		CLIVersion string `json:"cli_version"`
	} `json:"payload"`
}

// maxMetaLine bounds the first line a rollout may have.
//
// The metadata line carries the model's full base instructions, which
// on 0.146.0 is several kilobytes; the rest of the file is turns, and
// one turn can be enormous. This reads ONE line and refuses a file
// whose first line is not plausibly metadata, so a large session costs
// a line, not its size.
const maxMetaLine = 1 << 20

// Rollouts lists the sessions on disk under a Codex home.
//
// Errors on individual files are collected rather than fatal: one
// unreadable rollout in a home with hundreds is a fact about that file,
// and returning nothing because of it would make a partial answer
// impossible. The error reports how many were skipped, so a caller is
// never told "eleven sessions" about a home that has four hundred.
func Rollouts(home string) ([]Rollout, error) {
	root := filepath.Join(home, "sessions")
	// A home that has never run Codex has no sessions directory, and
	// that is "no sessions yet", not "cux could not look". Checked
	// before the walk rather than counted as a skipped entry inside it.
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []Rollout
	var skipped int

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// A directory cux cannot enter is one skipped subtree, not
			// the end of the walk.
			if d != nil && d.IsDir() {
				skipped++
				return fs.SkipDir
			}
			skipped++
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		r, readErr := readRollout(p)
		if readErr != nil {
			skipped++
			return nil
		}
		out = append(out, r)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return out, err
	}
	// Newest first: the useful order for a list somebody is reading, and
	// stable by path where two sessions share a timestamp.
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Started.Equal(out[j].Started) {
			return out[i].Started.After(out[j].Started)
		}
		return out[i].Path < out[j].Path
	})
	if skipped > 0 {
		return out, &PartialError{Read: len(out), Skipped: skipped}
	}
	return out, nil
}

// PartialError says an answer is incomplete and by how much.
type PartialError struct {
	Read    int
	Skipped int
}

func (e *PartialError) Error() string {
	return "codexthreads: read " + itoa(e.Read) + " sessions and could not read " + itoa(e.Skipped)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func readRollout(p string) (Rollout, error) {
	f, err := os.Open(p)
	if err != nil {
		return Rollout{}, err
	}
	defer f.Close() //nolint:errcheck

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), maxMetaLine)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return Rollout{}, err
		}
		return Rollout{}, errors.New("codexthreads: empty rollout")
	}
	var m sessionMeta
	if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
		return Rollout{}, err
	}
	if m.Type != "session_meta" {
		return Rollout{}, errors.New("codexthreads: first line is not session metadata")
	}
	id := m.Payload.SessionID
	if id == "" {
		id = m.Payload.ID
	}
	if id == "" {
		// A rollout with no id is not a session cux can refer to, and
		// naming it after its file would invent an identity.
		return Rollout{}, errors.New("codexthreads: rollout records no session id")
	}
	var started time.Time
	if m.Payload.Timestamp != "" {
		started, _ = time.Parse(time.RFC3339, m.Payload.Timestamp)
	}
	return Rollout{
		ID:         id,
		Path:       p,
		CWD:        m.Payload.CWD,
		Originator: m.Payload.Originator,
		CLIVersion: m.Payload.CLIVersion,
		Started:    started,
	}, nil
}
