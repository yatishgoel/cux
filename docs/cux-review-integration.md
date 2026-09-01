# Review and integration

Turning finished execution into a reviewable candidate — and refusing to turn it
into a merge.

## The invariant

```
TASK COMPLETE  ≠  CODE READY TO MERGE
```

Four states, not one, because they fail separately:

```
execution → verification → review → integration
```

An agent can finish honestly while the tests fail, while the base has moved under
it, while the branch conflicts, and while nobody has read the diff. Collapse any two
and one of those failures stops being visible.

## What cux read, and what somebody claimed

The 15A audit found the hole this phase closes. `task.Result`'s factual fields were
whatever the caller passed — including a `Verified` boolean it set itself — so a
session could report a HEAD it invented and `cux tasks show` would print *"verified
by cux"*.

`GitFacts` is now produced by `Capture` and by nothing else. There is no exported
constructor that takes one. The author's account lives in `Summary`, labelled
asserted, and rendered as such.

The demo made this concrete: the agent's summary said *"All tests pass."* cux ran
them and they failed.

## Identity is the commit

```
ID = sha256(project, taskID, base, head, target)
```

The **branch name is deliberately absent**. Names move, and a review bound to a name
would follow it to a commit nobody read. Change the work and you get a new
candidate; the old one keeps its facts, its checks and its reviews as history.

A candidate whose stored facts no longer hash to its id has been edited since
capture — `Matches()` says so, and `Decide` refuses it outright, because every
review attached to it was of different work.

## Evidence cannot follow the work

Verification and review each carry the head they were of.

- Attaching one from a different commit is **refused**, not filed as stale. A caller
  doing that has a bug, and quietly storing the result would leave that bug
  producing records that look like evidence.
- Counting ignores anything whose head differs, so a hand-edited store or a restored
  backup cannot smuggle one in either. Stale records are **shown**, never counted.

## Verified means cux ran it

`Run` fills `ExitCode` from a process. A check that fails is not an error — it is
the answer; returning one would make *"the tests found a bug"* and *"cux could not
run the tests"* the same thing, and only the second is a malfunction.

No stdout is stored. A failing check keeps the **tail** of its output, because a
test runner's verdict is at the bottom and its chatter is at the top.

### Two bugs the demo found here

A human approved a candidate whose tests had demonstrably failed, and `cux review
status` said **ready to propose** while printing **"1 passed"**.

- `Decide` consulted only the checks the **policy** named, and the project had no
  configured policy. A policy says what must *run*; it does not get to un-know a
  failure that already happened. Importance is recorded on the result at the moment
  it ran, so results are consulted too.
- `Describe` counted `len(Fresh)` — results, not passes. A summary line that reports
  the opposite of what happened is worse than no summary line.

## A reviewer is not the author

Not a different provider, not a different account — a different **session**, because
the same session reviewing its own work is one conversation grading itself.

A human is always independent, and is **never given a fake session** to make the
check pass by accident. §16: a person is not a session.

Enforced twice: at attach, and again at counting, because the counting layer is what
a hand-edited store meets.

## Reviewers cannot touch the author's work

```
candidate SHA → git clone --local → reviewer
```

A clone, not a linked worktree. A worktree's `.git` is a *file* into the author's
repository, so the two share objects, refs and metadata — and a reviewer's runtime
that writes anything git-shaped writes into the author's repository. A clone
hardlinks objects, costs about the same, and shares nothing.

For a model reviewer the runtime also gets a **read-only sandbox**, and the pack ends
with an explicit read-only instruction. Three layers, because a model told *"do not
edit"* will still try to fix what it finds — helpfully, in somebody else's tree.

Mergeability is tested the same way. `git merge --no-commit` in the active checkout
leaves conflict markers in real files and a half-merged index, and a crash between
the merge and the abort leaves them there.

## Drift is not one thing

| | meaning | blocks? |
|---|---|---|
| `none` | the target has not moved | no |
| `ahead` | the target moved, elsewhere | **only if it touched the same files** |
| `conflict` | it no longer merges | yes |
| `unknown` | cux cannot tell | yes |

Unrelated drift does not block — the reviewed diff still describes what would land.
Drift on a file this candidate also changes does, because it does not.

*Cannot tell* is a real answer and blocks. A candidate that looked ready on the
strength of a failed lookup is the failure this is arranged around.

## The decision is not the reviewer's

An approval means *I see no blocking issue in this diff*. It cannot mean *merge* —
the reviewer did not look at whether the tests pass, whether the target moved,
whether it still merges, or whether the remote is proposing the same commit they
read. `cux review approve` says so in as many words.

Blockers are reasons, never `false`:

```
f939fcd061fe is not ready to propose into main

  ✗ required check "tests" failed
```

## The remote is an adapter at the edge

A repository with no remote has candidates, verification, review and a decision.
`RemoteState` is simply absent.

Two fields carry the weight. `HeadSHA` — if a push moved the branch after review,
the remote is proposing something nobody read. `CISHA` — separate from `HeadSHA`
because CI lags, and reading the previous commit's green tick as this commit's is
"CI passed yesterday".

Nothing in cux contacts a remote. **No PR is created, nothing is pushed, nothing is
merged.**

## Integration means the target has it

`MarkIntegrated` takes the target's **observed** commit and refuses unless the work
is actually in it. An API returning 200 is not integration.

## Protected paths

A path-prefix list, not a classifier. §46: a hidden AI judgement about what counts
as security-sensitive would be the opposite of inspectable. Changes under
`internal/creds/`, `internal/codexstore/`, `internal/codexactivate/`,
`internal/ownership/`, `internal/redact/` and `scripts/sabotage` need two approvals.

## Live result

Codex reviewed a change attributed to Claude, in an isolated clone:

> `VERDICT: request-changes`
> `FINDING: calc.go: Average omits the final element because the rewritten loop stops at i < len(xs)-1.`

377 bytes left cux. Synthetic code — no cux source crossed vendors.

The test nearly lied about it. Its first version asserted against `thread/read`,
whose response echoes the prompt, so both assertions matched text the test had
written. Every transcript holds the prompt as well as the reply, so the fix is
structural: read the rollout's `agent_message` records, and refuse outright if the
prompt appears in what is about to be asserted on.

## Commands

```
cux review                         what is waiting, and what blocks it
cux review capture --task <id> --target main
cux review verify <cand> --name tests -- go test ./...
cux review pack <cand>             what a reviewer would be shown
cux review approve|request-changes|reject <cand>
cux review status <cand>           may this be proposed, and why not
```

## What this is not

No PR creation · no push · no merge · no rebase to make a check pass · no automatic
conflict resolution · no reviewer that edits · no `#19`.

Each of those produces a different commit from the one somebody reviewed.
