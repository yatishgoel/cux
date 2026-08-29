# The cux ownership domain

**Issue #122. Added in Phase 7.5, before any Phase 8 runtime work.**

One rotating Codex credential lifecycle must have **one managed writer**. This
document says exactly how far cux can enforce that, and where it stops.

---

## The problem a per-document check cannot solve

Every duplicate check in `codexstore` runs against the store it loaded, and the
provider lock is a file *inside* the same backup root. Two roots are two
documents and two locks, mutually invisible:

```
HOME=/a  ->  /a/.cux/providers/codex/accounts.json   -> account X
HOME=/b  ->  /b/.cux/providers/codex/accounts.json   -> account X
```

Both captures succeed. Both homes hold a copy of one rotating, single-use
refresh token. When Phase 8 launches Codex from a managed home, each refreshes
that token; one wins, and **the other slot and the user's native `~/.codex` are
permanently signed out**.

## The anchor

The fix needs somewhere to write that does not move when the backup root moves.
`paths.BackupRoot()` is derived from `$HOME` and, on Linux, `$XDG_DATA_HOME` —
which is exactly why the roots diverge.

`os/user.Current()` reads the passwd database (or the platform's directory
service), **not the environment**. Verified on macOS and Linux: with `HOME` and
`XDG_DATA_HOME` both pointed at `/tmp`, it still returns the real account and
its real home.

So the default domain is `<passwd home>/.cux-ownership`, and the accidental
cases collapse back into one domain.

---

## The guarantee

> **One managed owner per (provider, account, workspace) for one OS user on one
> machine.**

| case | covered? | why |
|---|---|---|
| a second `HOME` | **yes** | same passwd home → same domain |
| a different `XDG_DATA_HOME` (container, service) | **yes** | same passwd home |
| a restored `~/.cux` mounted beside the live one | **yes** | same passwd home |
| a second cux version writing elsewhere | **yes** | same passwd home |
| `sudo -H` | **no** | different OS user → different passwd entry |
| a different OS user | **no** | two users already have two credential stores |
| a different machine | **no** | the registry does not travel inside `~/.cux` |
| a `~/.cux` tree copied to another machine | **no** | the copy arrives with no claim; the claim's recorded `host` lets a *synced home* case be recognised, but a copied tree on a fresh machine is genuinely unowned there |
| `CUX_OWNERSHIP_DIR` set to two different values | **no** | setting it *chooses* a domain; two values are two domains, deliberately |
| a uid with no passwd entry (`--user 12345`) | **degraded** | `user.Current()` errors; the domain falls back to the backup root and `Domain()` reports `ScopeBackupRoot` so callers can say so |

`cux codex ownership` prints the domain, the guarantee for the current scope,
and every claim.

**cux does not claim universal uniqueness, and must not be described as if it
did.**

---

## What is stored

A claim is `(provider, accountId, workspaceId, root, slot, host, claimedAt)`.

**No credential material, ever.** Identity is the provider's own account and
workspace ids — the same identity `codexstore` uses, so the two cannot disagree
about what one account is.

### Why not a token fingerprint

A SHA-256 of the refresh token was considered and rejected:

- **It cannot be identity.** The token rotates, so `fingerprint(T1) ≠
  fingerprint(T2)`. It would stop matching at the first refresh — which is the
  exact moment ownership starts to matter.
- **It is credential-derived material** in a file that deliberately holds none.

Paying that cost for a check that expires on first use is a bad trade.

---

## Locking, and why the lock spans the whole capture

**The domain lock is held for the entire capture, not just the reservation.**

Independent review found the alternative reproducible: `Reserve` took the lock,
wrote, and dropped it, and the capture then ran copy → verify → store write
holding only its own root's provider lock. But staleness is decided by reading
the owning root's `accounts.json`, and **that file does not exist until the end
of the capture** — while the directory around it already does. So for the whole
duration of one root's capture, every other root judged its live claim *stale*
and took it. Eight racing roots produced six managed homes each holding a
byte-identical refresh token, with one claim in the registry.

"Reserved but not yet stored" is not a state a store file can express, so it is
expressed by holding the lock instead.

**Lock order is always domain, then provider.** `codexcapture.Capture` and
`codexslots.Remove` both take the domain lock first. The reverse in either one
deadlocks a capture in one root against a removal in another.

## Identity is a predicate, not a key

`conflicts` mirrors `codexstore.sameAccount`, where an **empty workspace is a
wildcard**: `(x,"")` conflicts with both `(x,"ws1")` and `(x,"ws2")` while those
two do not conflict with each other. The relation is **not transitive**, so no
hash key can express it — and the first version used one, which let root A
capture a login before it had a workspace and root B capture the same
`chatgpt_user_id` afterwards, both succeeding.

Two consequences follow, and both were defects until review found them:

- `Reserve` must consider **every** conflicting claim, not just the first.
  Acting on the first and returning granted a wildcard claim beside a live
  foreign owner *and* left the registry recording one account twice — which
  `load` then refuses, bricking the domain for every account in it.
- `Release` must remove **the caller's own** claim. A conflicting claim need not
  be the caller's, and first-match-wins deleted another root's while leaving the
  caller's behind as a phantom owner.

## Ordering, and why it is that way

**Reserve before the copy. Release after the delete.**

The rule is the same one capture already follows: never let a credential exist
on disk without a record naming it.

| failure point | what survives | recoverable? |
|---|---|---|
| crash after reserve, before copy | a claim with no credential | **yes** — the staleness rule reclaims it |
| crash after copy, before release | a credential with a claim | yes — normal state |
| release-then-delete (rejected) | a credential with no claim | **no** — an invisible second writer |

### The staleness rule

A claim is stale when the root it names **no longer records the account**. That
turns a crashed capture into a reclaimable slot rather than a permanent
lock-out.

It **fails closed** on every uncertainty. An unreadable root is an *owner*, not
an absence — the alternative is that unmounting a volume silently frees somebody
else's credential. A claim whose `host` is not this machine is never reclaimed:
the root path it names means something else here.

---

## Failure modes

- **A corrupt registry fails closed.** Unparseable, wrong version, an invalid
  claim, one account recorded twice, a symlink, a directory — all refuse the
  reservation. A registry cux cannot read is indistinguishable from one naming
  an owner, and guessing "probably nobody" is how a corrupt file creates the
  second writer.
- **Concurrency** is serialised on the domain's own lock — a different file from
  the provider lock, which lives inside one backup root and does not exclude a
  second root at all. Eight concurrent roots racing to *capture* one login
  produce exactly one credential on disk. The test counts credentials rather
  than claims, because a claim without a credential is recoverable and a
  credential without a claim is the invisible second writer.
- **Permissions**: the domain directory is 0700 and the registry 0600, and a
  pre-existing loose directory is tightened rather than used as found.

---

## Getting unstuck

Fail-closed has a cost: cux refuses when it cannot prove something, so a user
**can** reach a claim nothing will clear — an owning root on a volume that is
never coming back, for instance.

`cux codex ownership --release <account-id>` is the way out. It is manual and
loud, prints which root held the claim, and says plainly that if that
installation still holds a copy of the login, two copies of one rotating token
now exist. It loads the registry **leniently**, so it also works on a registry
the normal path refuses — a repair tool that cannot open a damaged file is not a
repair tool.

These recover automatically, without it:

| state | recovery |
|---|---|
| the owning root was **deleted** | the next capture reclaims it |
| the owning root **moved** (rename, `XDG_DATA_HOME` change, restore) | it can still release its own claim |
| the owning root no longer records the account (a crashed capture) | the next capture reclaims it |
| the claim came from another machine and its root is gone here | the next capture reclaims it |

These do **not**, and need the flag: an owning root that exists and cannot be
read, and a registry that is corrupt beyond lenient repair.

## Downgrade and upgrade

- **An older cux** does not know about the registry and will capture without
  claiming. Ownership is advisory between cux versions, not enforced against
  them.
- **Slots captured before this change** carry no claim. The first
  ownership-aware capture in a root claims what it takes; a pre-existing
  duplicate created before Phase 7.5 is **not** retroactively detected. Running
  `cux codex list` in each root shows what each holds.
- **The registry is not inside `~/.cux`**, so backing up or syncing that tree
  neither carries ownership with it nor destroys it.

---

## What this does *not* establish

Preventing two managed *copies* is not the same as establishing that a managed
home is the *authoritative refresh writer*. Those are separate questions and cux
keeps them separate:

| question | answered by | state |
|---|---|---|
| A. Can two cux installations manage one account? | #122, this document | **prevented within the domain** |
| B. Has a managed home become the authoritative refresh writer? | not yet | **`RefreshOwned` stays false** |

`RefreshOwned` and `AccessTokenUsable` remain `false` in all production code.
Fixing #122 does not change that, and must not be read as changing it.
