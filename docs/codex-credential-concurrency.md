# One writer, many readers: cux and an active slot's `auth.json`

Written for Phase 9 (#137 → #144, resolving #120's Phase 9 half). It says who
may write a Codex credential, who reads one, and what a reader must do when it
catches a write in progress.

## The writer

**Codex, and only Codex.** For an *active* slot, the Codex process running with
`CODEX_HOME` set to that slot rotates the refresh token and rewrites
`auth.json`. cux never writes a credential after the moment it creates the
directory — see `docs/adr/codex-refresh-custody.md`.

Codex serialises its own rotations: `AuthManager::refresh_token` takes a
`refresh_lock` before reloading or refreshing. That lock is *inside one
process*. Two Codex processes on one home would not see each other's lock —
which is why cux binds an authenticating runtime to one slot and why a held
slot may not authenticate at all.

**The write is not atomic.** `FileAuthStorage::save` opens the file with
`truncate(true).write(true).create(true)` and writes into it. There is a real
window in which `auth.json` is zero bytes or half a document.

## The readers

Everything cux does with a Codex credential is a read:

| Reader | What it reads for |
|---|---|
| `codex.AccountIn` / `codex.Account` | identity — account, workspace, email |
| `codex.bearerIn` | the access token for a usage poll |
| `codexcapture` | the identity of a home it is copying |
| `codexactivate` | the identity a login just produced |
| `status.CodexReporter` | what to display |

They run in different processes from the writer and from each other. There is
no lock they could take that Codex would honour.

## The rule

**A reader that catches a write in progress reports "I could not read this",
never "there is nothing here" and never "this is a different account."**

That distinction is the whole safety property. "Not logged in" and "a different
account" are both *answers*, and cux acts on answers: an answer could demote a
slot, orphan an ownership claim, or send a turn somewhere else. "I could not
read this" is not an answer, and nothing acts on it.

`internal/providers/codex` implements this:

- an empty file is `tornReadError`, explicitly *"the visible half of
  truncate-then-write"*, not `ErrNotLoggedIn`;
- a JSON syntax error is `tornReadError`, because *"a syntax error is exactly
  what half a document looks like"*;
- a read that fails partway is `tornReadError`;
- `tornReadAttempts = 3` with a short backoff, because the window is
  microseconds and a file still unparseable after three looks is broken rather
  than busy;
- the retry loop honours the caller's context, so a shutting-down reader does
  not sit in it.

## What must not happen, and why it does not today

**A torn read must not rewrite a slot's record.** Only two places write
`Custody`: `codexcapture.Capture` (after a copy it made) and
`codexactivate.Activate` (after a login it ran). Neither is reachable from a
status read, a usage poll or a monitor refresh. A reader that gets
`tornReadError` therefore cannot demote, reclassify or repoint anything — the
worst it can do is report a problem.

**A reader must not outlive its caller.** `wrapper.Run`'s startup usage warm-up
was a bare goroutine (#120): a `Run` that returned early — the child failing to
exec is the ordinary case — left it holding the usage lock, polling the network
and writing `usage-cache.json` after its caller was gone. It is now bounded to
`Run`, cancelled on the way out and waited for with a limit, and
`monitor.RefreshAllCoalescedContext` checks cancellation between accounts.

An abandoned refresh still saves what it already fetched. The readings are
correct, and discarding them would make the next caller re-poll an endpoint
this one already paid for. The save happens under the lock the refresh still
holds, so walking away cannot leave a partial cache file.

## What this does not cover

Two Codex processes against one home. cux does not create that situation — an
authenticating runtime is bound to one slot whose store record must say active,
and the ownership registry gives one managed writer per account per machine
scope. But nothing here would *detect* a user running `codex` by hand with
`CODEX_HOME` set to a slot. If that becomes a supported thing to do, the two
processes are two rotation racers and this document is where the reasoning
would have to change.
