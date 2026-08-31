# Phase 9 safety audit

**Issue #144. Audited on branch `phase9/auth-custody`.**

The claim under audit:

> A managed Codex slot can be made safe for authenticated runtime work without
> cux ever becoming the owner of an OAuth refresh lifecycle, and without
> endangering the user's native `~/.codex` login.

## Outcome

**Both of Phase 9's permitted outcomes, and they turned out not to conflict.**
Confirmed by a real activation on 2026-08-31, not only by argument.

- cux **never owns a Codex refresh token** — the `SUCCESS-B` discipline, taken
  as a positive architectural decision rather than as a deferral.
- An **active managed slot is nonetheless reachable** — the `SUCCESS-A`
  outcome — because *Codex* owns each slot's lifecycle, in that slot's own
  `CODEX_HOME`.

The `RefreshOwned` field is gone. A field that could only ever be false is a
field somebody eventually sets to true.

## How the evidence was produced

**Source, first, deliberately.** Phase 8's method was to probe. Phase 9 could
not: the probe that answers "who owns this refresh lifecycle" spends a
single-use rotating token, and a wrong answer to that probe *is* the damage.
So the architecture was decided from the Codex source at `rust-v0.146.0`
(`e363b08`), the revision matching the installed `codex-cli 0.146.0`. Exact
paths are in `docs/adr/codex-refresh-custody.md`.

**Fixtures and a real child process** for everything cux itself does.
`TestTheLoginProcessWritesOnlyIntoTheSlotHome` runs an actual child with
`CODEX_HOME` already pointing at a fake native home, and fingerprints that home
across the whole operation — because the seam a unit test would replace is
exactly the part that decides where the child writes.

**Sabotage**, as always: 15 new attacks from the brief's list, every one caught.

## Proven from source

- `find_codex_home()` is the single resolution point for `CODEX_HOME`.
- **Every** auth backend keys on it — `File`, `Keyring` (direct and secrets),
  `Auto`, `Ephemeral`. The keyring entry is keyed by `SHA-256` of the
  canonicalized home path, so isolation is not merely a file-mode property.
  `File` is the default.
- `AuthManager::refresh_token` → `persist_tokens` → `storage.save` rewrites the
  process's **own** home. It has no route to another.
- `codex login` posts `grant_type=authorization_code` and writes the resulting
  refresh token into the home it was given. It is a new grant, not a copy.
- The server→client `account/chatgptAuthTokens/refresh` is emitted only by
  `ExternalAuthBridge`, installed in exactly one non-test place — behind
  `account/login/start`. That response carries an `access_token` and **no
  refresh token**: in that mode the client is the rotation owner.

## Structurally enforced

- **cux cannot enter the client-owned mode.** `account/login/start` is
  `ClassCredentialMutation`, refused on every connection including fixture. So
  Phase 8's reservation of the refresh request now guards a state with no
  reachable path.
- **A copy is never active.** `Custody.Active()` requires
  `OriginLoggedInSlot` *and* `AuthorityCodexInSlot` *and* a verified identity,
  and the store's `check()` refuses a record claiming Codex owns a lifecycle for
  material it did not issue into that home.
- **An authenticating runtime is bound to one verified slot.** The kind is the
  caller's assertion; the store is cux's own record of a login it performed. The
  runtime must name a slot, the store must say that slot is active, and the home
  must *be* that slot's home — otherwise naming an active slot while pointing at
  a held slot's home is a cross-slot token resolver in one line. A
  non-authenticating kind may not carry a slot at all.
- **A login for a different account commits nothing**, and canonical identity
  decides: a changed email under a stable account id is fine; a changed account
  id is not; a slot may *learn* a workspace but not change one.
- **`CODEX_HOME` is replaced, not appended,** in the login child's environment.
- **A symlinked slot home is refused before anything runs**, with the symlink
  check ahead of the is-a-directory check so the message names the real hazard.
- **Readers cannot reclassify.** Only `codexcapture.Capture` and
  `codexactivate.Activate` write `Custody`, and neither is reachable from a
  status read or a usage poll. A credential caught mid-rewrite is
  `tornReadError` — never `ErrNotLoggedIn`, which is an *answer* cux would act
  on.

## Established by experiment

The Level 2 acceptance ran on 2026-08-31 and settled the one question source
could not (`docs/phase9-activation-acceptance.md` has the table):

- **The issuer keeps independently issued grants alive.** Native `auth.json`
  `0be7a799…`, slot `d83eed6f…`, both authenticating a `account/rateLimits/read`
  minutes apart, native byte-identical throughout.
- **An active slot works.** Slot 1 is `loginOrigin: logged-in-slot`,
  `refreshAuthority: codex-in-slot`, `active: true`, with its own credential.

It also cost the machine's native login once, and that is the more useful
finding — see below.

## What the first attempt broke, and what it taught

The first activation ran against a slot still holding the copy `cux codex add`
had made. `codex login` calls `clear_existing_auth_before_login`, which is
`logout_with_revoke`: it POSTs whatever refresh token is in the target home to
`/oauth/revoke` **before** starting, and does so whether or not the login then
succeeds. The copy is byte-identical to the native credential, so the native
Codex login died — `token_invalidated` — and the login itself then timed out
without completing.

Two lessons, and the second generalises past Codex:

1. **A login must never run against a home holding credential material.** Fixed
   in `codexactivate.quarantine`: moved out first, restored on failure, deleted
   (never logged out) on success.
2. **A filesystem fingerprint cannot detect this class of damage.** Revocation
   is server-side; no file changes. This plan's own `auth.json` hash check
   passed while the credential was already dead, and only the "does it still
   work" step caught it. Any acceptance that matters has to *use* the
   credential, and that step has to come before anything is called a pass.

The brief called this in §8 — *"do not let the official login overwrite it
blindly"*, *"do not lose a valid held credential on failed login"* — and
prescribed the candidate-home transaction. I implemented the login directly into
the slot home instead. The fix is the brief's design, arrived at the expensive
way.

## Not established

- **`turn/start` from a managed slot.** Never run; Level 4 was not performed.
  The runtime gate is implemented and exercised only as far as an authenticated
  READ.
- **`turn/start` remains locked.** Unlocking a path for a state that has never
  existed would be the dangerous partial solution the brief warns against.
- **#19 remains unrun.**

## Sabotage results

15 new Phase 9 sabotages (S95–S109), **all caught** — after four of them
initially survived or proved nothing, each for a reason worth recording:

| Sabotage | What it exposed |
|---|---|
| S100 | The cancelled-login test passed for the wrong reason: with the failure check removed, activation was still stopped by the identity read failing on an empty home. |
| S104, S105 | Two sabotages did not compile, so they proved nothing. An inconclusive is not a pass. |
| S108 | The abandoned-refresh test cancelled *before* the call, which the pre-lock check catches; the guard inside the account loop was untested. |
| S109 | The usage test banned words but never asserted what `login` **does** — "mark a slot as active" would describe a promotion, the one thing the architecture forbids. |
| S110–S112 | Added after the live failure: the quarantine, its restore-on-failure, and that a retired copy is deleted rather than logged out. |

Full sweep: **111 sabotages, 109 caught, 2 survived, 0 inconclusive.** Both
survivors are Phase 7's, documented there as defence in depth. Three older
sabotages went inconclusive on anchors Phase 9 moved and were repointed --
an inconclusive is not a pass.

## What Phase 10 must not inherit

- Do not read "an active slot may authenticate" as "an active slot has been
  shown to work". It has not.
- Do not add a `cux codex refresh`. If one seems necessary, the architecture
  changed and this document is where the reasoning has to change first.
- Do not run `codex logout` on removal. See the addendum in the ADR: the revoke
  variant may take the native login with it, and RFC 7009 leaves that to the
  server.
