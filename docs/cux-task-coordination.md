# Task coordination

Who owns what, and when somebody else may safely pick it up.

## The one principle

**Task ownership is explicit.** Two live agents must never have to infer *"I
suppose nobody else is working on this."*

```
                    PROJECT (a git remote)
                            │
                    ┌───────┴───────┐
                    │  task store   │  who owns what, and what is stuck
                    └───────┬───────┘
             ┌──────────────┴──────────────┐
             ▼                             ▼
       Task A  owner: Claude C1      Task B  owner: Codex X1
       state:  running               state:  awaiting-human
       lease:  until 15:42           lease:  expired — still owned
```

## Why a new type, and not one of the four that already existed

| | supports an atomic claim? |
|---|---|
| `memory.Entry{NextAction}` | no — anything may write it |
| `work.Item` | no — `Session` is a description, not a claim |
| `registry.Entry` | no — self-reported, unlocked, deleted with the PID |
| `handoff.Envelope` | no — a payload, not a holder |

Adding one to any of them changes what it is. `docs/phase14-task-audit.md` is the
full audit.

## A claim is compare-and-swap, not a field assignment

Two sessions *will* race for the same ready task. Last-write-wins resolves that by
giving it to **both** — each writes its own name and reads back its own name, and
the failure is silent until two agents are editing one checkout.

So: the caller says which `Version` it read; the store checks that version is still
current **and** that nobody holds the task; both inside the project's file lock.
A claim that does not name a version is **refused** — that is last-write-wins with
extra steps.

Verified with eight real **processes**, not goroutines: a flock is held by an open
descriptor, and an in-process race can pass against a lock that excludes nothing.

## The identity is the session

Not a provider — two Claude sessions are two agents. Not an account — one account
runs many sessions, **and there is a test for that**, because it is the case that
looks safe. Not a PID — recycled, and outlived by a Codex thread. Not a name —
nothing mints one uniquely.

`provider.SessionRef` carries the provider alongside the id, because two providers
mint ids independently and nothing stops the strings colliding. Half an identity
matches nothing.

## Owner health: four words, no new daemon

The registry already carries the evidence and is already provider-neutral. One
function maps it, and everything provider-shaped stops there.

| | meaning | stale? |
|---|---|---|
| `healthy` | the session is live and progressing | no |
| `awaiting-human` | live, and waiting on a person | **no** |
| `lost` | the view was exhaustive and it is absent | yes |
| `unknown` | cux cannot see | yes |

**`awaiting-human` is the load-bearing one.** A turn stopped for an approval emits
nothing, so a lease-only view reads it as dead — and reassigning work because its
owner is politely waiting for the user is the worst possible reading of silence.
It is *native*, from the runtime's own flags, never inferred from quiet.

**A live session outranks its own expired lease.** Wall clocks jump; a lease that
could displace a demonstrably running owner is how a sleeping laptop hands live
work to somebody else.

**`unknown` is a real answer.** The registry is machine-local, so a claim made
elsewhere names a session it never saw. The zero `Reality` therefore declares
nothing lost — otherwise every caller who forgot to populate it evicts everybody.

## Detecting is not deciding

- `Reconcile` **changes nothing**.
- `MarkLost` records an observation, once per loss rather than once per poll, and
  does **not** release the task.
- `Reclaim` is its own operation, and refuses anything but `lost`. *"I cannot see
  the session"* is not grounds for taking work away.

An AST guard enforces the general form: any method that clears an owner must take
either a session (who is acting) or a `Health` (what was observed). The function
that must never exist is the fifth one — four lines, looks like a tidy-up, evicts a
live agent the first time a laptop sleeps.

## Transfer: one write, no gap

Two states must never exist: **no owner**, and **two owners**.

```
VerifySourceOwnsTask → PrepareEnvelope → Approval → ResolveDestination
   → StartDestinationSession → VerifyDestination → ┃Transfer┃ → RecordTransition
```

Everything left of `Transfer` may fail, and the source keeps the task. `Transfer`
itself is a single compare-and-swap: release and claim are the same statement.

`TransferKind` is **not** the caller's choice. Codex across accounts is a
`Handoff`, because `#19` is UNRUN — it becomes `SwitchAccount` the day that changes
and not before. Same account, different session is also a handoff: a new session is
a new conversation whoever pays for it.

## Worktree safety

Today every entry point uses `os.Getwd()`, so **two agents in one checkout is the
default and nothing would notice**.

- Write intent is the **zero value**. A task that forgot to say what it does is not
  assumed harmless.
- Two writers on one execution workspace: **refused**.
- Readers share freely.
- Release, finish and cancel all give the checkout back — a lease outliving its task
  blocks every future writer for no owner.
- A session declaring a directory other than the task's pin is **refused**, not
  silently overridden: cux will not lease one directory while work happens in
  another.

cux does **not** create worktrees. §26 — the semantics come first.

## Policy decides and stops

`Decide` starts nothing, spends nothing, writes no ownership. Every input is a fact
somebody can check — a pin, a quota reading, a dependency, a lease. No model is
asked what it thinks: a scheduler whose reasoning cannot be printed is one nobody
can debug at three in the morning.

- An **active** task is never recommended for reassignment, even when its owner is
  out of quota and another account is idle.
- **Unknown quota is not empty quota.**
- The ranking is a total order, so the same inputs always give the same answer — a
  decision that named a different winner each run would make its own reason a lie.
- **A suggestion is not ownership**, and `cux tasks assign` says so in as many words.

**Assignment is not egress approval.** Moving a task to a vendor that has not had it
before sets `RequiresApproval`. That is computed from the **event log**, not the
lineage: a plain claim-then-release records no transition, so a lineage-based check
saw a brand-new task when Claude had already been given the project's context.

## Memory: linked by id, never by resemblance

Memory is what the project **knows**; tasks are what is **happening**.

- Promotion is explicit and records the entry id.
- Promotion does **not** close the entry — the project still wants the thing done.
- One next action cannot become two live tasks; once the first finishes it may recur.
- Completion closes **that** entry or nothing. Two actions reading *"Verify the
  cache schema."* and *"Verify the cache schema for v2."* are exactly what text
  matching gets wrong, silently.

## Verified vs asserted, again

`Result.Verified` says **cux checked**. A model saying "done" is a claim; a captured
HEAD and a changed-file list are evidence. `cux tasks show` renders them
differently, because §32 is worthless if the UI does not.

## What Phase 14 is not

No autonomous swarming · no agent-to-agent chat · no automatic merge, cherry-pick or
push · no distributed scheduler · no file-level locks · no collaborative multi-owner
mode · no `#19` · **no automatic reassignment of anything**.

## Commands

```
cux tasks                     what exists and who owns it
cux tasks list [--all]        include finished
cux tasks show <id>           one task, with its history
cux tasks add "<title>"       create
cux tasks add --from <mem-id> promote a remembered next action
cux tasks assign <id>         ask cux who should take it — recommends only
cux tasks release <id>        give up a stale claim (refuses a live owner)
cux tasks cancel <id>         abandon
```

Claiming, starting, blocking and heartbeating are things a **session** does through
the library, not things a person types.
