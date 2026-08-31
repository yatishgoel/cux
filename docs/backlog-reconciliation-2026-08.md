# CUX GitHub Backlog Reconciliation Report

**Date:** 2026-08-31
**Repository:** `yatishgoel/cux`
**Audited against:** `main` @ `8d18e24030d761aebb8317868526c2733232050a`
**Method:** two passes — a read-only audit of every open issue against the current source, then mutations.

> **This document records the audit as it was carried out on 2026-08-31.** One of
> its dispositions — closing #156 as a duplicate of #37 — was deliberately reversed
> when Phase 13 was authorised. See [the post-Phase-13 amendment](#post-phase-13-amendment)
> at the end. Nothing above has been rewritten to hide the original decision: the
> audit's reasoning was sound on the information it had, and a reconciliation
> document that quietly edits its own conclusions is worth less than one that shows
> where it was overtaken.

---

## Headline

19 issues open at start. 3 closed. 16 open. **Nothing was closed on the strength of its title, its age, or the phase it was filed in.**

The audit's operating rule was: *an issue is closed only when a specific line of current source contradicts it.* Where the source was ambiguous, or where a symbol had merely been renamed, the issue stayed open. That rule earned its keep — see §4.

---

## 1. State at audit start

`main` was already at `8d18e24`, not the `272e583` the brief anticipated. Phase 12 had been implemented and merged, and **#153 was already closed**. The audit proceeded against the newer tree, which is why several issues could be measured against Phase 12 code rather than predicted against a plan.

---

## 2. Closed (3)

### #56 — `codex: usage source is registered but has no production caller` — **completed**

Verified rather than assumed. Three things had to hold, and all three do:

- #103 was closed in Phase 8H.
- `CAPBRIDGE-001` is now an **intended** property, backed by `TestTheCapabilityBridgeCanOnlyRefute` — the bridge can refuse a capability, never grant one.
- `cmd/cux/runtime.go:80` registers `codex.NewUsageSourceIn(codexHomeFor)`.

The third is the one that mattered. A package with an import is not a package with a caller, and this issue was specifically about the difference.

### #18 — `experiment: does a stock codex TUI auto-attach to a cux-owned app-server?` — **not planned (superseded)**

Closed with an explicit statement that **the experiment was never run**, so this is not a claim it succeeded.

Phase 8G looked for the premise and did not find it: no control socket under `~/.codex` on a machine that has run the TUI for months, and the daemon topology on 0.146.0 is an explicit opt-in subcommand, not ambient behaviour. cux took the other road — it owns its app-servers, with peer verification and an ownership type where `External` never becomes `CuxOwned`.

The experiment is now unaskable in its original form rather than answered. That distinction is written into the closing comment.

### #156 — `Phase 13: cux shared workspace memory and project state` — **duplicate of #37**

> **Superseded — see the [amendment](#post-phase-13-amendment).** #156 was reopened
> when Phase 13 was authorised, and is now the phase's implementation tracker.

I opened this at the end of Phase 12 without checking the backlog first. #37 has covered the same ground since well before it. The closing comment says so plainly rather than quietly redirecting.

---

## 3. Kept open (16)

Every one carries a dated CURRENT STATE comment citing verified line numbers.

| # | Verdict | Anchor re-verified |
|---|---|---|
| 1 | Epic — reconciled from Phase 5 to Phase 12 | — |
| 16 | Real, unverifiable without a Windows host | `ptyhost_windows.go:506,515-518` |
| 19 | Reframed, blocked on a second distinct account | — |
| 20 | Real; **nearly closed by mistake** | `providers/claude/session.go:240` |
| 37 | Now the Phase 13 tracker | — |
| 38 | Unrun, still load-bearing for the Claude swap | — |
| 73 | Unfixed; Codex solved the same problem properly | `wrapper.go:794,820,852,911,945` |
| 77 | All three gaps present; premise now tested | `provider/event.go:309` |
| 78 | Unfixed; asymmetry now measurable | `slashcmd.go:92,175` |
| 80 | Code unchanged; architecture moved past it | `switcher/dispatch.go:77` |
| 81 | Unfixed; now a fork, not a placeholder | `monitor/monitor.go:250` |
| 84 | Unfixed | `wrapper.go:587,591,596`, `slashcmd.go:146` |
| 86 | **Worse than filed** | 23 local tags, 0 pushed, 0 releases |
| 97 | Exposure tripled | `inventory_test.go:109` |
| 101 | Unfixed, now off-standard for the codebase | `providers/claude/usage.go:107,112,129` |
| 109 | Unfixed; the last unbounded path | `monitor/usage.go:49,185`, `monitor.go:40` |

---

## 4. The near-miss, recorded on purpose

**#20 was one grep away from being closed as fixed.**

The issue names a function, `bestEffortSessionID`. Grepping for it returns nothing. That reads exactly like a landed fix.

It had been **renamed**. The mtime scan is alive at `internal/providers/claude/session.go:240` as `(*Sessions).Discover`, and `$CLAUDE_SESSION_ID` still appears nowhere in the file. The rename changed the symbol and nothing else.

The adversarial pass caught it by asking a different question — *does the described behaviour still happen?* rather than *does the named symbol still exist?* **Symbol absent is not behaviour gone.** That was the single most useful discipline in this audit and it is the reason the closed list has three entries rather than four.

---

## 5. What the code says about the backlog

Reading fourteen issues against one tree surfaced a pattern none of them states alone.

**cux has two supervisors with opposite discipline, and the backlog is mostly the older one's bill.**

The Codex side, built across Phases 8–12, has: an explicit runtime lease, a watchdog that distinguishes *quiet* from *lost*, typed and classified control-plane methods where no free-form string reaches a turn, slot-scoped identity, context on every call, and custody as a two-axis state rather than a boolean.

The Claude side, older, has: fire-and-forget `Stop` with no mutex (#73), one hard-coded `claude.pid` (#84), session identity by newest mtime (#20), a write path that is `os.WriteFile` (#78), no context anywhere in the refresh path (#109), and a credential read that ignores the provider id it accepts (#81).

Four issues make this explicit as a *fork* rather than a backlog:

- **#77** — a second event source now exists and **declined to use the seam**. `codexEmissions` is still empty, which is now honest in a stronger sense: no Codex event has ever travelled through it.
- **#78** — the same fork from the write side.
- **#80** — `SwapResult` is Claude-shaped, and Codex's answer will never fill it in, because Codex has no single file to verify.
- **#81** — Codex custody was built deliberately unlike Claude's, because a stored copy of a rotating single-use refresh token is not a backup, it is a race.

Whether the two pipelines converge is a Phase 13 architecture question, not a bug to fix. It is now written into the issues rather than living only in commit messages.

---

## 6. Loose end found and recorded

`EVENTSRC-008` — the marker #77 says tracks its duplicate-collapse gap — **is no longer anywhere in the source.** The marker was lost at some point in Phases 6–12. The gap itself is still present (`index` still keeps the first observation per kind). It is now tracked only in #77's comment. No new issue was filed for it; it belongs to #77 and filing a second one would repeat the #156 mistake.

---

## 7. Labels

Eleven issues had no labels at all. Applied from the existing set only — no new labels invented.

`20` +bug · `73` +bug · `77 78 80 81 84` +architecture · `86` +bug, help wanted · `97` +tests, good first issue · `101` +security, bug · `109` +enhancement, architecture

`#16`'s stale `phase-2` was **kept** — it is an accurate historical marker of when the bug was found, and removing it would delete information to tidy a list.

---

## 8. What was not done

- **No production code was modified.** The only file written is this report.
- **No open issue was fixed.** Several are small enough to be tempting; #97 in particular is a two-line change. Out of scope.
- **No issue history was rewritten.** #19 was retitled — its old title described an experiment that had become the wrong question — but its body and every prior comment are intact, and the new framing is in a comment, not a replacement.
- **No new issues were filed.**
- **Phase 12 implementation was not started.** It was already merged before this audit began.

---

## 9. The four issues that actually gate things

1. **#86** — no published release. Eleven versions exist only as unpushed local tags. It is the cheapest issue in the backlog and it blocks external verification of every other one, #16 included.
2. **#38** — whether Claude re-reads credentials per request. The in-place swap still assumes yes and nobody has checked. Codex was built for the conservative answer; Claude was not.
3. **#19** — cross-account Codex thread continuity, blocked on a second distinct account. Two grants for one canonical account share one quota pool, so the experiment cannot be faked.
4. **#37** — Phase 13's durable workspace memory, which now has to decide not only what to keep but what it must never keep.

---

## Post-Phase-13 amendment

**Added 2026-09-01, after Phase 13 shipped.** The audit above closed #156 as a
duplicate of #37. That disposition was **intentionally reversed**, and both halves
belong in the record.

### What changed

- **#156 was reopened**, deliberately, when Phase 13 was authorised. The brief named
  it as the phase's tracker, and its body already described the Phase 12 → 13
  boundary better than anything else in the backlog did.
- **#156 owns the concrete Phase 13 shared-memory implementation history** — the
  model, the store, the pack, the CLI, the live dual-provider result. It is closed as
  **completed**, not as a duplicate.
- **#37 remains open** as the broader shared-workspace and cross-session
  **coordination** architecture issue. Phase 13 delivered its knowledge layer; the
  coordination half — *"what are my other sessions doing?"*, cross-provider
  assignment, task ownership between concurrent sessions — was explicitly not built.
- **#157** was opened for that remaining work as Phase 14.

### Why the original disposition was not wrong

At the time it was made, #156 and #37 genuinely described the same scope, and #156
had been filed without checking the backlog. Closing it was the right call **on that
information**.

What changed is not a fact about the issues but a decision about how to divide them:
Phase 13 needed a tracker whose scope was the phase, and #37's scope is larger than
any one phase. The resolution was to **split scope** rather than to pick a winner —
so the pair no longer overlap, and neither appears to own work the other did.

### What this makes stale above

Only the #156 entry in §2 and its line in the headline count. **Everything else in
this document still holds** and has been re-checked:

- The near-miss on #20 (§4) is unchanged — the mtime scan is still at
  `internal/providers/claude/session.go:240` and `$CLAUDE_SESSION_ID` still appears
  nowhere in the file.
- The two-supervisor fork (§5) is unchanged, and Phase 13 did not touch it.
- `EVENTSRC-008` (§6) is still absent from the source.
- #56 and #18 remain correctly closed.
- The four gating issues (§9) are unchanged: #86 still has no published release,
  #38 is still unrun, #19 is still **UNRUN**, and #37 is now Phase 14's dependency
  rather than Phase 13's tracker.

### One number to correct

The headline says *"19 issues open at start. 3 closed. 16 open."* That was true on
2026-08-31. As of this amendment: **#156 was reopened and then closed as completed**,
and **#157 was opened**. The audit's arithmetic is left as it was, because it
describes the audit, not the present.
