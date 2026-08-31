# Phase 11A: what cux reads to learn a Codex account's quota

Mandatory audit before building quota-aware selection (#150 §1). Two findings,
one of which corrects a Phase 9 document and one of which decides how selection
must count capacity.

## Finding 1: cux DOES read a Codex access token

`internal/providers/codex/usage.go` → `credential.go:bearerIn` reads
`access_token` out of a slot's `auth.json` and sends it as an HTTP bearer to
`chatgpt.com/backend-api/wham/usage`. That is current production code, reached
from `cux status`, `cux providers --refresh` and the monitor's refresh.

**What it does not do**, checked line by line:

- it never reads or uses `refresh_token`;
- it never writes `auth.json`, in any mode;
- it never refreshes or rotates anything — a 401 is *reported*, not acted on;
- the token is never returned to a caller, stored, logged, or placed in an
  `AccountRef`.

So Phase 9's *custody* claim survives intact: **cux is not, and cannot become,
the owner of a refresh lifecycle.** Reading an access token is not owning a
refresh token; the two have different lifetimes and only one of them rotates.

**But `docs/adr/codex-refresh-custody.md` overclaimed.** It said "Every token is
written by Codex, read by Codex, and rotated by Codex." The middle third is
false and has been false since Phase 6. Corrected there rather than quietly
here, because a document that overstates a safety property is worse than one
that states a weaker one accurately: the next person builds on the sentence.

## Why it still matters for Phase 11

Not because it is unsafe today, but because it **degrades silently on exactly
the accounts selection cares about**.

An access token is short-lived. Codex refreshes it when Codex runs. A slot that
is *active but idle* — which is every slot a selector is considering and not
currently using — has an access token that ages out, and the usage source then
returns `unauthorized` for a credential that is perfectly good.

A selector reading that would conclude "this account has a problem" about an
account whose only problem is that nobody used it lately. §9 of the brief
already says unknown must not read as healthy; this is the inverse trap, where
*fine* reads as *broken*.

## The provider-native alternative

Phase 8 established `account/rateLimits/read` works over the app-server, and
Phase 10 recorded `account/rateLimits/updated` arriving during a real turn.
Both are **Codex authenticating with its own credential and handing cux
percentages**. cux receives no token at all.

Compared with the REST source it is also *richer*: the app-server answer
carries `planType`, `credits`, `individualLimit`, `spendControlReached` and
`rateLimitReachedType` alongside the two windows.

The cost is that it needs a Codex process. §4 of the brief is the constraint
that shapes this: a quota probe must not become a second authenticated writer
for a slot.

## Finding 2: two grants for one account share ONE quota pool

Measured on 2026-08-31, on this machine, against the real 0.146.0 binary. Two
**independently issued** grants for the same canonical account — the native
`~/.codex` login and the slot-1 login Phase 9 created — were each asked for
rate limits:

| | native `~/.codex` | slot 1 |
|---|---|---|
| `limitId` | `codex` | `codex` |
| primary window | 300 min, 0% used | 300 min, 0% used |
| primary `resetsAt` | **1788171698** | **1788171698** |
| secondary window | 10080 min, 0% used | 10080 min, 0% used |
| secondary `resetsAt` | **1788758498** | **1788758498** |
| `planType` | plus | plus |

The percentages agreeing at 0% would prove nothing. **The reset epochs agreeing
to the second do**: those are one server-side window, observed twice.

So: **a quota pool is a property of the canonical account, not of the
credential.** Phase 9 proved two grants for one account coexist and rotate
independently; this proves they do *not* give you two allowances.

### What that forbids

A selector that keyed capacity by slot would present two slots for one account
as two quota pools, and would "switch" from an exhausted account to itself —
choosing a slot whose headroom it had just measured as zero, under a different
name. `QuotaPoolRef` therefore keys on the canonical account, and slots sharing
a pool are collapsed before any headroom comparison.

### What is still unknown

Whether **workspace** subdivides the pool. Both readings here are the same
account *and* the same workspace, so this measurement cannot separate the two.
`limitId: "codex"` names the limit *type*, not the account, so it is not a pool
identity either. Until there is evidence, the pool key includes the workspace —
the conservative direction, because over-splitting a pool loses capacity cux
could have used, while under-splitting invents capacity that does not exist.
