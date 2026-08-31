# Shared workspace memory

What cux remembers about a project, and — more importantly — what it refuses to.

## What it is

```
                    PROJECT (a git remote)
                            │
                     ┌──────┴──────┐
                     │   memory    │   decisions · constraints · facts
                     │   store     │   what doesn't work · questions · next actions
                     └──────┬──────┘
                            │  bounded, ranked, hashed
                       ┌────┴────┐
                       │  Pack   │
                       └────┬────┘
                ┌───────────┴───────────┐
                ▼                       ▼
         Claude session           Codex thread
```

Both providers consume the **same** pack, with the same semantics. There is no
`ClaudeMemory` and no `CodexMemory`; the knowledge is provider-neutral and only
its delivery differs.

## What it is not

**Not native provider memory.** A Claude session and a Codex thread each remember
their own conversation and neither can read the other's. That is a fact about both
runtimes, not a limitation cux engineers around: Claude persists `thinking` as the
empty string with a signature, and Codex persists `reasoning` with
`encrypted_content`. Reasoning is unavailable on both sides.

So a session receiving a pack has been given **context**, not a conversation. The
rendered pack says so in its second line, and a test asserts that line is there.

**Not a transcript.** No prompts, no tool output, no model scratchpad, and no chain
of thought. The last is an architecture rule rather than a default a later phase
relaxes: cux cannot ask a model for its reasoning and could not store it if offered.

**Not a place raw output accumulates.** 500 lines of `go test` is not a memory
entry. `Fact: TestFoo fails, observed at abc123` is.

## The six kinds, and why they are not one

| Kind | Example | Goes stale with the code? |
|---|---|---|
| decision | *We will treat 409 as idempotent success.* | **No** |
| constraint | *Must preserve compatibility with the existing CLI.* | **No** |
| fact | *The API returns 409 when a duplicate id is sent.* | **Yes**, if anchored |
| negative-knowledge | *Copying `auth.json` between Codex homes revokes the native credential.* | **Yes**, if anchored |
| open-question | *Does the same hold under another account?* | Yes |
| next-action | *Test with a second distinct account when available.* | Yes |

A decision is a **choice**; it stays true until somebody changes it, however much
the code moves. A fact is an **observation**; the tree can move underneath it.
Marking a decision doubtful because a file changed teaches a reader to ignore the
staleness marker entirely, so the two behave differently.

Negative knowledge is first-class because it is the most expensive thing to
rediscover and the first casualty of an unstructured summary. A receiver who does
not know approach X failed will try approach X.

## Verified and asserted

Carried forward from Phase 12 and enforced here rather than trusted:

- `Verified` may only be set by `SourceMachine`. A human cannot claim it, and
  neither can a model — `Entry.check` refuses the write.
- Every pack item is rendered with its status **before** the claim, so a reader who
  stops at the first clause has still been told what kind of statement follows:
  `[cux verified]`, `[stated by the user]`, `[asserted, not verified]`,
  `[asserted, possibly stale]`, `[observed in another worktree, not checked here]`.

## One lifecycle

```
proposed ──accept──▶ active ──supersede──▶ superseded
    │                   │
  reject             invalidate
    │                   │
    ▼                   ▼
 (deleted)         invalidated
```

Proposal and supersession are **one axis**, not two. Splitting them invents states
nobody means — a proposed entry that is also superseded, an invalidated one still
awaiting acceptance.

Everything a model produces enters at `proposed`, and the **store** decides that,
not the caller: `entryStatus` forces it from the source. An early version only
filled in a blank status, and a test caught what that allows — a Claude-sourced
entry arriving with `active` set was honoured, so an autonomous session could adopt
its own architectural decision by passing one field.

**Supersede keeps the old belief** and links both ways, in one locked write. "API X
requires OAuth" becoming "API X now uses service tokens" is itself knowledge: it
explains why there is OAuth code in the tree. Overwriting destroys that.

**Forget is the only operation that destroys anything.** It exists for data that
should never have been stored and for a user who asks. The CLI points at supersede
and invalidate first.

## Scope: knowledge by project, evidence by worktree

The store is keyed by `work.ProjectID` — the git remote — not by `WorkspaceRef.ID`.
Two worktrees of one repository **share the project's decisions**. Keyed per
worktree, cux would forget everything the moment somebody ran `git worktree add`.

Evidence does not follow. An anchored observation carries the worktree it was made
in, and read from a different one it reports `other-worktree`: *observed elsewhere
in this project, and not checked here*. Its own status rather than
`possibly-stale`, because the two mean different things — stale says the ground
moved under a claim checked here; other-worktree says it was never checked here.

A repository with no remote keys on its own path. Inventing a project identity for
a local-only checkout would merge unrelated directories that share a name.

**Account and provider are not part of the key.** Switching Claude account or Codex
slot does not change what the project knows.

## Staleness is derived, never stored

It is a fact about the entry **and** the tree as it is now, and only one of those is
in the file. A stored freshness is correct when written and wrong by the next
commit, with nothing to notice.

When the question cannot be answered — no git, or a commit this clone does not have
— the entry stays `current`. `work.ChangedSince` returns `nil` for *cannot tell* and
empty for *nothing moved*, and callers must not collapse them: marking knowledge
doubtful because a lookup failed is how a staleness marker becomes noise.

## Secrets fail closed

`handoff` **redacts**; memory **refuses**. Same scanner (`internal/redact`, extracted
in 13A so the store's bar could not drift below the envelope's), opposite policy.

The asymmetry is lifetime. A redacted preview is read once. A redacted durable entry
is a permanent record that something credential-shaped reached a store that promised
to hold none — and the honest response to that record is to not have it.

The refusal names the **rule** that fired, never the matched text: the caller's next
move is an error message, and an error quoting the credential would be the leak.

What must still go in is negative knowledge *about* credentials — *"`codex login`
revokes whatever refresh token it finds before starting"* is the most valuable entry
this project has, and it has its own test.

## Storage

```
$BACKUP_ROOT/memory/<project-id>/
├── memory.json      0600   entries, versioned, atomic
├── injections.json  0600   what was told to which session
└── .lock            0600   this project only
```

- **Its own lock per project.** Never queue behind `monitor.refreshAll`'s HTTP
  fan-out on the global lock — the same reasoning that split out `HistoryLockFile` —
  and never make two unrelated projects exclude each other.
- **Versioned from the first commit**, and refused rather than guessed at when
  unrecognised. Four stores in this tree shipped without a version and now cannot
  change shape safely.
- **Never reset.** A corrupt or future-versioned file is reported and left exactly
  where it is, on the read path *and* the write path. A truncated write, a hand-edit
  and a newer cux all look like "empty" to anything that responds by starting over,
  and that turns a recoverable problem into silent loss of the only copy of a
  project's decisions.
- **0700 directories, 0600 files.** Project knowledge is not world-readable.
  Windows ACLs are not asserted, only the POSIX modes.

## The pack

Bounded (12 decisions, 8 constraints, 10 facts, 12 negative, 6 questions, 6
actions; 40 total), deterministically ranked, and content-hashed.

The hash covers **content only**. An early version included `BuiltAt`, and two packs
built from identical memory a millisecond apart got different ids — so the preview a
user approved would fail its own check by the time it was injected, every time. A
guard that always fires gets switched off.

Truncation is **counted and reported**. A pack that quietly dropped nine decisions
reads exactly like a project that made three.

Retrieval is deterministic: kind, status, recency, path relevance. No embeddings and
no vector store. Path relevance **promotes** and never filters — an unanchored
decision is usually the most relevant thing in the store.

## Egress

Today there is **no automatic injection**. `cux memory pack` prints to a terminal;
the only code that hands a pack to a runtime is behind
`CUX_TEST_MEMORY_I_APPROVE`. `TestNoProductionCodeInjectsMemoryIntoAProvider`
asserts it, because the change that breaks it is small and looks like a feature —
one call in a session-start path and every `cux` invocation ships the project's
decisions to a vendor nobody chose.

Before that exists, §52's `LocalOnly` / `ProviderAllowed` / `CrossProviderAllowed`
policy has to.

## Commands

```
cux remember "..." [--kind K] [--because B] [--paths a.go,b.go]
cux memory                      a summary
cux memory list [--kind K] [--all]
cux memory show <id>            one entry, with where it came from
cux memory pack                 what a new session would be told
cux memory accept|reject <id>   adopt or discard a model's proposal
cux memory supersede <id> <new text>
cux memory invalidate <id> <reason>
cux memory done <id>            a next action was completed
cux memory forget <id>          delete permanently
cux memory export               the whole store as JSON
```
