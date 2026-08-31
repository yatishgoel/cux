package handoff

import (
	"os/exec"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// Machine capture of the factual spine.
//
// # Why this is the only way to build a Verified
//
// Because §48 is the rule that makes the two halves mean anything: a
// source model saying "HEAD is abc" does not make it so. If a caller
// could hand-assemble a Verified, the receiver's guarantee would be
// "somebody said this was verified", which is the guarantee the
// asserted half already carries.
//
// So Capture reads git and nothing else reads it. It works without a
// model, which §47 requires: cux must be able to produce a valid
// minimal handoff when the source runtime is gone, and a factual spine
// is exactly what survives that.

// runGit is the seam a test replaces.
var runGit = func(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// Source names the session the work is leaving.
type Source struct {
	Provider provider.ID
	Session  provider.SessionRef
	Account  provider.AccountRef
}

// Capture reads the workspace's real state.
//
// Never fails: a directory that is not a repository has no branch and
// no head, and an envelope saying so is more useful than no envelope.
// What it must never do is INVENT one, so absent fields stay empty.
func Capture(dir string, src Source) Verified {
	ws := work.Workspace(dir)
	v := Verified{
		Workspace:      ws,
		SourceProvider: src.Provider,
		SourceSession:  src.Session,
		SourceAccount:  src.Account,
		CapturedAt:     time.Now().UTC(),
	}
	if !ws.Git {
		return v
	}
	root := ws.Root
	if b, err := runGit(root, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		v.Branch = b
	}
	if h, err := runGit(root, "rev-parse", "HEAD"); err == nil {
		v.Head = h
	}
	// Porcelain, so the parse is a documented format rather than a
	// guess at human output.
	if out, err := runGit(root, "status", "--porcelain=v1"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if len(line) < 4 {
				continue
			}
			// PATHS ONLY. §27: shipping arbitrary uncommitted source
			// across a vendor boundary is not something a user asked
			// for by asking for a handoff.
			path := strings.TrimSpace(line[3:])
			if i := strings.Index(path, " -> "); i >= 0 {
				path = path[i+4:] // a rename's destination
			}
			v.ChangedFiles = append(v.ChangedFiles, path)
			v.Dirty = true
		}
	}
	return v
}

// Divergence is how far a receiver's workspace has moved from what the
// envelope recorded.
type Divergence string

const (
	// Exact: same workspace, same commit, same cleanliness.
	Exact Divergence = "exact"

	// DirtyChanged: same commit, different uncommitted work. Common and
	// usually fine -- somebody kept working -- but worth saying.
	DirtyChanged Divergence = "dirty-changed"

	// Moved: same workspace, different commit. The receiver is looking
	// at different code from the one the context describes.
	Moved Divergence = "moved"

	// DifferentWorkspace: not the same place at all.
	DifferentWorkspace Divergence = "different-workspace"
)

// Material reports a divergence a human should see before work starts.
func (d Divergence) Material() bool {
	return d == Moved || d == DifferentWorkspace
}

// Compare checks an envelope against the receiver's own capture.
//
// The receiver verifies AGAIN rather than trusting the snapshot: §49,
// and the reason is that time passes between preview and execution.
// cux reports the difference and never resolves it -- §26 is explicit
// that nothing here checks anything out or overwrites local work to
// make reality match a document.
func Compare(e Envelope, now Verified) Divergence {
	switch {
	case e.Verified.Workspace.ID != now.Workspace.ID:
		return DifferentWorkspace
	case e.Verified.Head != now.Head:
		return Moved
	case e.Verified.Dirty != now.Dirty || !sameFiles(e.Verified.ChangedFiles, now.ChangedFiles):
		return DirtyChanged
	}
	return Exact
}

func sameFiles(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
		if seen[s] < 0 {
			return false
		}
	}
	return true
}
