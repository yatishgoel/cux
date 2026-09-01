# Phase 15A — What already exists for review and integration

Audited at `972644d`, before any integration code was written.

§1's rule: inventory before creating types. The short answer is that **almost
nothing exists**, and the two things that do have a problem worth naming first.

---

## Inventory

| Concept | Exists? | Where | Durable | Machine-verified | Task-linked | Production caller |
|---|---|---|---|---|---|---|
| git branch / HEAD | ✅ | `work.Head`, `handoff.Capture` | no | ✅ | no | `cux memory` |
| changed paths | ✅ | `handoff.Capture`, `work.ChangedSince` | no | ✅ | no | `cux memory` |
| worktree identity | ✅ | `work.WorkspaceRef` | derived | ✅ | ✅ | yes |
| worktree **creation** | ⚠️ | `scripts/sabotage` only | — | — | — | not shipped |
| task result | ✅ | `task.Result` | ✅ | **no — see Finding 1** | ✅ | none |
| verification / test runs | ❌ | — | — | — | — | — |
| review | ❌ | — | — | — | — | — |
| approval | ⚠️ | ad-hoc env gates in live tests | no | — | no | tests only |
| PR | ❌ | — | — | — | — | — |
| CI | ⚠️ | `.github/workflows/ci.yml` | remote | ✅ | no | GitHub only |
| merge | ❌ | — | — | — | — | — |
| rollback | ❌ | — | — | — | — | — |

**cux has no GitHub code at all.** No `gh` invocation, no API client, no PR type.
Every PR in this project's history was created by a human or by an agent shelling
out — never by cux. That is a clean slate, and §31's warning applies from the
start: GitHub must not become the core domain.

---

## Finding 1 — `Result.Verified` is a boolean the caller sets

This is the finding that shapes the phase.

```go
func (s *Store) Finish(id string, expect int, by provider.SessionRef, ok bool, res Result) (Task, error)
```

`res` comes from the caller. `Result.Verified`, `Result.Head`, `Result.Branch` and
`Result.ChangedFiles` are all whatever the caller passes. The doc comment says
*"captured by cux, not reported"* — and nothing enforces it, because in Phase 14
nothing filled a `Result` in production at all.

So today a session can call `Finish` with `Verified: true` and a HEAD it invented,
and every downstream reader — including `cux tasks show`, which renders "verified by
cux" — would believe it.

That is exactly the collapse §10 forbids: *the agent says tests passed* becoming
*cux verified the tests passed*, by way of one field nobody checks.

### What this settles

Phase 15 does not add a verification layer on top of `Result`. It makes the
factual half **uncapturable by a caller**:

- cux reads git itself, at completion, for a write-intent task.
- `Verified` stops being an input. Where it survives, it means *cux captured this*,
  and the model's own account lives in `Summary`, which is asserted and labelled.

## Finding 2 — there are two git seams, and Phase 15 needs a third set of verbs

`work.RunGitForTest` and `handoff.runGit` are the same function written twice.
`internal/work/repo.go`'s own comment argues against exactly this — *"a second one
would let two halves of cux describe different repositories"* — and then `handoff`
has one anyway, predating it.

Phase 15 needs `merge-base`, `rev-list`, `diff --name-only A..B`, `worktree add`,
and `ls-remote`. Adding those to a third seam would make it three.

**Decision:** the git verbs Phase 15 needs go in `internal/work`, which already owns
the seam and already justifies owning it. `handoff.runGit` is left alone — it is
narrow, tested, and rewriting Phase 12's capture to prove a point is not this
phase's job — but the duplication is recorded rather than quietly extended.

## Finding 3 — nothing creates a worktree except the sabotage runner

`scripts/sabotage` creates a detached worktree per run, destroys it on every exit
path, and has nine tests proving the developer's tree is never written to.

That is the precedent §28 and §45 point at, and it is a good one: it was built after
the harness twice damaged development state, and the property it defends — *the tree
you work in is never touched* — is exactly what a reviewer needs.

Phase 15 reuses the **pattern**, not the code: the sabotage runner is a command with
its own concerns. What carries over is the shape — detached at a SHA, under the OS
temp dir, removed with `--force` plus `prune` on every exit path including a signal.

## Finding 4 — approval exists only as environment variables in tests

Phases 10, 12, 13 and 14 each gated their live experiment behind a
`CUX_TEST_*_I_APPROVE` variable. That works for a test somebody runs deliberately
and is not a policy layer: nothing durable records that a user approved anything,
and no production path consults one.

§19 and §33 need approval to be a **state cux can be in**, not a variable a test
reads. Phase 15 introduces it for the two boundaries it actually crosses — sending a
diff to another vendor, and mutating remote state — and for nothing else.

## Finding 5 — CI exists and knows nothing about cux

`.github/workflows/ci.yml` runs gofmt, build, vet, test, race, cross-platform builds
and npm test. It is triggered by GitHub on a push and reports to GitHub.

cux cannot see it, and §36 is right that local verification and remote CI answer
different questions: one says *this commit passed on my machine now*, the other says
*this commit passed on a clean machine at some point*. Phase 15 models both and
never lets one stand in for the other.

---

## Decisions this audit settles

1. **A new `internal/integrate` package.** Nothing to extend — the concepts do not
   exist.
2. **A candidate is identified by git facts**, hashed, and immutable. §3, §4: never
   by branch name, which moves.
3. **Not keyed one-to-one by task.** §43: one task, many candidates, explicit
   generations.
4. **cux captures; the model asserts.** Finding 1 is closed by removing the
   caller's ability to set the factual half, not by documenting harder.
5. **Verification and review both bind to the candidate SHA**, and go stale when it
   changes — structurally, not by convention.
6. **Reviewers get a detached temporary worktree**, following the sabotage runner's
   shape.
7. **Its own store**, beside tasks and memory under the project directory, sharing
   the project lock — because a candidate's state and its task's state change
   together.
8. **GitHub is an adapter at the edge.** A repository with no remote still has
   candidates, verification and review.

## What Phase 15 must not reuse

- **`task.Result` as the verification record.** It is one snapshot, and §13 needs
  many runs bound to one SHA.
- **`handoff.Envelope` as the review pack.** It carries an *asserted* half by
  design; a review pack's diff is machine-captured and must not sit in a structure
  whose other half invites a model to fill it in.
- **The sabotage runner's code.** The pattern, not the implementation.
