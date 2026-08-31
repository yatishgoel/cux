package paths

import (
	"fmt"
	"path/filepath"

	"github.com/yatishgoel/cux/internal/work"
)

// Workspace memory paths.
//
//	$BACKUP_ROOT/
//	└── memory/
//	    └── <workspace-id>/
//	        ├── memory.json
//	        └── .lock
//
// # Why a directory per workspace and not one shared file
//
// Two reasons, and the second is the one that decided it.
//
// Locking. A shared file needs one lock, and one lock means two
// unrelated projects exclude each other for no reason. Worse, memory is
// written from session-completion paths that may run while
// monitor.refreshAll holds the global lock across its entire HTTP
// fan-out -- the exact problem HistoryLockFile was split out to avoid.
// A lock per workspace has neither issue.
//
// Deletion. §41 requires a deterministic path for removing a secret
// that reached the store through a bug, and §40 requires hard delete to
// be a supported operation rather than something a user does with a text
// editor. Removing one workspace's memory is `os.RemoveAll` of one
// directory; carving it out of a shared file is a rewrite that can fail
// halfway.
//
// The directory also leaves room for derived state later without
// changing this layout again.

const memoryDirName = "memory"

// MemoryRoot is the parent of every workspace's memory.
func MemoryRoot() string { return filepath.Join(BackupRoot(), memoryDirName) }

// WorkspaceMemoryDir returns one workspace's memory directory.
//
// The key must be one work.ProjectID minted. See checkWorkspaceID.
func WorkspaceMemoryDir(project work.ProjectKey) (string, error) {
	if err := checkWorkspaceID(project); err != nil {
		return "", err
	}
	return filepath.Join(MemoryRoot(), project.String()), nil
}

// WorkspaceMemoryFile returns the store file for one workspace.
func WorkspaceMemoryFile(project work.ProjectKey) (string, error) {
	dir, err := WorkspaceMemoryDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "memory.json"), nil
}

// WorkspaceMemoryLockFile returns the lock guarding one workspace's
// memory. Deliberately not the global lock -- see the header.
func WorkspaceMemoryLockFile(project work.ProjectKey) (string, error) {
	dir, err := WorkspaceMemoryDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ".lock"), nil
}

// checkWorkspaceID accepts only the exact shape work.Workspace mints.
//
// # Why a total shape check rather than a list of dangerous characters
//
// checkProviderSegment, one file over, explains at length why a
// blacklist of separators and "..' and filepath.IsAbs is worse than
// nothing: it would miss Windows reserved device names, trailing dots
// and spaces Windows silently strips, and case variants that collide on
// a case-insensitive volume -- while looking to a future reader like the
// problem was handled.
//
// So this does not enumerate what is forbidden. It states what is
// ALLOWED, exhaustively: a kind letter and fifteen lowercase hex digits,
// which is what work.hash returns and the only thing it can return.
// Nothing outside that set becomes a path component here, and the check
// stays correct without anybody having to remember CON and PRN.
//
// The ids are derived from paths and remote URLs through SHA-256, so a
// caller cannot steer one -- but the identifier is a plain string by the
// time it arrives, and "the caller would have to be wrong for this to
// matter" is not a reason to accept an unvalidated path component.
func checkWorkspaceID(key work.ProjectKey) error {
	id := key.String()
	const want = 16 // one kind letter + 15 hex digits
	if id == "" {
		return fmt.Errorf("paths: no workspace id")
	}
	if len(id) != want {
		return fmt.Errorf("paths: workspace id %q is %d characters, want %d", id, len(id), want)
	}
	if c := id[0]; c < 'a' || c > 'z' {
		return fmt.Errorf("paths: workspace id %q does not start with a kind letter", id)
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("paths: workspace id %q is not lowercase hex after the kind letter", id)
		}
	}
	return nil
}
