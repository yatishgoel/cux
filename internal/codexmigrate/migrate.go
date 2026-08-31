// Package codexmigrate copies ONE Codex thread between managed slot
// homes, and nothing else.
//
// # What Phase 11 established
//
// A Codex thread is portable local state: the rollout `.jsonl` alone,
// dropped into another home's sessions tree, resumes. The destination
// rebuilds its own index. No credential is involved, and the thread
// carries no account binding. See docs/codex-thread-portability.md.
//
// So the mechanism is trivial -- copy one file -- and the entire
// difficulty is restraint. A directory copy would "work" and would move
// auth.json with it, which is the one thing that must never move: two
// homes holding one credential is two writers of one rotating refresh
// token, the catastrophe every phase since 7.5 has been built against.
//
// This package therefore copies files it has NAMED, one at a time, and
// refuses anything else. It never walks a directory.
package codexmigrate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrRefusedContent means something was asked to move that must not.
var ErrRefusedContent = errors.New("codexmigrate: refused to move credential or configuration state")

// ErrNotAThread means the named file is not a rollout.
var ErrNotAThread = errors.New("codexmigrate: that is not a Codex thread rollout")

// forbidden names state that may never leave a home, whatever else is
// happening.
//
// Checked by BASE NAME on the file being copied, not by inspecting
// content: a check that has to parse a file to decide is a check that
// can be fooled by a file that will not parse. Names are what the
// filesystem gives, and the answer is the same for an empty auth.json
// as for a full one.
var forbidden = map[string]bool{
	"auth.json":         true,
	".credentials.json": true,
	"config.toml":       true,
	"accounts.json":     true,
	"installation_id":   true,
}

// forbiddenSuffixes catch families rather than names.
var forbiddenSuffixes = []string{
	".sqlite", ".sqlite-wal", ".sqlite-shm", // every local database
	".pem", ".key", ".token",
}

// Permitted reports whether one file may be migrated.
//
// An allow-list on the shape AND a deny-list on the name, because they
// fail differently: the allow-list stops a future caller migrating
// something nobody considered, and the deny-list stops a rollout-shaped
// name being used to smuggle a credential.
func Permitted(name string) error {
	base := filepath.Base(name)
	if forbidden[base] {
		return fmt.Errorf("%w: %s", ErrRefusedContent, base)
	}
	lower := strings.ToLower(base)
	for _, suf := range forbiddenSuffixes {
		if strings.HasSuffix(lower, suf) {
			return fmt.Errorf("%w: %s", ErrRefusedContent, base)
		}
	}
	// The allow-list: a rollout, and only a rollout.
	if !strings.HasPrefix(base, "rollout-") || !strings.HasSuffix(base, ".jsonl") {
		return fmt.Errorf("%w: %s", ErrNotAThread, base)
	}
	return nil
}

// Plan is what a migration would do, before it does it.
//
// Separate from the doing so a caller -- and a test, and a user -- can
// see the exact file list. A migration whose scope is only visible
// afterwards is one nobody can review.
type Plan struct {
	ThreadID string
	// Source and Destination are the two rollout paths.
	Source      string
	Destination string
	// Bytes is the rollout's size, for a caller that wants to say so.
	Bytes int64
}

// PlanThread works out how to move one thread's rollout into destHome.
//
// It does not copy anything. It refuses a source that is not a rollout,
// and it computes a destination that preserves the date layout the
// destination's own scanner expects.
func PlanThread(threadID, sourceRollout, destHome string) (Plan, error) {
	if strings.TrimSpace(threadID) == "" {
		return Plan{}, errors.New("codexmigrate: no thread named")
	}
	if err := Permitted(sourceRollout); err != nil {
		return Plan{}, err
	}
	base := filepath.Base(sourceRollout)
	// The thread id has to be IN the file name. A rollout whose name
	// does not carry the id cux was asked for is a different thread,
	// and copying it would move somebody else's conversation.
	if !strings.Contains(base, threadID) {
		return Plan{}, fmt.Errorf("%w: %s does not name thread %s", ErrNotAThread, base, threadID)
	}
	fi, err := os.Lstat(sourceRollout)
	if err != nil {
		return Plan{}, err
	}
	if !fi.Mode().IsRegular() {
		// A symlink here would have the copy read whatever it points
		// at, which is how auth.json leaves a home under a rollout's
		// name.
		return Plan{}, fmt.Errorf("%w: %s is not a regular file", ErrRefusedContent, base)
	}

	// Same date-partitioned layout the source used, so the destination's
	// own scanner finds it where it expects to look.
	rel, err := datePath(sourceRollout)
	if err != nil {
		return Plan{}, err
	}
	return Plan{
		ThreadID:    threadID,
		Source:      sourceRollout,
		Destination: filepath.Join(destHome, "sessions", rel, base),
		Bytes:       fi.Size(),
	}, nil
}

// datePath returns the YYYY/MM/DD segment a rollout sits under.
func datePath(rollout string) (string, error) {
	dir := filepath.Dir(rollout)
	day := filepath.Base(dir)
	month := filepath.Base(filepath.Dir(dir))
	year := filepath.Base(filepath.Dir(filepath.Dir(dir)))
	for _, part := range []string{year, month, day} {
		if part == "" || part == "." || part == string(filepath.Separator) {
			return "", fmt.Errorf("codexmigrate: %s is not in a sessions/YYYY/MM/DD tree", rollout)
		}
	}
	return filepath.Join(year, month, day), nil
}

// Apply performs the plan.
//
// Copy, never move: the source thread stays the source of truth until
// the caller has verified the destination can read it. A migration that
// deleted first would strand a user whose destination turned out not to
// work.
//
// The destination is written to a temporary name and renamed into
// place, so a crash leaves either the whole rollout or nothing -- never
// a half file that the destination's scanner would index as a truncated
// thread.
func Apply(p Plan) error {
	if err := Permitted(p.Source); err != nil {
		return err
	}
	if err := Permitted(p.Destination); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.Destination), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(p.Destination); err == nil {
		// Refused rather than overwritten. The destination already
		// holds a thread by this name, and replacing it would destroy
		// a conversation nobody asked about.
		return fmt.Errorf("codexmigrate: %s already exists in the destination", filepath.Base(p.Destination))
	}
	src, err := os.Open(p.Source)
	if err != nil {
		return err
	}
	defer src.Close() //nolint:errcheck

	tmp, err := os.CreateTemp(filepath.Dir(p.Destination), ".migrating-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) //nolint:errcheck

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close() //nolint:errcheck
		return err
	}
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close() //nolint:errcheck
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close() //nolint:errcheck
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, p.Destination)
}
