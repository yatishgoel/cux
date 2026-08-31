# Codex refresh custody: cux never owns a refresh token

**Status:** accepted (Phase 9) · **Supersedes** the open question in #144 · **Closes** the architecture half of #124

## Evidence

Read from the Codex source at tag `rust-v0.146.0`, commit
`e363b08c9175ac1cbe5893615dd2cb9ddf95043b`, which is the revision matching the
installed `codex-cli 0.146.0` binary. Paths below are relative to `codex-rs/`.

Source was read rather than probed, because the probe that would settle these
questions spends a single-use refresh token, and a wrong answer to that probe
is itself the damage.

### One home, resolved once

`utils/home-dir/src/lib.rs` — `find_codex_home()` reads `CODEX_HOME`, requires
it to exist and be a directory, and canonicalizes it; otherwise `~/.codex`.
There is one resolution point, and every auth path is downstream of it.

### Every auth backend keys on that home

`login/src/auth/storage.rs`:

- `get_auth_file(codex_home) = codex_home/auth.json`.
- `create_auth_storage(codex_home, mode, ...)` builds `FileAuthStorage`,
  `DirectKeyringAuthStorage`, `SecretsKeyringAuthStorage`, `AutoAuthStorage` or
  `EphemeralAuthStorage` — **all five take `codex_home`**.
- The keyring backends do not escape the isolation: `compute_store_key` is
  `SHA-256` of the canonicalized `codex_home` path, so the keyring entry is
  per-home too.
- `AuthCredentialsStoreMode::File` is `#[default]`.

So `CODEX_HOME` isolates credentials in every store mode, not merely in the
file one. This is the fact the whole architecture rests on, and it is the one
most worth re-checking on a Codex upgrade.

### The process refreshes its own home

`login/src/auth/manager.rs`:

- `AuthManager::refresh_token` takes a refresh lock, reloads under
  `reload_if_account_id_matches`, and calls `refresh_token_from_authority_impl`.
- That path ends in `persist_tokens(storage, id_token, access_token,
  refresh_token)`, which rewrites `tokens.refresh_token`, sets `last_refresh`,
  and calls `storage.save`.

A Codex launched with `CODEX_HOME=X` therefore rotates X's refresh token and
writes the new one into X. It has no route to any other home.

### The one path where the CLIENT is asked to refresh

`app-server/src/external_auth.rs` — `ExternalAuthBridge::refresh` is what emits
the server→client `account/chatgptAuthTokens/refresh`. It is reached only
through `AuthManager::refresh_token_from_authority_impl`'s
`if self.has_external_auth()` branch.

External auth is installed in exactly one place in the whole tree outside
tests: `app-server/src/request_processors/account_processor.rs:748`, inside
`login_chatgpt_auth_tokens_response`, reached from
`LoginAccountParams::ChatgptAuthTokens` — that is, from the RPC
**`account/login/start`**.

Note also what the response carries: `ChatgptAuthTokensRefreshResponse` has
`access_token`, `chatgpt_account_id`, `chatgpt_plan_type`. **No refresh token.**
In that mode Codex never holds one; the client does, and the client is the
rotation owner.

### Login issues a new grant, it does not copy one

`login/src/server.rs` — the browser flow posts
`grant_type=authorization_code&code=…&code_verifier=…`, and
`persist_tokens_async(codex_home, …)` writes the resulting `refresh_token` into
`codex_home` via `save_auth`. `codex login --device-auth` is the device-code
variant of the same.

A login into an isolated home therefore obtains a **freshly issued** refresh
token. It does not read, copy or share the native one.

## Decision

**cux uses Codex-owned auth, per slot, and never becomes a refresh owner.**

An active managed slot is one that Codex itself logged into, in that slot's own
`CODEX_HOME`. Codex owns the rotation; cux owns only the directory.

Three consequences follow, and the third is the one worth stating loudest:

1. **cux cannot enter the client-owned mode even by mistake.** The only door is
   `account/login/start`, which Phase 8 classifies `ClassCredentialMutation` and
   refuses on *every* connection including fixture. The Phase 8 reservation of
   `account/chatgptAuthTokens/refresh` is now belt over braces: the state in
   which the server would ask has no reachable path.
2. **A copied credential is never an active slot.** `cux codex add` copies the
   native `auth.json`; the copy is a second holder of a rotating token whose
   owner is the native home. That is a `Held` slot — inspectable, and not
   authorized for authenticated runtime. Activation is a *login*, never a
   promotion of a copy.
3. **cux implements no OAuth.** It sets `CODEX_HOME` and runs the official
   `codex login`. Every token is **written** by Codex and **rotated** by Codex.

   **Corrected in Phase 11A:** this originally said "written by Codex, read by
   Codex, and rotated by Codex". The middle third was false, and had been since
   Phase 6: `codex.UsageSource` reads `access_token` out of a slot's
   `auth.json` and sends it as a bearer to the usage endpoint. It never reads
   the refresh token, never writes, and never refreshes — so the custody claim
   itself holds, and only the sentence was too strong. It is corrected here
   rather than quietly elsewhere, because the next person builds on the
   sentence. See `docs/phase11-quota-custody-audit.md`.

## Rejected

**Copy the native `auth.json` and declare the copy authoritative.** Two holders
of one single-use rotating token; the loser is signed out permanently, and the
loser can be the user's own `~/.codex`. This was never safe and the source
confirms why: `persist_tokens` writes whichever home refreshed first, and
nothing coordinates the two.

**Answer `account/chatgptAuthTokens/refresh` from cux.** This is the
client-owned mode, and it is a real architecture Codex supports. It would make
cux the holder of a rotating refresh token, in application memory, for every
managed account — a far larger security responsibility than cux has anywhere
else, in exchange for nothing that Codex-owned auth does not already give.

**Implement OAuth inside cux.** Same objection, plus a second implementation of
a protocol whose failure mode is silent permanent lockout.

## Established by experiment, not by source (2026-08-31)

**The OpenAI authorization server keeps independently issued grants alive.**
Source could only show that each login *obtains* its own refresh token; whether
the issuer revokes a prior grant was a server-side policy no client source can
show. A real activation settled it:

- native `~/.codex/auth.json` `0be7a799…`, slot `d83eed6f…` — different tokens;
- after the slot login, native `auth.json` **byte-identical**;
- an authenticated `account/rateLimits/read` succeeds **from the slot home**;
- the same read succeeds from the native home immediately afterwards.

Two logins, one ChatGPT account, both live at once. This is the fact the whole
per-slot architecture needed and could not get from reading code.

## What this does NOT establish
- **That a running Codex never refreshes on startup.** cux still does not start
  an app-server against a `Held` slot, because a held slot's token is a copy and
  a rotation there kills the native one.
- **That resume adopts a newly selected account** — that is #19, still unrun.

## Re-check on upgrade

The three facts to re-read when Codex changes version:

1. `create_auth_storage` still takes `codex_home` for every mode, and
   `compute_store_key` still hashes it.
2. `set_external_auth` still has exactly one non-test caller, still behind
   `account/login/start`.
3. `persist_tokens` still writes through a `codex_home`-scoped storage.

## Addendum: `codex login` REVOKES what it finds (Phase 9, learned the hard way)

`codex login` is destructive to its target home before it does anything else.
`cli/src/login.rs` calls `clear_existing_auth_before_login`, which is
`logout_with_revoke` — it POSTs whatever refresh token is already there to
`/oauth/revoke`, and it does so **whether or not the login then succeeds**.

The first real activation attempt ran into a slot still holding the copy that
`cux codex add` had made. That copy is byte-identical to the native credential,
so the revoke killed the token string the machine's own `~/.codex` holds. The
login then timed out without ever completing. Native Codex answered:

```
401 — "Your authentication token has been invalidated. Please try signing in
again."   code: token_invalidated
```

Two things this teaches, and the second is the more general one:

1. **A login must never run against a home holding credential material.**
   `codexactivate.quarantine` moves it out first — moved, not deleted, so a
   failed login can put it back; and a retired copy is DELETED, never logged
   out, because revoking a copy revokes the original.
2. **A filesystem fingerprint cannot detect this class of damage.** Revocation
   is server-side and no file changes. The acceptance plan's `auth.json` hash
   check passed while the credential was already dead. The only real check is
   *using* the credential, and it has to come before anything is called a pass.

## Addendum: removing an active slot (Phase 9, §25)

**cux deletes the slot's home and does not run `codex logout`.**

From the same revision:

- `codex_login::logout(codex_home, …)` is `storage.delete()` — for the default
  `File` mode that is `delete_file_if_exists(codex_home)`, exactly what removing
  the directory already does. It adds nothing.
- `logout_with_revoke` additionally POSTs the slot's `refresh_token` to
  `/oauth/revoke` with `token_type_hint=refresh_token`
  (`login/src/auth/revoke.rs`).

Revocation is the reason not to. RFC 7009 §2.1 permits an authorization server
to revoke *"all tokens based on the same authorization grant"*, and whether the
issuer treats a separately issued grant for the same ChatGPT account as the same
grant is a **server-side policy no client source can settle**. If it does, a
`cux codex remove` would sign the user out of their own Codex — the exact
failure this whole phase is built to avoid, arriving through the cleanup path.

Deleting the directory cannot have that effect. It leaves a token valid until it
expires, which is untidy and not dangerous; the alternative is tidy and might be.

**Known limitation, recorded rather than handled:** under
`AuthCredentialsStoreMode::Keyring` the credential lives in the OS keyring under
`SHA-256(canonical codex_home)`, so deleting the directory orphans that entry.
It is a dead credential in a keyring, not a risk to the native login, and cux
does not currently detect the mode. If cux ever supports keyring-mode slots, the
removal path needs a `codex logout` **without** revoke — `logout`, not
`logout_with_revoke` — and that distinction is the whole of it.
