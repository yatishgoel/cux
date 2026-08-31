package memory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/lockfile"
	"github.com/yatishgoel/cux/internal/provider"
)

// The record of what cux actually told a session.
//
// # The question this exists to answer
//
// §34: "what did this agent actually know?" -- asked after the fact,
// when a session did something surprising and somebody needs to know
// whether it was working from a decision the project had already
// reversed.
//
// # Why it is not the prompt
//
// Storing what was sent would mean storing a prompt, and cux does not
// keep prompts. What is stored instead is the pack's ID, which is a
// hash of its content: the pack itself is still in the store, and the
// id says which selection of it the session received. Same answer,
// none of the transcript.
//
// # Why it is not a memory entry
//
// §25 draws the line: cux may record deterministic facts about itself,
// but operational history is not project knowledge and filling memory
// with runtime events would drown the decisions in noise. So this is a
// sibling file, bounded, and it never reaches a pack.

// injectionsFileName sits beside memory.json in the workspace's
// directory, so §41's deterministic deletion path -- remove one
// directory -- still removes everything about that workspace.
const injectionsFileName = "injections.json"

// MaxInjections bounds the log. Oldest dropped first, like swap history.
const MaxInjections = 500

// injectionsVersion is the file's own format version.
const injectionsVersion = 1

// Injection is one record of a pack reaching a native session.
type Injection struct {
	// PackID identifies WHICH knowledge was sent, by content hash.
	PackID string `json:"packId"`

	// Entries is how many the pack carried, so a reader can spot an
	// empty pack without resolving the id.
	Entries int `json:"entries"`

	// Session is the native session that received it.
	Session provider.SessionRef `json:"session"`

	// WorkID names the work item, when there was one.
	WorkID string `json:"workId,omitempty"`

	At time.Time `json:"at"`
}

type injectionLog struct {
	Version    int         `json:"version"`
	Injections []Injection `json:"injections"`
}

// RecordInjection notes that a pack was given to a session.
//
// Refuses a pack whose content no longer matches its id: recording that
// session S received pack P, when P has since been mutated, produces an
// audit trail that is confidently wrong -- worse than none, because
// somebody will trust it.
func (s *Store) RecordInjection(p Pack, sess provider.SessionRef, workID string) error {
	if p.ID == "" {
		return errors.New("memory: refusing to record an injection of an unidentified pack")
	}
	if !p.Matches() {
		return errors.New("memory: the pack's content does not match its id; " +
			"recording it would produce an audit trail that names knowledge the session did not receive")
	}
	rec := Injection{PackID: p.ID, Entries: p.Len(), Session: sess, WorkID: workID, At: time.Now().UTC()}

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("memory: create %s: %w", s.dir, err)
	}
	lk, err := lockfile.Acquire(s.lock, MutateTimeout)
	if err != nil {
		return fmt.Errorf("memory: acquire lock: %w", err)
	}
	defer lk.Unlock() //nolint:errcheck

	log, err := s.readInjections()
	if err != nil {
		return err
	}
	log.Version = injectionsVersion
	log.Injections = append(log.Injections, rec)
	if n := len(log.Injections); n > MaxInjections {
		log.Injections = log.Injections[n-MaxInjections:]
	}
	data, err := json.MarshalIndent(log, "", "  ")
	if err != nil {
		return fmt.Errorf("memory: encode injections: %w", err)
	}
	return atomicfile.Write(s.injectionsFile(), append(data, '\n'), 0o600)
}

// Injections returns what this workspace has told sessions, newest last.
func (s *Store) Injections() ([]Injection, error) {
	log, err := s.readInjections()
	if err != nil {
		return nil, err
	}
	return log.Injections, nil
}

func (s *Store) injectionsFile() string { return filepath.Join(s.dir, injectionsFileName) }

func (s *Store) readInjections() (injectionLog, error) {
	b, err := os.ReadFile(s.injectionsFile())
	if errors.Is(err, os.ErrNotExist) {
		return injectionLog{Version: injectionsVersion}, nil
	}
	if err != nil {
		return injectionLog{}, fmt.Errorf("memory: read injections: %w", err)
	}
	var log injectionLog
	if err := json.Unmarshal(b, &log); err != nil {
		// Same rule as the store: reported, never reset. Losing the
		// record of what an agent knew is the thing this file exists to
		// prevent.
		return injectionLog{}, fmt.Errorf("%w: %s: %v (left alone)", ErrCorrupt, s.injectionsFile(), err)
	}
	if log.Version != injectionsVersion {
		return injectionLog{}, fmt.Errorf("%w: %s is version %d, this cux understands %d",
			ErrVersion, s.injectionsFile(), log.Version, injectionsVersion)
	}
	return log, nil
}
