# #19, reframed for the architecture that actually exists

**Not run.** This is the plan, written to be reviewed before it is executed, and
it needs explicit approval — Phase 10's Level-4 approval covered *one turn on
one account* and says nothing about moving work between accounts.

## Why the original framing is stale

#19 was written when the proposed recovery was:

> `turn/interrupt` → **swap credentials** → restart → `thread/resume`

Phases 7–9 removed that. There is no credential swap: each Active slot has its
own `CODEX_HOME` with its own independently-issued grant, and Codex owns the
refresh lifecycle inside each. "Change the account" now means *use a different
runtime*, not *rewrite auth under a running one*.

Phase 11 also answered, by experiment, the half of #19 that was about local
state (`docs/codex-thread-portability.md`): a thread is **portable local
state**. One rollout file in another home's `sessions/` tree resumes, with no
credential, no database migration, and no account binding.

## What is therefore still unknown

Exactly one thing, and it is the thing #19 exists for:

> When a thread that was created and turned under account A is continued under
> account B, **which account does the continuation run on** — and does Codex
> allow it at all?

Loading a thread needs no credential. *Continuing* one does. Nothing so far
touches that.

## The reframed experiment

```
Active slot A                       Active slot B
  home A, account A                   home B, account B
       │
       ├─ thread/start
       ├─ turn/start  "Reply exactly with: CUX_CONTINUITY_A"
       ├─ observe turn/completed
       └─ STOP runtime A cleanly
                │
                ├─ codexmigrate: copy ONE rollout file, A → B
                │  (never auth.json, never config, never a database)
                │
                ▼
          start runtime B
       ├─ thread/resume  same native thread id
       ├─ verify the resumed thread carries turn A's content
       ├─ turn/start  "Reply exactly with: CUX_CONTINUITY_B"
       └─ observe turn/completed
```

Then: verify both credentials still authenticate, both `auth.json` files are
unchanged, and the native `~/.codex` is untouched.

## What counts as proof

**Not the model saying `CUX_CONTINUITY_B`.** A model will say almost anything
asked; that is evidence about the prompt, not about the thread. Required
instead:

- the resumed thread reports the **same native thread id**;
- `thread/read` on B shows **turn A's items** — the continuation is on the same
  conversation, not a new one that happens to answer;
- the **rate-limit reading on account B moves** and account A's does not, which
  is what "ran on B" actually means;
- the destination's own notifications name that thread id;
- both `auth.json` files are byte-identical afterwards, and both credentials
  still authenticate.

## The blocker: there is no second account

`cux codex list` holds one slot, and the only two Codex credentials on this
machine — the native login and slot 1 — are **two grants for one canonical
account**, which Phase 11A measured share one quota pool.

Running the flow above between them would prove **cross-home continuity**, and
would prove nothing whatever about **cross-account** continuity. Reporting it as
the latter would be the overclaim §21 explicitly forbids, and the quota half of
the proof is impossible: A and B would be the same allowance, so "B's usage
moved and A's did not" cannot even be expressed.

Per §21, **cux does not create a second account.** So:

- the cross-account claim stays **UNPROVEN**;
- automatic movement of existing threads stays **disabled**;
- existing threads stay **pinned** to the slot that owns them.

## If a second real account ever exists

Approval must be asked for again, with: both account refs shown to be
canonically distinct, the thread id, the exact two prompts, the quota cost (two
trivial turns), the single file that moves, the effect on both homes and on the
native one, the rollback, and the stop conditions.

**Stop conditions:** either `auth.json` changes; either credential stops
authenticating; the resumed thread reports a different id; `thread/read` on B
does not show turn A's items; Codex asks cux to refresh; or the destination
refuses the resume.
