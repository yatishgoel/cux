package paths

import (
	"path/filepath"

	"github.com/yatishgoel/cux/internal/work"
)

// Task coordination state.
//
//	$BACKUP_ROOT/memory/<project-id>/
//	├── memory.json      what the project knows
//	├── injections.json  what was told to which session
//	├── tasks.json       what is happening, and who owns it
//	└── .lock            shared by all three
//
// # Why beside memory and not inside it
//
// Beside, because §13 draws a real line: memory is what the project
// KNOWS and tasks are what is HAPPENING. An ownership claim stored as a
// remembered fact is something anything may write, with no
// compare-and-swap behind it -- and a claim without compare-and-swap is
// not a claim.
//
// The same directory, because both are keyed by the project and §41
// wants one deterministic deletion path. Removing a project's state
// stays `os.RemoveAll` of one directory.
//
// # Why the same lock
//
// Promoting a NextAction into a task, and closing that NextAction when
// the task finishes, each touch both files and must be atomic across
// them (§39). Two locks would make that a two-phase commit over a
// problem that does not need one, and the contention is negligible:
// these are millisecond writes to one project's files, not the HTTP
// fan-out that made the global lock unusable.

// WorkspaceTaskFile returns the task store for one project.
func WorkspaceTaskFile(project work.ProjectKey) (string, error) {
	dir, err := WorkspaceMemoryDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tasks.json"), nil
}

// WorkspaceCandidateFile returns the integration store for one project.
//
// A third file in the same directory, under the same lock, for the same
// two reasons: §41's deletion path stays `os.RemoveAll` of one
// directory, and a candidate's stage and its task's state change
// together -- a task moving to done and its candidate being captured is
// one event, and two locks would make it two.
func WorkspaceCandidateFile(project work.ProjectKey) (string, error) {
	dir, err := WorkspaceMemoryDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "candidates.json"), nil
}
