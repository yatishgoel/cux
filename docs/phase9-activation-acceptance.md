# Phase 9 manual acceptance: activating a real slot

**Performed 2026-08-31 — passed, on the second attempt. The first attempt broke
the machine's native Codex login; see "What actually happened" below.** This is the plan for the first real
`cux codex login --slot`, written so it can be reviewed *before* it is run. It
requires explicit user approval: it is the first Level 2 operation in the
project — an interactive login against a real OpenAI account.

Everything below Level 1 has been done; see `docs/phase9-audit.md`.

## Result

| Check | Outcome |
|---|---|
| Native `auth.json` before | `0be7a799…` |
| Native `auth.json` after | `0be7a799…` — **byte-identical** |
| Slot `auth.json` after | `d83eed6f…` — **its own, different credential** |
| Slot identity | `user-aePFl1WcudS0eYa3GtzgaB0Y` / workspace `fd99b165…` — unchanged |
| Slot custody | `loginOrigin: logged-in-slot`, `refreshAuthority: codex-in-slot`, `active: true` |
| Native credential still usable | **yes** — authenticated `account/rateLimits/read` succeeded |
| Slot credential usable | **yes** — same read succeeded with `CODEX_HOME` = the slot |
| Both live at once | **yes** — native read succeeded again immediately after |

Other native files changed (`goals_1.sqlite`, `logs_2.sqlite`, `memories_1.sqlite`,
`models_cache.json`) — attributable to a native-home app-server probe run
between the baseline and the login, not to the slot login. Recorded rather than
waved away.

**Level 4 was not run.** No model turn has been sent from a managed slot.

## What actually happened on the first attempt

The first run activated a slot that still held the copy `cux codex add` had
made. `codex login` calls `logout_with_revoke` on its target home *before*
starting, so it revoked that copy — which is byte-identical to the native
credential — and the native Codex login died. The login itself then timed out
and never completed, so nothing was even gained for it.

**Step 7 of this plan passed while that was true.** `auth.json` was
byte-identical, because revocation is server-side. The plan's own step 8 is what
caught it. That ordering is now the lesson: a fingerprint proves a file was not
rewritten and proves nothing about whether the credential still works.

Fixed in `codexactivate.quarantine` — the login never runs against a home
holding credential material.

## What is being risked

One thing, and it is not the slot.

Phase 9's source reading (`docs/adr/codex-refresh-custody.md`) establishes that
`codex login` performs a fresh `authorization_code` exchange and writes the
resulting refresh token into the `CODEX_HOME` it was given. What it cannot
establish — because no client source can — is **whether the OpenAI
authorization server keeps a previously issued grant for the same account
alive** when a new one is issued.

If it does not, this login signs the user out of their native `~/.codex`. That
is the whole risk, it happens at step 5, and no later step can undo it.

Nothing else here is dangerous. cux writes no credential, holds no token, and
never touches `~/.codex`.

## Mitigation before running

- The native `~/.codex/auth.json` should be backed up by the user, outside cux,
  before step 1. A copy of a rotating token is not a working spare — the moment
  either home refreshes, the copy is dead — but it preserves the *account id and
  workspace*, which is what a re-login needs to be checked against.
- Run it when re-running `codex login` on the native home is acceptable. If the
  native login does die, that is the remedy.

## Steps

Take the fingerprints with the same shape the tests use: every file's relative
path, mode and content hash, plus every directory's own mtime — a
create-then-delete leaves no trace in any file but bumps the directory.

1. **Fingerprint the native home.**
   `find ~/.codex -not -path '*/sessions/*' -not -path '*/log/*' | sort` plus
   `shasum` of `~/.codex/auth.json`. Record both.
2. **Record the native identity.** `codex login status`. Record the account and
   workspace it names — not the token.
3. **Fingerprint the slot home.** The directory `cux codex list` shows for the
   slot being activated.
4. **Confirm the slot is HELD.** `cux codex list --json` must show
   `"active": false` and `"loginOrigin": "copied-native"`.
5. **Run the activation.** `cux codex login --slot <n>`, or
   `--device-auth` over ssh. **Log in as the account the slot already names.** A
   different account is refused and nothing is committed, but it wastes the trip.
6. **Verify the slot identity.** `cux codex list --json` must now show
   `"active": true`, `"loginOrigin": "logged-in-slot"`,
   `"refreshAuthority": "codex-in-slot"`, and the **same** account and workspace
   as before.
7. **Re-fingerprint the native home.** `auth.json` must be byte-identical.
   Anything else changing is a finding, not a pass.
8. **Verify the native login still works.** `codex login status` in a shell with
   no `CODEX_HOME` set. This is the step that answers the unproven question, and
   it is the one that matters.
9. **Re-fingerprint the slot home.** It should now hold an `auth.json` it did
   not have, or a different one.
10. **Record what changed**, in both homes, as a comment on the Phase 9 issue.

## Stop conditions

Stop and report rather than continuing:

- Step 7 shows the native `auth.json` changed. The isolation assumption is
  wrong, and everything built on it needs revisiting.
- Step 8 shows the native login broken. The issuer does not keep sibling grants
  alive; **`SUCCESS-B` is the answer** and per-slot logins are not a viable
  architecture for a machine that also uses Codex natively.
- Step 6 shows a different account. Nothing was committed; the interesting
  question is why the browser was signed in as somebody else.

## What is deliberately NOT in this plan

**An authenticated model turn (Level 4).** Activation is a login, and a login is
where the risk is. A turn afterwards would exercise the runtime gate, which is
implemented and unexercised — but it spends quota, and it answers a question
about cux's own code that fixtures already answer. It should be a separate,
separately approved step after this one has passed.
