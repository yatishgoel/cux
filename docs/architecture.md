# How cux works

> Architecture reference for `cux` v0.3.11 (`105ca68`).
> Go · 18,410 lines · 22 internal packages · 1 interface in the whole tree · 0 daemons.

`cux` pools several Claude Code accounts behind one live session. The interesting part
isn't the account switching — it's that cux has **no channel into Claude Code at all**.
It supervises a child process it cannot talk to, and learns what that child is doing
entirely by watching files appear on disk.

## Contents

- [1. The constraint that shapes everything](#1-the-constraint-that-shapes-everything)
- [2. The process model](#2-the-process-model)
- [3. The signal bus](#3-the-signal-bus)
- [4. Two ways to swap, and why both exist](#4-two-ways-to-swap-and-why-both-exist)
- [5. How a swap gets decided](#5-how-a-swap-gets-decided)
- [6. Three traces](#6-three-traces)
- [7. Everything is a file](#7-everything-is-a-file)
- [8. Ten terminals at once](#8-ten-terminals-at-once)
- [9. Loose threads](#9-loose-threads)

---

## 1. The constraint that shapes everything

Claude Code is a closed binary. cux cannot ask it "what is your session id?", cannot tell
it "switch accounts now", and cannot observe when a turn ends. There is no API, no IPC
socket, no plugin surface.

What Claude Code *does* offer is a hook system: it will run a shell command of your
choosing when certain things happen, piping a small JSON blob on stdin. cux builds its
entire control loop on that one primitive. It registers itself as six hooks, and every
hook invocation is a short-lived `cux` process whose only job is to drop a file in a
directory the wrapper is watching.

So the architecture is a supervisor and a file-based message bus, and the two halves never
share memory or a process. That sounds indirect, and it is — but it buys the one thing
that matters: cux keeps working across Claude Code upgrades, because it depends on
published hook events rather than on internals.

---

## 2. The process model

Four processes, one directory, and a loop that closes through the filesystem.

```
 your terminal            cux wrapper              claude               cux hook
┌──────────────┐  run    ┌──────────────┐  spawn  ┌────────────┐ each  ┌────────────┐
│  the shell   │────────▶│   pid 4021   │────────▶│ CUX_WRAPPED│──────▶│ short-lived│
└──────────────┘         │ owns the PTY │  on PTY │     =1     │ event └─────┬──────┘
                         └──────▲───────┘         └────────────┘             │
                                │                                            │ write
                     poll 100ms │                                            │ atomic
                    read+delete │                                            │ 0600
                                │      ┌────────────────────────────┐        │
                                └──────│      runtime/signals/      │◀───────┘
                                       │  4021-stopped              │
                                       │  4021-rate-limited         │
                                       └────────────────────────────┘
```

**The loop closes through the filesystem, not through a pipe.** The wrapper never sends
anything to `claude` except a signal to exit. Everything it learns arrives as a file that
a hook subprocess dropped in a PID-namespaced directory. Because filenames carry the
wrapper's PID, ten terminals running cux at once never read each other's events.

The wrapper's outer loop is deliberately dumb: run one `claude` to completion, look at why
it ended, then decide whether to quit, retry, or swap and relaunch. All the intelligence
lives in what happened *during* that run, which the poll goroutine accumulated from signal
files.

Two environment variables carry the entire contract into the child: `CUX_WRAPPED=1` and
`CUX_WRAPPER_PID=4021`. Hooks read them to decide whether to act at all — when they're
unset, the user is running plain `claude`, and every installed hook exits 0 immediately.
That's why cux's hooks are harmless to leave installed.

**Key files:** `internal/wrapper/wrapper.go` (`Run`, `launch`, `step`),
`internal/proc/start_other.go` / `start_windows.go` (PTY vs ConPTY),
`internal/proc/proctree.go` (reaping orphaned descendants).

`internal/proc` is the layer below the supervisor: it starts a process on a PTY
and cleans up what that process leaves behind, and knows nothing about which agent
it is running. It was split out of `internal/wrapper` in #60 so that a provider
adapter can reuse `Start` and the reaping logic without importing the supervisor
that will construct it. Its only internal dependency is `internal/ptyhost`, checked
transitively by `ARCH-004`.

---

## 3. The signal bus

Signals live at `runtime/signals/{wrapperPID}-{name}`, written atomically at mode 0600.
The wrapper treats *existence* as the event and deletes the file on consumption — so a
second occurrence within the same turn is a second file write, never coalesced away.

Six signal types, six hook registrations, and no correspondence between the two lists:

| Claude Code event | cux subcommand | Signal written | What it does |
|---|---|---|---|
| `SessionStart` | `session-start` | `session-started` | Records the session id needed for `--resume` |
| `UserPromptSubmit` | `prompt-submit` | `prompt-submitted` **and acts directly** | The one hook that does real work itself: it may run the whole pre-turn swap before returning. The signal it writes only resets the idle timer. |
| `UserPromptExpansion` | `prompt-expansion` | `switch-requested` *(conditionally)* | A second interception point for `/rate-limit-options`. It calls the same `handleAutoSwitchPrompt` as `prompt-submit`, so it can write a `switch-requested` signal (`hooks.go:272`) or perform an in-place swap — it is not signal-free. Its fallback differs: it blocks with the usage table rather than letting the prompt through. |
| `Stop` | `stop` | `stopped` | Turn boundary — safe point to refresh usage and rebalance |
| `StopFailure` | `rate-limit` | `rate-limited` *or* `turn-failed` | Both events run the same subcommand. Which signal comes out is decided by the classifier, not by which event fired — a real cap becomes a swap, a transient 5xx becomes a backoff-and-retry. |
| `PostToolUseFailure` | `rate-limit` | `rate-limited` *or* `turn-failed` | (same as above) |

The sixth signal, `switch-requested`, has no hook behind it — it's written by
`cux __slash-switch`, the command the `/switch` slash command shells out to. That's how a
user request from inside the TUI reaches the supervisor.

> **Guard worth knowing about.** Rate-limit classification can't just grep for "rate limit"
> — a turn that *discusses* rate limiting, or fetches a page documenting one, would trip it.
> So the classifier runs a foreign-content guard (`url: http`, `<!doctype`) and a denylist
> (`context window`, `token limit`, `concurrent subagent`, …) first.
>
> ⚠️ But the "limit phrase **AND** context word" conjunction applies only to the *weak
> generic* tier (`hooks.go:1186`). The **strong prose tier** (`hooks.go:1157`: `"usage limit"`,
> `"session limit"`, `"hit your limit"`, `"weekly limit"`, …) fires on **any** event with **no**
> context word required — so a tool whose stderr contains those words can still trigger a
> swap. The error-type tier (`rate_limit_error`, `overloaded_error`) needs no context word
> either, only `HookEventName == "StopFailure"`.

**Key files:** `internal/signals/signals.go`, `internal/hooks/hooks.go`,
`internal/hookinstall/hookinstall.go`.

---

## 4. Two ways to swap, and why both exist

This is the part of the design most worth understanding.

Claude Code re-reads its credentials on every API request. That single behaviour makes a
swap possible without restarting anything: rewrite the credential blob and the
`oauthAccount` block on disk, and the next request goes out on a different account inside
the same process, the same session, the same context.

But that only works if you swap *between* turns. Once a turn is in flight and a 429 lands
mid-tool-call, the turn is already broken — rewriting credentials underneath it doesn't
un-break it. That case needs the heavier path: stop the child, swap, and relaunch with
`--resume` so the transcript reloads.

```
PRE-TURN — swapped in place             MID-TURN — killed and resumed
───────────────────────────             ─────────────────────────────
┌──────────────────────────────────┐    ┌──────────────────────────────────┐
│ You submit a prompt              │    │ 429 lands during a tool call     │
│ UserPromptSubmit fires           │    │ the turn is already broken       │
└─────────────────┬────────────────┘    └─────────────────┬────────────────┘
                  ▼                                       ▼
┌──────────────────────────────────┐    ┌──────────────────────────────────┐
│ Hook reads the usage cache       │    │ Hook writes a signal file        │
│ 5h at 91%  ·  threshold 90%      │    │ signals/4021-rate-limited        │
└─────────────────┬────────────────┘    └─────────────────┬────────────────┘
                  ▼                                       ▼
┏━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓    ┌──────────────────────────────────┐
┃ SwitchTo() rewrites the disk     ┃    │ Wrapper stops the child          │
┃ creds + oauthAccount, on lock    ┃    │ SIGINT · 5s grace · then kill    │
┗━━━━━━━━━━━━━━━━━┳━━━━━━━━━━━━━━━━┛    └─────────────────┬────────────────┘
                  ▼                                       ▼
┌──────────────────────────────────┐    ┏━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓
│ The same claude keeps running    │    ┃ SwitchTo(), then await flush     ┃
│ hook stays silent, prompt runs   │    ┃ transcript unchanged 200ms       ┃
└─────────────────┬────────────────┘    ┗━━━━━━━━━━━━━━━━━┳━━━━━━━━━━━━━━━━┛
                  ▼                                       ▼
┌──────────────────────────────────┐    ┌──────────────────────────────────┐
│ => Answered on the new seat.     │    │ Relaunch, keeping your flags     │
│    Nothing restarted.            │    │ --model opus --resume <sid>      │
└──────────────────────────────────┘    └─────────────────┬────────────────┘
                                                          ▼
                                        ┌──────────────────────────────────┐
                                        │ => Same conversation, new seat.  │
                                        │    Replayed from the transcript. │
                                        └──────────────────────────────────┘
```

**The extra step on the right is the whole cost of being late.** A pre-turn swap never
touches the process; a mid-turn swap must kill it, wait for Claude Code to finish writing
the JSONL transcript, and rebuild the conversation from that file. Both paths call the
same `switcher.SwitchTo()` — what differs is whether a process has to die around it.

### The trick that hides the rate-limit menu

When a session limit fires mid-turn, Claude Code issues its own internal
`/rate-limit-options` slash command to show you a menu. cux's `UserPromptSubmit` hook sees
that prompt like any other, recognises the prefix, writes a `switch-requested` signal, and
**blocks** the prompt — so the menu never renders. The wrapper picks up the signal and runs
the kill-and-resume path instead. You see a swap where you'd otherwise see a dialog.

**Key files:** `internal/wrapper/slashcmd.go` (in-place),
`internal/wrapper/wrapper.go` (kill+resume), `internal/switcher/switcher.go` (`SwitchTo`).

---

## 5. How a swap gets decided

Four guards stand between "usage is high" and "change accounts". Any one can veto.

```
  usage        under          over          still         a seat
  cache  ──▶  30 min?  ──▶    cap?   ──▶    over?   ──▶   free?   ──▶  SWAP
               │              │              │              │
               │              │              │              │
               ▼              ▼              ▼              ▼
             stale        under cap      recovered     pool exhausted
               │              │              │              │
               └──────────────┴──────┬───────┴──────────────┘
                                     ▼
                 no swap — your prompt goes through unchanged
```

**The two middle guards are the ones that took incidents to learn.** The freshness check
exists because a failed poll leaves the old reading in place — age is the only evidence
that a number stopped tracking reality (`usage.StaleAfter = 30 * time.Minute`). The
re-check exists because a candidate's five-hour window may have reset since the last poll,
and swapping onto a seat that only *looks* exhausted wastes a good account.

### What the strategy actually picks

`internal/strategy` is a pure function over a tiny `Candidate` struct and the usage cache —
no filesystem, no credentials, trivially testable. Three modes:

- **`drain`** — Use one account until its 7-day cap is near, then move on. Follows your
  explicit order, or auto-orders by highest 7-day utilisation, draining the
  closest-to-limit seat first so you don't leave a nearly-spent account stranded.
- **`balanced`** — Always the lowest 7-day utilisation, ties broken by lowest 5-hour.
  Spreads wear evenly across the pool.
- **`manual`** — Never picks. You supply a target via `/switch <alias>` or nothing happens.

#### Drain-mode 5-hour recovery

`drain` has one more move: once a higher-priority account's 5-hour window recovers, cux can
hop back to it rather than finishing the drain of a lower-priority seat.
`strategy.ShouldRebalance` decides, and `wrapper.evaluateRebalanceSwap` calls it from the
`Stop` branch of `wrapper.step`, emitting `history.TriggerRebalance`.

It is deliberately hard to trigger, because a needless recovery costs a process restart:

- **off unless opted in** — `auto_rebalance` defaults to `false`
- **`drain` only** — `balanced` and `manual` never recover
- **turn boundary only** — evaluated on `Stop`, never mid-turn, and only when no threshold
  swap is already pending (running out of room outranks preferring a different seat)
- **fresh readings only** — a reading older than `usage.StaleAfter` cannot justify the claim
  that another account recovered
- **never over a manual choice** — an in-session `/switch` target, or `ManualSwitchEmail` in
  `state.json`, suppresses it
- **rate-limited** — `rebalanceCooldown` is enforced by reading `TriggerRebalance` entries
  back out of the swap history, so it survives the relaunch a recovery causes and is shared
  between concurrent sessions
- **scoped to the project's seat pool**

> Earlier revisions of this document described this feature as live while it was in fact
> unreachable, and then as dead code. It became reachable in #15.

---

## 6. Three traces

The same machinery, on the three situations it exists for.

### A — you cross the threshold between turns *(in place)*

The common case, and the one you barely notice.

```
$ cux
you  Now refactor the retry logic to use the new backoff.
     │ UserPromptSubmit → cux hook prompt-submit
     │ cache: alice@example.com  5h 91.4%  ≥ threshold 90%
     │ RefreshAll() → still 91.4%, reading is 3 s old
     │ strategy(drain) → bob@example.com  5h 12.0%  7d 44%
     │ SwitchTo("bob@example.com") — keychain + oauthAccount rewritten
     │ hook writes nothing to stdout → Claude Code approves the prompt
cux  alice@example.com → bob@example.com (5h at 91%)

I'll refactor the retry logic…
     └ same PID, same session, same context. The turn never paused.
```

### B — the cap lands mid-turn *(kill + resume)*

Here the turn is already broken, so the heavier path is the only correct one.

```
Let me read the config file…
     │ tool call → HTTP 429 "usage limit reached"
     │ PostToolUseFailure → cux hook rate-limit
     │ classifier: "429" + api-context word → real cap (not chatter)
     │ writes runtime/signals/4021-rate-limited
     │ Claude Code issues /rate-limit-options …
     │   prompt-submit hook intercepts it, blocks it — no menu shown
     │ wrapper poll (100 ms) picks the signal up
cux  rate limit on alice@example.com → swapped to bob@example.com, resuming…
     │ SIGINT → child exits in 0.4 s (5 s grace was available)
     │ waitForTranscript: 4f2a….jsonl unchanged for 200 ms — flushed
     │ SwitchTo("bob@example.com")
     │ exec: claude --model opus --resume 4f2a… "Go continue."

you  What number did I tell you to remember?
4729.
     └ new process, new account, conversation intact via the transcript.
```

### C — the whole pool is spent *(wait for reset)*

An unattended session must ride out an outage rather than die. Since the reset clocks are
published, the first sleep spans the entire wait — there's no polling storm.

```
     │ strategy → no usable seat in the pool
     │ cfg.WaitForReset = true, no explicit target → waitForReset()
     │ RefreshAll() first, so the verdict uses live data
     │ nextAvailability() → bob@example.com resets 14:52
cux  all accounts exhausted. bob@example.com reaches its reset first
     — resuming at 2:53 PM (in 1h 47m).
     │ registry: state=waiting-reset, "resuming at 2:53 PM (1h 47m left)"
     │ countdown runs against the wall clock — a laptop sleep can't freeze it
     │ re-probes at most once a minute, so an early reset resumes early
cux  bob@example.com is available — resuming.
```

> **A subtle promotion.** A hard usage cap sometimes arrives dressed as a generic API
> failure, because the classifier only ever sees error text and Claude Code's wording
> shifts between builds. So before backing off, the retry path refreshes usage and asks
> whether the live account is actually exhausted — if it is, the retry is promoted into a
> swap. Backoff is the wrong tool for exhaustion: there is no capacity to retry into, and
> fixed-interval relaunches would spin against a closed window until a human came back.

---

## 7. Everything is a file

No database, no daemon, no server. Two roots, one lock.

```
~/.claude/                          Claude Code owns this. cux edits surgically.
├─ .claude.json                     only the "oauthAccount" key is ever rewritten
├─ .credentials.json                live token (Linux/Windows; macOS uses Keychain)
├─ settings.json                    cux's 6 hook entries, upserted by signature
├─ commands/switch.md               /switch and /cux:* slash commands
└─ projects/<enc-cwd>/<sid>.jsonl   transcripts — read-only to cux

$BACKUP_ROOT/                       cux's own. XDG on Linux, ~/.cux elsewhere.
├─ state.json                       slots, sequence, per-project pools
├─ accounts/01-alice@example.com/   oauthAccount backup (+ creds on Linux)
├─ usage-cache.json                 last poll per seat, with polled_at
├─ swap-history.json                capped at 1000 entries
├─ .lock                            the one cross-process lock, 10 s timeout
└─ runtime/
   ├─ signals/4021-stopped          the bus — presence is the message
   ├─ sessions/4021.json            heartbeat: one file per wrapper, single writer
   ├─ attach/4021.sock              optional PTY mirror socket
   └─ replay-4021.flag              one-shot: "don't re-evaluate this prompt"
```

### Why the state file is keyed the way it is

Usage limits are per *seat* — one (account, organization) pair — not per email. So the
cache key is `accountUuid|organizationUuid`. Two accounts sharing an email across different
orgs get separate entries, and two different accounts inside one org don't collapse into a
single entry that every refresh overwrites. It falls back to org UUID, then email, for
slots recorded before those fields existed.

### Credential storage is the fiddliest corner

- **Live, macOS** — a Keychain generic password, but under one of two service names, and
  the right item is chosen *by content*, not name. Some managed installs leave the classic
  item holding only an MCP OAuth block, so selecting by name silently yields credentials
  with no account token.
- **Live, Linux/Windows** — `~/.claude/.credentials.json` at mode 0600.
- **Backups, macOS/Windows** — the OS keystore under cux's own service name, `cux-backup`,
  so they're encrypted at rest.
- **Backups, Linux** — 0600 files; there's no guaranteed keystore daemon to rely on.
- **Refresh** — cux holds Claude Code's public OAuth client id, so it can mint a fresh
  access token without Claude Code running at all.

---

## 8. Ten terminals at once

Concurrency is handled by partitioning, not by coordination. Most of the state has exactly
one writer by construction, which removes the need to lock it:

- **Signals** are namespaced by wrapper PID, so no two wrappers can see each other's events.
- **Heartbeats** are one file per PID, written only by that PID, atomically. Liveness is
  the reader's problem — an entry whose PID is gone gets reaped on the next `cux sessions`.
- **Swaps and usage refreshes** are the genuinely shared operations, and those take the
  single file lock.

Two problems only appear at scale, and both have targeted fixes. First, if ten sessions all
poll the usage API at startup, you get rate-limited by the very endpoint you're consulting
about rate limits — so refreshes coalesce: the first through the lock fetches, the rest
find a fresh-enough cache and skip.

Second, when a cap fires, every session sees it at once and they'd all try to swap. The
first through the lock moves the pool; the others need to distinguish "someone already
moved us to a healthy seat" from "we're still on the exhausted one". That's what the
`fromKey` field on a pending swap records — the seat that was live when the decision was
made.

### The PTY belongs to the wrapper, not to claude

When `attach` is enabled, the wrapper runs Claude Code on a pseudo-terminal it owns and
mirrors bytes between your real terminal, the PTY, and any number of socket clients — the
tmux model, in-process. Because the PTY outlives each child, an attached viewer stays
connected straight through a kill-and-resume swap. It's off by default: an always-on PTY
proxy taxes every session with resize jitter and extra CPU, and most people never attach.

---

## 9. Loose threads

Two things worth knowing, found while reading.

- **A doc drift.** The package comment in `internal/signals` says the wrapper polls
  "every ~250 ms", but `internal/wrapper` sets `pollInterval = 100 * time.Millisecond`.
  Harmless, but the comment is the thing a future reader will trust.

- **One interface in 18,410 lines.** As of the Phase 0 survey, the only Go interface in
  the tree was `child` (now `proc.Child`), and it abstracts ConPTY-versus-`os/exec`, not
  vendors. There is no provider seam: Claude Code
  specifics are pinned in nine places — the binary name, the config block, two Keychain
  service names, the OAuth endpoint and client id, the usage API and its window names, the
  six hook events, the `--resume` flag surface, the transcript JSONL shape, and the
  slash-command directory. That's the honest answer to "could this drive a different agent
  CLI": not without a real refactor, and not without solving the two hard parts — a quota
  signal and a turn-boundary signal — which no other CLI currently publishes in the shape
  this design needs.
