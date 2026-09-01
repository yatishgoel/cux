package task

import (
	"errors"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/memory"
	"github.com/yatishgoel/cux/internal/provider"
)

// Where tasks and durable memory meet, and where they stay apart.
//
// # They are not the same thing
//
// §37. Memory is what the project KNOWS. Tasks are what is HAPPENING.
// "Verify the cache schema" written down is knowledge; the same
// sentence with an owner and a lease is execution. Collapsing them
// turns a memory store into a work queue, and then people stop writing
// down what they learned because it becomes an assignment.
//
// # Promotion is explicit, and linkage is by id
//
// §38 and §39. A NextAction becomes a task only when somebody says so,
// and the task records the entry id it came from. Completion may close
// that entry BECAUSE OF THAT LINK -- never because the titles look
// alike. Text matching would close the wrong entry the first time a
// project had two similar next actions, and it would do it silently.

// ErrNotANextAction means the entry cannot be promoted.
var ErrNotANextAction = errors.New("task: only a next action can become a task")

// PromoteOptions shapes a promotion.
type PromoteOptions struct {
	// WorkID groups this task with others serving one objective.
	WorkID string

	// Intent is what the task will do to its execution workspace.
	Intent Intent

	// Workspace pins the task to one checkout.
	Workspace string

	// DependsOn are tasks that must finish first.
	DependsOn []string
}

// Promote turns a memory NextAction into a task.
//
// # Why this takes both stores and not one
//
// The two files share a lock, and the promotion has to be visible in
// both or neither: a task that says it came from an entry that was
// never marked promoted invites a second promotion of the same action,
// and two tasks for one next action is exactly the duplicated work
// coordination exists to prevent.
//
// The entry itself is NOT closed here. It stays active, because the
// project still wants the thing done -- promotion records that somebody
// is going to, not that they have.
func Promote(ts *Store, ms *memory.Store, entryID string, opt PromoteOptions) (Task, error) {
	if ts.Project() != ms.Project() {
		// Two different projects' stores would each take their own
		// lock, and the pair would not be atomic.
		return Task{}, fmt.Errorf("task: the task store is for project %s and the "+
			"memory store for %s", ts.Project(), ms.Project())
	}
	entry, err := ms.Get(entryID)
	if err != nil {
		return Task{}, err
	}
	if entry.Kind != memory.KindNextAction {
		return Task{}, fmt.Errorf("%w: %s is a %s", ErrNotANextAction, entryID, entry.Kind.Describe())
	}
	if !entry.Status.Current() {
		return Task{}, fmt.Errorf("task: %s is %s, not something the project still intends",
			entryID, entry.Status)
	}

	existing, err := ts.List()
	if err != nil {
		return Task{}, err
	}
	for _, t := range existing {
		if t.FromMemory == entryID && !t.State.Terminal() {
			return Task{}, fmt.Errorf("task: %s already came from %s and is %s",
				t.ID, entryID, t.State)
		}
	}

	return ts.Create(Task{
		Title:      entry.Text,
		Detail:     entry.Because,
		WorkID:     opt.WorkID,
		Intent:     opt.Intent,
		Workspace:  opt.Workspace,
		DependsOn:  opt.DependsOn,
		FromMemory: entryID,
	})
}

// CompleteAndCloseNextAction finishes a task and closes the memory
// entry it came from.
//
// Only when the link is recorded. A task with no FromMemory closes
// nothing, and no attempt is made to find a matching entry by text --
// §39, and the failure mode is silent closure of the wrong entry.
func CompleteAndCloseNextAction(ts *Store, ms *memory.Store, id string, expect int, by provider.SessionRef, res Result) (Task, error) {
	done, err := ts.Finish(id, expect, by, true, res)
	if err != nil {
		return Task{}, err
	}
	if done.FromMemory == "" {
		return done, nil
	}
	// Best-effort, and reported. The task IS finished -- that write
	// already landed -- so failing here must not look like the task
	// failed. The caller gets the task and the error separately.
	if _, err := ms.Complete(done.FromMemory); err != nil {
		return done, fmt.Errorf("task: %s is done, but its next action %s could not be "+
			"closed: %w", id, done.FromMemory, err)
	}
	return done, nil
}

// ContextFor builds the memory pack a task's session should receive.
//
// §14: a task may consume relevant project context. What it must not do
// is turn claiming a task into approval to send that context to another
// vendor -- Phase 13's policy is unchanged, and this function only
// BUILDS a pack. Sending it is somebody else's decision, and
// TestNoProductionCodeInjectsMemoryIntoAProvider still holds.
func ContextFor(ms *memory.Store, t Task, repo memory.RepoState) (memory.Pack, error) {
	q := memory.PackQuery{Repo: repo}
	// A task pinned to files gets those files' knowledge promoted; an
	// unpinned one gets the project's standing decisions, which is the
	// right default and what path relevance already does.
	if t.Result != nil {
		q.Paths = t.Result.ChangedFiles
	}
	return ms.BuildPack(q)
}

// CandidatesFrom turns a finished task's outcome into proposals.
//
// §15: everything here arrives needing acceptance, because the store
// forces a model source to StatusProposed and this function has no way
// around that. A task finishing does not make its conclusions project
// knowledge.
func CandidatesFrom(t Task, learned memory.Proposals, src memory.Source) (memory.Proposals, memory.Provenance) {
	prov := memory.Provenance{
		Source:  src,
		Session: t.Owner.Session,
		WorkID:  t.WorkID,
		At:      time.Now().UTC(),
	}
	if t.Result != nil && !t.Result.At.IsZero() {
		prov.At = t.Result.At
	}
	if learned == nil {
		learned = memory.Proposals{}
	}
	return learned, prov
}
