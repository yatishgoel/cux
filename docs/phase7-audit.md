# Phase 7 safety audit

**Issue #117. Audited at the merge of #57, #58, #113, #114, #115 and #116.**

The claim under audit:

> cux can hold multiple independent Codex account slots without one slot
> stealing, rotating, corrupting or overwriting another account's credentials.

This document says which parts of that are **proven**, which are
**operationally asserted**, and which are **not established**. The three are
kept apart deliberately, because the failure this phase exists to prevent is
silent: two holders of one rotating refresh token do not collide loudly, they
collide once and log somebody out permanently.

---

## How the evidence was produced

Two things, and neither is worth much alone.

**Tests** say what must be true. A green suite proves nothing about a property
nobody asserted, so tests are not the evidence — they are the claim.

**`go run ./scripts/sabotage`** breaks each guard on purpose and requires a
test to notice. A sabotage that survives names a claim with no test behind it.
Every sabotage must compile; one that does not proves nothing, and the runner
reports it as inconclusive rather than as caught.

The runner refuses to start on a dirty tree, reverts every edit, and restores
on `SIGINT` — a sabotage left in the working tree is a booby trap for the next
command.

---

## Result

**15 sabotages: 13 caught, 2 survived, 0 inconclusive.**

| | property | outcome |
|---|---|---|
| S01 | The credential namespace is provider-scoped | caught |
| S02 | Two slots cannot share one managed home | caught |
| S03 | A capture destination cannot be a pre-existing path | **survived** |
| S04 | A removal cannot follow metadata out of the managed root | caught |
| S05 | A removal cannot be redirected by a directory swapped after the checks | caught |
| S06 | Two slots' usage readings cannot cross | caught |
| S07 | Identity is never email | caught |
| S08 | The capture copies rather than moves the native login | caught |
| S09 | Metadata is not registered before the identity is verified | caught |
| S10 | A managed credential is not world-readable | **survived** |
| S11 | A capture out of a cux-managed home is refused | caught |
| S12 | The store write happens before the credential is exposed | caught |
| S13 | Custody cannot claim what it did not establish | caught |
| S14 | The provider lock is taken before the store is loaded | caught |
| S15 | The usage cache key separates two slots | caught |

### The two survivors

Both are **defence in depth masked by a stronger layer**, and both were checked
empirically rather than argued away. Neither is removed, because each refuses
*earlier* than the layer that masks it — and earlier matters when the thing in
between is a credential being written to disk.

**S03 — `refuseExistingDestination`.** Removing its call leaves the suite
green because `os.Rename` refuses **any** existing destination.

The first theory was that this was platform-specific: POSIX `rename(2)`
replaces an empty directory silently, so the guard should be load-bearing on
Linux even if masked on macOS. That theory was wrong. Probed on both — macOS
natively, Linux in a container — Go's `os.Rename` returns `file exists` for an
empty destination directory on each. The guard is masked everywhere.

It stays because it refuses **before** `MkdirTemp` and before the credential is
copied. Without it a capture writes a real token to disk and then rolls it
back, and every rollback is a chance to delete the wrong thing.

**S10 — `credentialIsPrivate`.** Removing its call leaves the suite green
because the copy is created with `O_EXCL|0600`: the mode is set at creation,
`umask` can only remove bits, and no test can produce a loose copy without
first breaking the creation itself.

It stays as a check on a future change to `CopyLoginInto`, and on a filesystem
that does not honour the creation mode. **It is not covered by a test, and this
document does not claim it is.**

---

## What is proven

Each of these has a test that fails when its guard is removed.

**No shared auth.** Two slots' `auth.json` differ by content and by real path —
compared with `os.SameFile`, which sees a hardlink no path comparison can. Two
slots cannot be recorded over one directory whether it is spelled identically,
lexically differently, through a symlink inside the accounts root, or in the
two Unicode normalisations of one macOS directory name.

**Native `~/.codex` is never written.** Proven by hashing, as #117 requires,
not by reading the code — reading proves that the calls I looked at do not
write; hashing proves nothing does, including a write that was undone before
anyone noticed. Every file's content is hashed, every directory's own mtime
recorded (the kernel bumps it on create *and* unlink, so a
create-then-delete still shows), and the whole lifecycle — capture, list,
alias, a refused duplicate capture, remove, re-capture — runs between the two
fingerprints.

Also verified against the real login on the maintainer's machine: 8,724 entries
under `~/.codex` hashed before and after a full `cux codex add` → `list` →
refused duplicate → `remove` cycle, byte-identical, with `auth.json` at
`84bfbfe8…` throughout.

**Locks are provider- and account-scoped.** The same slot serialises; a
different slot is not blocked by it; Claude's global lock, the Codex provider
lock and each Codex account lock are distinct files on disk; Claude is refused
a provider lock explicitly rather than silently given a second one nobody
takes; a traversal in a provider id cannot put a lock outside cux's root; and a
released lock is immediately reacquirable.

**No secret anywhere.** Every credential field in the fixture is a *distinct*
sentinel, so a leak names which one escaped. Swept across the capture result at
`%v`/`%+v`/`%#v` and as JSON, the store in memory and on disk, the rendered
list, four real error paths, the account ref and the custody record — plus a
sweep for any `eyJ`-prefixed token.

`accounts.json` is checked against an **allow-list** of keys, not a deny-list.
A deny-list is what let an earlier version pass: a field named `Material`
holding an opaque refresh token walked straight past a scan for `token`,
`secret` and `eyJ`. The allow-list earned its keep on its first run by failing
on `lastUsed`, a field I did not know the struct had. (It is a `time.Time`, so
it is fine — but a deny-list would have said nothing.)

**Permissions.** Asserted over the whole chain from the cux root down, not just
the file: a 0600 `auth.json` inside a 0755 directory is readable by anything
that can open it by name. Skipped on Windows, where `FileInfo` reports 0666 for
any writable file — and skipped via `runtime.GOOS`, not `os.Getenv("GOOS")`,
which is a build constant that is never in the environment. Sweeping for that
mistake found one still live in `internal/signals`; it is fixed here.

---

## What is operationally asserted, not proven

### One writer per refresh lifecycle

**This is the highest-risk invariant in the phase, and it is not provable.**

Two copies of one rotating refresh token are indistinguishable. Establishing
which holder "owns" the lifecycle means spending a single-use credential to
find out who wins — which is the experiment that logs somebody out. So cux
does not claim ownership, and the code says so in four separate facts rather
than one boolean:

| fact | after a capture | why |
|---|---|---|
| `Captured` | true | it was just done |
| `IdentityVerified` | true | read back from the copy |
| `AccessTokenUsable` | **false** | nothing tried the token |
| `RefreshOwned` | **false** | establishing it would spend the token |

`RefreshOwned` and `AccessTokenUsable` are never set to `true` anywhere in
production code. `cux codex list` renders this as `held`, never `ok` or
`owned`, and `cux codex add` tells the user in as many words that cux holds a
copy of a token Codex rotates and does not claim to own it.

**The rule, stated plainly because it cannot be enforced:** after a capture,
two copies of one rotating refresh token exist on the machine. Only processes
launched with a slot's own `CODEX_HOME` may use that slot's credential. cux
never launches Codex from a managed home in this phase, and never refreshes a
Codex token — a 401 is reported, not repaired.

**The limitation:** nothing in cux can stop the user's own `codex` process from
refreshing the native token, at which point cux's copy is dead. `cux codex
list` cannot tell you that has happened, because finding out means trying the
token. There is currently no supported way to re-capture afterwards
(**#124**).

### The duplicate refusal is scoped to one `accounts.json` — RESOLVED in Phase 7.5

*This section described the state at the Phase 7 merge. #122 was fixed in
Phase 7.5; `internal/ownership` now anchors a claim registry outside any backup
root, on the passwd home, so two roots for one OS user on one machine do see
each other. What follows is kept because it is the reasoning the fix answers.*

Every guard runs against the loaded store, and the provider lock is a file
inside the same backup root. A second backup root is a second document with a
second lock: capturing the same native login under two `HOME`s succeeded twice,
and neither store could see the other. Reproduced during review of #114.

Reachable without an attacker — a container with a different `XDG_DATA_HOME`,
a restored `~/.cux` mounted alongside, `sudo -H`. **All three now resolve to one
ownership domain and are refused.** What remains outside the guarantee:
different OS users, different machines, and a `~/.cux` tree copied to another
machine. See `docs/ownership-domain.md`.

### Advisory locks

`flock` on a network filesystem may be a no-op. The argument that this is
survivable is load-bearing and therefore written down: two unserialised
captures pick the same slot number and therefore the same home directory name,
so the second rename fails rather than overwriting. Worst case is a failed
capture, not two records over one credential.

---

## What is not established

- **Whether the Codex binary considers itself logged in from a managed home.**
  Phase 7 never launches it. A managed home holds `auth.json` and no
  `config.toml`, which is what cux's own reader needs — but "cux can read it"
  and "Codex accepts it" are different claims, and answering the second by
  assumption is how a phase ships a home that does not work. Phase 8.
- **A native forced-workspace pin does not follow the copy.** A managed home
  carries no config, so capture evaluates that pin against the *source*.
  Recorded rather than hidden.
- **Durability across power loss.** `atomicfile` fsyncs contents but not the
  parent directory, so a rename can be lost (**#123**). Capture's ordering
  makes the surviving half the safe one — a record naming a home that was never
  created, rather than a home no record names — but that is mitigation, not
  correctness.

---

## Findings raised by this audit

| finding | disposition |
|---|---|
| Capture had no user-reachable command; Phase 7's central capability was unreachable | fixed here — `cux codex add` |
| `os.Getenv("GOOS")` in `internal/signals`: a build constant read as an env var, so a Windows-only skip never fires | fixed here |
| `refuseExistingDestination`'s call site uncovered | recorded as defence in depth; the platform theory behind the first fix attempt was tested and proved wrong |
| `credentialIsPrivate`'s call site uncovered | recorded as defence in depth, uncovered |

## Running it

```
go run ./scripts/sabotage           # all of them
go run ./scripts/sabotage S04 S05   # only these
go test ./internal/audit/           # the cross-cutting invariants
```

The manifest lives in `scripts/sabotage.json`. When a guard moves, its anchor
stops matching and the runner reports **inconclusive** rather than passing —
a stale manifest is a silent loss of coverage, and this is the one thing worse
than a survivor.
