# Phase 13A — What cux already persists

Audited at `8d18e24030d761aebb8317868526c2733232050a`, before any memory code was written.

The rule for this document, from §2 of the brief: *do not create a second storage
system without understanding the first.* cux already owns nine durable stores. Most
of what Phase 13 needs has a precedent here, and the two places where it must
deviate are worth naming before the deviation happens rather than after.

---

## The nine stores

| Store | Path | Written by | Lifetime | Lock | Schema | Scope |
|---|---|---|---|---|---|---|
| State | `$ROOT/state.json` | `store` | permanent | global `.lock` | `version: 1` | user |
| Claude account backups | `$ROOT/accounts/NN-email/oauth.json` | `store`, `creds` | permanent | global `.lock` | none | account |
| Codex slots | `$ROOT/providers/codex/accounts/…` | `codexstore` | permanent | per-account lock | `version: 1` | account |
| Usage cache | `$ROOT/usage-cache.json` | `usage` | refreshed, never pruned | global `.lock` | **none** | user |
| Swap history | `$ROOT/swap-history.json` | `history` | capped at 1000 | `.history.lock` | **none** | user |
| Session registry | `$ROOT/runtime/<pid>.json` | `registry` | dies with the PID | none — single writer | **none** | machine |
| Ownership domain | `<domain>/registry.json` | `ownership` | permanent | per-domain | yes | machine |
| Config | `$XDG_CONFIG_HOME/cux/config.json` | `config` | permanent | none | **none** | user |
| Update cache | `$ROOT/runtime/…` | `updater` | TTL | none | **none** | user |

Every one goes through `atomicfile.Write` at `0600`, and every directory is created
`0700`. That is not a coincidence — `switcher/fsutil.go` exists specifically to make
`0700` the only mode a `MkdirAll` in that package can use, and
`paths/provider_ensure.go` goes further and repairs an existing directory's mode
because `MkdirAll` does not.

**Phase 13 inherits all of this and invents none of it.**

---

## What the existing stores get right, and Phase 13 copies

**`atomicfile.Write`.** Temp file in the destination directory, `fsync`, rename,
then `fsync` the *directory* — the last step added in #123 because a file's own
fsync does not promise its name survives. A reader sees old content or new content,
never half a file. Phase 13 has no reason to do anything else.

**Lock granularity is a considered decision, not an accident.** `paths.go` explains
why `HistoryLockFile` is deliberately *not* the global lock: `monitor.refreshAll`
holds the global lock across its entire HTTP fan-out, so anything sharing it queues
behind a usage sweep. `paths/provider.go` makes the same argument at greater length
for per-provider locks — with a margin of zero, one degraded account does not make a
concurrent swap *wait*, it makes it *fail*.

Memory writes will originate from session-completion paths that may run while a
usage sweep is in flight. **A memory lock must therefore be its own file**, and for
the additional reason that memory is workspace-scoped: two workspaces have no reason
to exclude each other at all.

**Schema versioning where it was thought about.** `store` and `codexstore` both
carry `version: 1`, and `codexstore` *refuses* a version it does not recognise
rather than misreading it. That is the model. Note that four of the nine stores have
no version field — usage cache, history, config, registry — which is a real gap in
the existing tree, and §20 makes it non-negotiable that Phase 13 not add a fifth.

**Bounded growth as a first-class concern.** `history.MaxEntries = 1000`, dropping
the oldest. `work.MaxObjective = 500` and `work.MaxLineage = 50`. `handoff`'s
`MaxObjective`/`MaxItems`/`MaxItemLength`/`MaxChangedFile`. The comment on
`work.MaxObjective` states the reasoning exactly: *without a bound the objective
becomes the place somebody pastes a design discussion, and then cux is storing
conversation content it promised not to.* Every Phase 13 field needs the same
treatment.

---

## Finding 1 — `work` and `handoff` have no production caller

The most important result of this audit, and it changes Phase 13's plan.

```
$ grep -rl 'internal/handoff"' --include='*.go' .
internal/handoff/live_test.go

$ grep -rl 'internal/work"' --include='*.go' .
internal/handoff/capture.go
internal/handoff/envelope.go
internal/handoff/live_test.go
```

`internal/handoff` is imported by **exactly one file, and it is a test**.
`internal/work` is imported only by `handoff` and by tests. Nothing under `cmd/`
constructs a `work.Item`, records a `Transition`, or builds an `Envelope`.

Phase 12's live proof was real — one cross-provider handoff was performed and
completed — but it was driven by a test harness, not by a command. **There is no
work store.** A `work.Item` exists for the duration of a function call and is then
garbage.

The codebase already has a convention for stating this kind of thing rather than
letting it pass: `audit.TestThreadMigrationHasNoProductionCallerYet` asserts the
absence deliberately, so the gap is a recorded fact instead of an oversight. The
same honesty is owed here.

### Update, 13D

`internal/work` now has a production caller: `cux memory` and `cux remember` use
`work.Workspace` for identity and `work.Head` / `work.ChangedSince` to judge
staleness. The audit test was narrowed to `internal/handoff` accordingly — which
is still imported by nothing but its own live test, and stays named until 13G
wires it.

What did **not** change is the conclusion below. There is still no work store, and
memory still anchors on `WorkspaceRef` rather than on a `work.Item`.

### Consequence for Phase 13

§26 says *connect memory to Phase 12 work lineage*. Taken literally that would hang
durable state off a structure that is not durable and is not reachable from any
command — memory that could only ever be exercised by a test, which is what §60
exists to forbid.

So the anchor is the one §3 actually names: **`WorkspaceRef` → `ProjectMemory`.**
`work.WorkspaceRef` is a pure function of a directory — `work.Workspace(dir)` — with
no storage behind it, so it is available to any command without a work store
existing first. `WorkID` becomes **provenance on an entry**, exactly as §26's second
half says, rather than the thing memory hangs from.

That ordering also happens to be right on the merits. Memory belongs to the
workspace and outlives every work item in it (§53). Anchoring on `WorkID` would have
trapped knowledge inside one item, which §26 explicitly forbids in its last line.

---

## Finding 2 — the registry keeps no record of a finished session

`registry` writes one file per wrapper PID and `List` deletes entries whose PID is
gone. That is correct for its purpose — it answers *what is running now* — but it
means cux has no durable record that a session ever existed.

#37 named this gap in its own table before Phase 12 was written, and it is still
open. It bounds what Phase 13 can promise: a memory entry may carry a `SessionRef`
as provenance, and that reference may point at a session nothing can resolve any
more. Provenance must therefore be **self-describing** — carrying the provider, the
id, and when it was captured — rather than a key into a table that has already
forgotten the row.

---

## Finding 3 — redaction is correct and in the wrong package

`handoff/redact.go` is the machinery §12 requires Phase 13 to reuse. It is good:
eleven high-confidence patterns, every one anchored on a *structural* marker — a
header name, PEM armour, a vendor prefix, a JSON field name — rather than on
entropy. The doc comment explains why entropy was rejected: redacting a commit hash
or a UUID *"would destroy the asserted context's usefulness while protecting
nothing, and a receiver that gets a summary full of `[REDACTED]` stops reading it."*

It is also applied field-by-field rather than to a serialised blob, so a redaction
can never merge two entries or break the structure.

The problem is only its address. It is unexported machinery inside `handoff`, and
Phase 13 needs the same scanner in `memory`. Copying it would create the second
scanner §12 forbids, and the copy would drift.

**13A extracts it to `internal/redact` and leaves `handoff.Redact` as a delegating
wrapper**, so no behaviour changes and no caller moves.

### The policy does change, and deliberately

`handoff` **redacts**: a credential-shaped string becomes `[REDACTED]` and the
envelope is still sent, with a count so the reviewer knows filtering happened. That
is right for a preview a human is about to read.

§12 requires the opposite for durable storage: *prefer rejection over silently
storing a redacted credential blob.* Same scanner, opposite verdict. `internal/redact`
therefore exposes the detection — what matched, and where — and each caller decides.
`handoff` replaces; `memory` **refuses the write**.

The reason for the asymmetry is lifetime. A redacted preview is read once. A
redacted durable entry is a permanent record that something credential-shaped
reached a store that promised to hold none, and the honest response to that is to
not have the record.

---

## Finding 4 — nothing in the tree is workspace-scoped

Every existing store is scoped to the user, an account, or the machine. Not one is
scoped to a project. `store.Projects` is the closest thing, and it maps a directory
to an *account pool* — it is account scoping keyed by path, not project state.

So the cross-workspace isolation §3 demands has **no precedent to inherit** and no
existing test that would catch a leak. It has to be built and proved from nothing,
which is why "workspace A's memory is visible in workspace B" is on the sabotage
list rather than assumed.

`store/projects.go`'s `dirContains` is the one useful primitive — #37's table
already calls it *"the correct boundary primitive"* — but it answers a containment
question about paths, and workspace identity is deliberately **not** a path
(`work.Workspace` builds it from the git remote and worktree so it survives a move
and separates two worktrees of one repo). Phase 13 keys on `WorkspaceRef.ID`.

---

## Decisions this audit settles

1. **Format: JSON.** Every store in the tree is JSON; `usage-cache.json`'s format is
   documented as a user-facing contract. SQLite would be the first binary store, the
   first cgo-or-pure-Go dependency decision, and the first thing a user cannot read
   with `cat`. §56 wants memory inspectable. JSON is what this repo does.
2. **One file per workspace**, under a `memory/` root keyed by `WorkspaceRef.ID`,
   with the workspace's identifying fields written inside the file so a directory
   name is never the only record of what it holds.
3. **Its own lock per workspace**, for both reasons above: never queue behind the
   global fan-out, and never make two unrelated projects exclude each other.
4. **`version` from the first commit**, refused rather than guessed at when unknown,
   following `codexstore`.
5. **`0700` directories, `0600` files**, via the existing helpers.
6. **Anchored on `WorkspaceRef`, not `WorkID`** — Finding 1.
7. **One redaction scanner, two policies** — Finding 3.

## What Phase 13 must not reuse

- **The global `.lock`.** Explained above; the existing comments make the case
  better than a new one would.
- **`registry`'s no-lock single-writer model.** It is correct there because one
  wrapper owns one PID file. Memory has many writers per file by design — §19 is a
  requirement, not a hazard to be avoided.
- **`work.Item` as an anchor** — Finding 1.
