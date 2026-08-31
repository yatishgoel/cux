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

---

# Phase 13J — the security sweep

Run at `45d21a9`, on a clean tree, with nothing else in flight.

```
202 sabotages ran: 200 caught + 2 survived + 0 inconclusive
manifest holds 202 sabotages
```

38 of those are new in Phase 13, and **every one was caught**. The manifest total,
the number that ran, and the three outcomes all agree — the runner prints the
equation rather than three numbers a reader adds up, because that addition went
wrong once before.

## What was attacked

Grouped by the claim it would falsify.

**Credentials (S167–S172, S194–S195).** An access token stored. A refresh token
stored. An `Authorization` header stored. A `.env` secret assignment stored. A
private key stored. A finding that quotes the credential it matched. Redaction
substituted for refusal. Memory written world-readable, and its directory too.

**Epistemic integrity (S173, S174, S199, S200).** A model assertion marked
machine-verified. A model proposal becoming an accepted decision automatically. A
human statement demoted to a proposal. A receiver told nothing about which claims
were verified.

**Currency (S175–S178, S202–S203).** An unaccepted proposal in a pack. A superseded
decision in a pack. A stale code fact presented as current. A decision going stale
because the code moved. An observation from another worktree presented as checked
here, and the same in a bounded pack.

**Isolation (S179, S180, S201).** Workspace A's memory visible in workspace B. A
workspace id escaping the memory root. Two worktrees of one repository failing to
share the project's decisions.

**Durability (S181–S183, S188–S191).** Concurrent writers losing an update. A
corrupt store silently reset. A newer version misread instead of refused. A
hard-deleted entry surviving. Supersede overwriting instead of preserving. An entry
superseded twice, orphaning the first replacement. An entry growing without bound.

**Bounds and binding (S184–S187, S192–S193).** An unbounded pack. A pack that
dropped entries silently. A previewed pack matching a mutated one. A pack hash that
is not stable across two builds of the same knowledge. A transcript summary
submitted as memory. A mutated pack recorded as injected.

**Wiring (S196–S198, S204).** A handoff carrying project memory without a new id.
The verified half mined into memory. `cux memory` falling through to the wrapper
instead of being dispatched. Production code injecting a pack into a provider.

## Three sabotages had to be fixed before they proved anything

Recorded because "the sabotage did not compile" is the failure mode that most looks
like success.

- **S181** removed the lock acquisition, leaving `lockfile` imported and unused. It
  now acquires and immediately unlocks — the mutual exclusion is genuinely gone and
  the file still builds.
- **S204** put an import after a declaration. It now edits the import block and adds
  the function separately, using the manifest's two-edit form.
- **S198** was a no-op: it added `_ = s` while the store was still used two lines
  later, so it attacked nothing and survived. Chasing that found a real gap in what
  the audit checks — `TestTheMemoryChainReachesACommand` verifies an **import**, and
  an import cannot be removed and still compile. So S198 now removes `"memory"` from
  `knownSubcommands`, which is the actual failure mode: `cux memory` falls through
  to the wrapper and silently becomes a Claude prompt. `TestEveryKnownSubcommandIsDispatched`
  catches it.

## The two survivors are not new

`S03` and `S10` have been reported by every audit since Phase 7 and are unchanged
here. Neither touches anything Phase 13 modified.

- **S03 — `refuseExistingDestination`.** Masked because Go's `os.Rename` refuses any
  existing destination, on darwin and Linux alike (probed on both). Kept because it
  refuses *before* the credential is copied.
- **S10 — `credentialIsPrivate`.** Masked because the copy is created `O_EXCL|0600`;
  `umask` can only remove bits.

Both are defence in depth behind a stronger layer, both were checked empirically
rather than argued away, and both are recorded rather than removed.

## One property could not be sabotaged, and that is stated rather than claimed

**"Switching account or provider does not change what a project knows."** There is
no edit that breaks it, because account and provider do not appear in the memory
path at all — `work.ProjectID` is built from the git remote and nothing else.
`TestChangingAccountDoesNotChangeTheWorkspacesMemory` pins it, but the sweep cannot
demonstrate the test would fail, so the property rests on structure rather than on
coverage. That is a stronger guarantee than a caught sabotage, and a different one;
conflating them would overstate what this sweep proves.

## An incident, recorded

The first attempt at this sweep was started while Phase 13 edits were still
uncommitted. The runner's `restore()` reverted them mid-run — `work.ProjectID` and
two memory files had to be written twice.

Nothing committed was lost, and `SABOTAGE-IN-PROGRESS` was in the tree throughout,
exactly as designed. The failure was procedural and the marker's own comment already
states the rule that was broken: **the working tree is not the code while a sweep is
running.** The marker warns a human who commits mid-run; it cannot stop an author
who edits mid-run. Worth knowing, and worth not repeating.
