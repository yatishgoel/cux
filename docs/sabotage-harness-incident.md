# Incident — the sabotage harness reverted uncommitted work

**When:** during Phase 13, at commit `983d692`.
**Effect:** three uncommitted files were reverted to `HEAD` mid-edit — `internal/work/workspace.go`
(a new `ProjectID` function) and edits to `internal/memory/store.go` and
`internal/memory/entry.go`. They were rewritten from scratch. Nothing committed
was lost and no user data was touched.
**Severity:** low impact, high significance. The same mechanism could have
destroyed hours of somebody else's work, and would have done it silently.

---

## What happened

1. Phase 13 work was committed. Tree clean.
2. `go run ./scripts/sabotage` was started in the background — a ~40-minute run.
3. While it ran, editing continued: `ProjectID` was added, two memory files changed.
4. Within seconds those edits were gone. `go build` failed with
   `undefined: work.ProjectID` on a function that had just been written.

`SABOTAGE-IN-PROGRESS` was present in the tree throughout, exactly as designed.

## Root cause

Two defects, independent, and **the second is the dangerous one**.

### 1. The clean check is a preflight, not an invariant

`scripts/sabotage/main.go` checks the tree once, before the loop:

```go
if out, err := run(root, "git", "status", "--porcelain"); err != nil {
    fail(err)
} else if strings.TrimSpace(out) != "" {
    fail(...)
}
```

At that instant the answer was correct: the tree *was* clean. The guard did not
fail. It answered a question about **a moment**, and the runner then treated that
answer as valid for the whole run.

Nothing in the design ever claimed otherwise. The comment says *"or a restore
cannot be trusted to have put back what was there"* — which is a statement about
the starting state and says nothing about the forty minutes that follow.

So this is not a guard that broke. It is a guard that was never load-bearing for
the failure that occurred, while reading — to me, when I started the run — as
though it were.

### 2. `restore()` reverts the entire repository, ~200 times

```go
restore := func() { _, _ = run(root, "git", "checkout", "--", ".") }
```

Called after **every** sabotage. It restores every tracked file in the repository
to `HEAD`, not the one file the sabotage edited.

This is what actually destroyed the work. A sabotage that edits
`internal/memory/pack.go` has no business touching `internal/work/workspace.go`,
and a restore scoped to the file the runner itself modified would have left every
one of those edits alone — with the preflight defect still present and unfixed.

The error is also silent: the return value is discarded (`_, _ =`).

### Why untracked files survived

`git checkout -- .` does not delete untracked files, so a new file would have
survived. Every file lost here was tracked. That is luck, not design — and
`--porcelain` does report untracked files at preflight, so the preflight covered
a case the restore could not have damaged, while the case it *could* damage was
covered only at the start.

## What the marker could and could not do

`SABOTAGE-IN-PROGRESS` was added after an earlier incident where a **commit** made
during a sweep swept `_ = sess.Reserve` into the repository.

It works for that: `TestNoSabotageIsInTheTreeRightNow` fails while the file
exists, so any suite run — and so any commit whose suite is run — fails loudly.

It cannot work for this. The marker warns a human who **commits** mid-run. It has
no way to stop one who **edits** mid-run, and a passive file cannot prevent a
write to a different file. Its own comment states the rule I broke — *the working
tree is not the code* — which is exactly the point: a rule that depends on the
author remembering it is not a safety property.

## The fix has to be structural

Every variant of "check harder" fails the same way:

- **Re-check cleanliness before each sabotage.** Detects the edit and then
  refuses — after `git checkout -- .` has already destroyed it. Too late by
  construction.
- **Watch the filesystem and abort.** Racy, platform-specific, and still
  reactive.
- **Narrow `restore()` to the file the sabotage touched.** A real improvement,
  and it would have prevented this exact loss. But it leaves the runner mutating
  the developer's tree, so a bug in the narrowing, an interrupted write, or a
  future sabotage that edits two files reintroduces the class.

The only fix that removes the class rather than the instance is to stop mutating
the developer's tree at all: run in a **disposable git worktree** created from
`HEAD`. Then uncommitted edits cannot be reverted because nothing ever writes to
where they live, and cleanup can delete the whole worktree without any
possibility of removing user work.

That is what was implemented — see `scripts/sabotage/main.go` and its tests. The
preflight is kept and strengthened (`--porcelain=v1 -uall`, staged, unmerged),
but it now guarantees *the sweep tested the commit you think it did* rather than
*your files will survive*. The second guarantee is structural.

## History

This harness has now damaged or nearly damaged development state twice:

| | What | Caught by |
|---|---|---|
| Phase 7 | A commit mid-sweep swept a sabotage into the repository | CI, later |
| Phase 13 | A restore mid-sweep reverted uncommitted edits | `go build` failing on a function just written |

Two incidents from one root property — *the harness mutates the tree people work
in*. Removing that property is the only response that makes the third one
impossible.

---

## What the marker means now

Before isolation it meant *"this tree is sabotaged"*, and
`TestNoSabotageIsInTheTreeRightNow` failing while it existed was exactly right —
that is what caught the Phase 7 commit.

It cannot mean that any more. The tree is never sabotaged, so failing every test
run during a sweep would be crying wolf, and a check that cries wolf is one people
learn to skip on the day it is right. This repository deletes checks for that
reason elsewhere; the honest move here is to narrow rather than delete.

So the marker records **the pid of the run that owns it**, and the guard fails only
when nothing owns it:

| Marker | Guard |
|---|---|
| absent | quiet |
| names a live process | logs that a sweep is running, and passes |
| names a dead process | **fails** — a run died and the next sweep will refuse to start |
| names no pid at all | **fails** — written by an older cux, indistinguishable from a corpse |

A stale marker is the case that still needs a human, because `assertNoMarker`
refuses to start a sweep while one exists and cannot tell a corpse from a
concurrent run.

## What was verified live

While the first isolated sweep was running against this repository:

- `git status --porcelain` on the working tree stayed **empty** throughout
- the worktree was at `/private/var/folders/.../cux-sabotage-*/tree`, detached at HEAD
- a tracked file was edited and a new file created mid-sweep — **both survived**, across five further sabotages
- five more files were then edited over the rest of the run, all intact
- the run was killed with SIGTERM: marker removed, worktree removed and pruned

The tracked-file edit is the exact operation that lost work in Phase 13.
