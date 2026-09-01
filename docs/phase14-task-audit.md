# Phase 14A — What already looks like a task

Audited at `da42887`, before any task code was written.

§1's rule: *do not create duplicate task concepts.* cux already has four things
that could be mistaken for one, and the differences between them are what decide
the model.

---

## The four candidates

| | `memory.Entry{Kind: NextAction}` | `work.Item` | `registry.Entry` | `handoff.Envelope` |
|---|---|---|---|---|
| **Durable** | ✅ JSON, versioned, locked | ❌ **no store at all** | ⚠️ dies with the PID | ❌ transient payload |
| **Scope** | project (`ProjectKey`) | workspace | machine (per PID) | one transfer |
| **Provider-neutral** | ✅ | ✅ | ✅ | ✅ |
| **Lifecycle** | active → superseded/invalidated | active/idle/finished | 4 states, self-reported | none |
| **Ownership** | ❌ provenance only | ⚠️ *current* session, not a claim | ⚠️ self-declared, no claim | source → destination |
| **Production consumer** | ✅ `cux memory` | ❌ none | ✅ `cux sessions` | ❌ none |
| **Atomic claim** | ❌ | ❌ | ❌ | ❌ |

**Not one of them supports an atomic claim.** That is the gap Phase 14 exists to
fill, and it is not fillable by extending any of the four without changing what
they are.

---

## Finding 1 — `work.Item` is the closest thing, and it is not close enough

It already carries an objective, a *current* provider/session/account, a status, a
`Pinned` flag, and a lineage of typed transitions. Read quickly, that is a task.

Three things stop it being one.

**It has no store.** The 13A audit found this and it is still true: a `work.Item`
lives for one function call and is then garbage. `TestTheHandoffEnvelopeIsNotYetWiredToACommand`
records the related half.

**Its ownership field is a description, not a claim.** `Item.Session` says *which
session is currently serving this*, set by whoever called `Record`. There is no
operation two processes can race and exactly one win. §4 requires that, and
adding it to `work.Item` would change the type from a record into a lock.

**It models one session, singular.** `Item.Session` and `Item.Lineage` describe a
single thread of execution. §10 wants one objective to contain *many* tasks —
which `work.Item` cannot express, because there is only one current session field.

### What this settles

`work.Item` stays what it is: **the lineage of one objective through a series of
native sessions.** Phase 14 does not persist it, does not add claiming to it, and
does not delete it.

A **Task** is the new thing: a unit of execution with exactly one authoritative
owner, atomically claimed. It carries a `WorkID` as a **grouping key** — free-form,
not a foreign key into a store that does not exist — so §10's hierarchy holds
without inventing a Work store nobody has asked for:

```
Workspace (ProjectKey)
  └── WorkID          a grouping string on a task; no store behind it
        └── Task      durable, one owner, atomically claimed
              └── native sessions, via work.Transition
```

Tasks reuse `work.Transition` and `work.Kind` rather than defining a parallel
vocabulary. Phase 12 already decided what a handoff is and what it is not, and a
second enum would let the two drift.

## Finding 2 — a NextAction is knowledge; a Task is execution

The distinction §37 draws is real and the store layout should keep it visible.

> *"Verify the cache schema"* is something the project **knows it should do**.
> A task is something an agent **is doing or will do**, with an owner and a lease.

They are related by **explicit promotion** (§38) and never by text matching (§39).
A task records the `MemoryEntryID` it came from; completion may close that
NextAction *because of the recorded link*, not because the titles look alike.

Deliberately not automatic: promoting every NextAction into an execution queue is
how a memory store becomes a work queue, and then people stop writing down what
they learned because it turns into an assignment.

## Finding 3 — the registry is the only live evidence, and it forgets

`registry.Entry` is the one thing that knows what is happening *now*, and it is
already provider-neutral in exactly the way §6 asks for: `Live.TurnPhase`,
`Live.AwaitingHuman`, `Live.HumanReason`, `Live.Health`, `Live.LastProgressAt`.
A neutral coordinator can read those without knowing Codex has an app-server or
that Claude has signal files.

Two limits matter.

**`List()` deletes entries whose PID is gone.** So cux keeps no durable record
that a session existed — named in #37's table before Phase 12, still true. A task
whose owner has died cannot be reconciled by *looking the owner up*; it can only be
reconciled by noticing the owner is **absent**, which is a weaker and different
statement. That is why §41's honest outcome is `OwnerLost`, not "reassign".

**Entries are self-reported and unlocked.** One writer per PID makes that safe for
a heartbeat and useless as a claim. Ownership needs its own store.

**No heartbeat daemon is being written.** §6 is explicit and the registry already
carries the evidence; Phase 14 maps it onto neutral owner health and nothing more.

## Finding 4 — `AwaitingHuman` already exists, neutrally

`registry.Live.AwaitingHuman` is set from `ThreadActiveFlag ∈ {waitingOnApproval,
waitingOnUserInput}` — native, never inferred from silence. Phase 10 built it
after establishing that absence of events is not absence of a human.

§7 depends on this entirely: a task whose owner is waiting on a person is **still
owned**, and a lease that expired while `AwaitingHuman` was true must not be
treated as abandonment. Because the flag is native rather than inferred, that rule
is enforceable rather than a heuristic.

## Finding 5 — nothing models an execution workspace

Every entry point uses `os.Getwd()`: `cmd/cux/memory.go`, `cmd/cux/main.go`,
`internal/wrapper/*`. `codexsupervisor.Options.WorkDir` exists but no command sets
it, so a Codex runtime inherits the process's cwd.

So today **two agents in one checkout is the default, not an exception**, and
nothing would notice. §25–§28 need an execution-workspace concept that does not
exist yet, and §26 is explicit that worktree *creation* must not become automatic
before the semantics are proven.

Phase 14 therefore models **write intent and an execution-workspace lease** and
refuses the unsafe combination. It does not create worktrees.

---

## Decisions this audit settles

1. **A new `Task` type**, because no existing concept supports an atomic claim and
   adding one changes what each of them is.
2. **Reuse, not redefine**: `work.WorkspaceRef`, `work.ProjectKey`,
   `work.Transition`, `work.Kind`, `provider.SessionRef`, `provider.AccountRef`.
3. **A `WorkID` grouping key**, not a Work store.
4. **Its own store**, beside memory under the project directory — same durability
   rules as Phase 13, and *not* inside `memory.json`, because §13 is right that
   ownership is operational truth rather than remembered knowledge.
5. **Owner health derived from `registry`**, with no new daemon.
6. **Promotion from NextAction is explicit and recorded by id.**
7. **Execution workspaces are leased, not created.**

## What Phase 14 must not reuse

- **`memory` as the ownership store.** §13. A memory entry saying "Claude owns T"
  is a claim about the past that anything may write; ownership needs compare-and-swap.
- **`registry` as the ownership store.** Self-reported, unlocked, and deleted when
  the process dies — three properties that are right for a heartbeat and fatal for a claim.
- **`work.Item` as the task.** Finding 1.
