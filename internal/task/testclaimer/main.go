// Command testclaimer claims one task and reports what happened.
//
// A separate PROCESS, because §44 is about two cux invocations racing
// and goroutines in one process share a file lock's owning descriptor
// in ways two processes do not. The flock is the thing under test, and
// only real processes exercise it.
//
// Built and run by internal/task's cross-process test; not part of the
// shipped binary.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/task"
	"github.com/yatishgoel/cux/internal/work"
)

func main() {
	if len(os.Args) < 6 {
		fmt.Fprintln(os.Stderr, "usage: testclaimer <home> <remote> <taskID> <sessionID> <workspaceID> [startAtUnixNano]")
		os.Exit(2)
	}
	home, remote, taskID, sessionID, workspaceID := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5]
	os.Setenv("HOME", home)
	os.Setenv("USERPROFILE", home)
	os.Setenv("XDG_DATA_HOME", filepath.Join(home, "share"))

	// The workspace must be built EXACTLY as the parent built it: the
	// project key is derived from the remote, so a child that invented
	// its own would open a different file and find nothing -- which is
	// how the first version of this failed.
	s, err := task.Open(work.WorkspaceRef{ID: workspaceID, Root: "/repo/" + workspaceID, Remote: remote, Git: true})
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
	cur, err := s.Get(taskID)
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}

	// A shared start moment, so the processes actually collide rather
	// than queueing politely behind each other's startup cost.
	if len(os.Args) > 6 {
		var ns int64
		fmt.Sscanf(os.Args[6], "%d", &ns)
		for time.Now().UnixNano() < ns {
		}
	}

	got, err := s.Claim(taskID, cur.Version, task.Owner{
		Session: provider.SessionRef{Provider: provider.Claude, ID: sessionID},
	})
	if err != nil {
		fmt.Println("LOST", err)
		return
	}
	fmt.Println("WON", got.Owner.Session.ID)
}
