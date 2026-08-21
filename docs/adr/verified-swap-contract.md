# Verified swap contract

**Status:** accepted · **Phase:** 3 · **Issue:** #35

## Context

`switcher.SwitchTo` returned `nil` once it had written the credential store and
the `oauthAccount` block. Every caller read that as *"the target account is now
serving requests"*. Nothing re-read what was written, and nothing asked the
running agent which account it was using.

That is survivable for Claude Code, which is believed to re-read credentials
before each API request — an assumption that is **load-bearing for every
in-place swap cux performs and is documented nowhere upstream**.

It is false for a runtime that caches auth at construction. There, the same
writes leave every subsequent request on the old account while cux reports
success. Investigation found the detection latency for that failure is
**unbounded**: no cux surface ever contradicts the false success, so a session
loops — swap, still rate-limited, swap again — until a human intervenes.

## Decision

Separate the **persistence transaction** from **application verification**.

```
stage → write → VERIFY → commit ActiveSlot
                  │
                  └── not applied → roll back, refuse
```

`SwitchTo` returns a `SwapResult` carrying an outcome enum, not booleans:

| Outcome | Meaning |
|---|---|
| `SwapFailed` | Transaction did not complete. Live state unchanged or rolled back. |
| `SwapWritten` | Written, no evidence the runtime will act on it. |
| `SwapNeedsRestart` | Written; this runtime adopts only at startup. **Not rolled back** — the restart exists to pick it up. |
| `SwapApplied` | Written, and the provider's verifier vouches for it. |

An enum rather than `Applied bool` + `RequiresRestart bool` because booleans
permit combinations with no defined meaning and force every caller to know which
pairs are legal.

A second, independent axis records **how strongly**:
`VerifyUnverified` → `VerifyPersisted` → `VerifyResolvedByProvider` → `VerifyAdopted`.

`Applied()` is the only predicate a caller may use to decide whether to tell a
user their account changed.

## Why the verifier is a provider seam

**The transaction never converts "the writes succeeded" into `SwapApplied`.** It
asks an `ApplicationVerifier`, and each provider's verifier maps its own
evidence to its own outcome.

Given identical evidence — both files on disk now name the target — a Claude
verifier answers `SwapApplied`, while a verifier for a runtime that caches auth
answers `SwapNeedsRestart`. Because that mapping lives with the provider rather
than in the transaction, **no future provider can inherit a wrong answer by
default**. Adding one means writing its verifier, which is the moment to think
about its auth-loading semantics.

This is deliberately *not* `internal/provider`. It is one interface, introduced
because Phase 3 genuinely has two operations — write the state, verify it took —
not because providers are coming later.

## What Claude actually verifies

`claudeVerifier` reaches `VerifyPersisted` and no further:

1. The live credential store holds the token that was written — compared by
   SHA-256 fingerprint, so no bearer reaches a comparison or an error message.
2. The identity file names the target **seat**: email *and* `organizationUuid`
   *and* `accountUuid`. Email alone matches a twin seat in another organization.
3. The two surfaces agree — the live token does not belong to some *other*
   managed slot. Since check 1 has already proven the live token is what was
   written, this fires on **pre-existing pool corruption**: two slots holding one
   account token, which makes their usage figures describe one account under two
   names and could send a threshold swap onto an exhausted seat. The message
   names the corruption and the repair.

Checks 2 and 3 report when they cannot run at full strength — a legacy slot with
no stored UUIDs degrades to an email-only comparison, which is the twin-seat hole
the check exists to close, so the result records it rather than passing it off as
a full seat match.

**`VerifyAdopted` is unreachable for Claude.** There is no probe for which
account a running `claude` process is using — not in hook payloads, not in the
statusLine payload, not in transcript turn lines (35,775 scanned), not in the
session files, not in the process environment. cux does not invent one; the
level is named so the gap is visible rather than implied.

The leap from "both surfaces name the target" to `SwapApplied` therefore still
rests on the undocumented per-request re-read assumption. That assumption is now
stated in one Claude-specific place instead of being implicit in five call
sites, and #38 tracks settling it empirically.

## Consequences

- Callers inspect the result. `err == nil` no longer means "switched".
- `ActiveSlot` means *the account cux has evidence will serve requests* —
  already for `SwapApplied`, after the pending restart for `SwapNeedsRestart` —
  never *the account cux last tried to write*.
- A non-applied swap **writes no history entry**. A recorded transition that did
  not happen is worse than no record.
- The two in-place paths (`/switch` and the threshold hook) fall back to the
  wrapper's restart-and-resume when application cannot be confirmed. The hook
  case matters most: writing nothing to stdout *approves the prompt*, so
  proceeding would send the user's next request on the account cux just said it
  left.
- A future restart-required provider is representable on day one.

## Rejected

- **`Applied bool`** — cannot express needs-restart without an illegal-pair
  problem.
- **A `verifies_swap_applied` capability flag** — a boolean cannot express
  "Claude reaches persisted, provider X reaches adopted, provider Y reaches
  nothing". The level enum carries that.
- **Using a successful `usage.Fetch` as verification** — it proves the *token* is
  valid, never that the *process* is using it, and it returns success in exactly
  the silent-no-op case this contract exists to catch. It would be the most
  misleading thing cux could build here.
- **`~/.claude.json` → `cachedUsageUtilization.accountUuid`** — genuinely carries
  runtime account identity, but was measured three days stale and naming a
  different account than the live one. Unusable as a swap verifier.
