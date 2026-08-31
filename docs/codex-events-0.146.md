# Codex 0.146.0 runtime events: what they are before cux converts them

Read from `rust-v0.146.0` (`e363b08`), the revision matching the installed
binary. Wire names come from `app-server-protocol/src/protocol/common.rs`;
payloads from `protocol/v2/`.

Written before any conversion to a neutral model, because the conversion is
where semantics get lost, and two of the facts below are ones a reasonable
reader would guess wrong.

## The two that matter most

**`turn/completed` is the TERMINAL notification, not the success one.** It
carries a `Turn` whose `status` is one of `completed`, `interrupted`, `failed`
(`TurnStatus`, `protocol/v2/turn.rs:30`). A failed turn and an interrupted turn
both arrive as `turn/completed`. Treating the method name as success is the
single most available way to report a failed turn as a good one.

**`error` does not necessarily end a turn.** `ErrorNotification` carries
`will_retry: bool`, documented upstream as *"Set to true if the error is
transient and the app-server process will automatically retry. If true, this
will not interrupt a turn."* So an `error` with `will_retry: true` is progress
evidence, not a terminal condition — and it is the protocol's own answer to
Phase 0's worry about indefinite internal retry loops.

## Turn lifecycle

| Wire | Direction | Identity | Terminal | Notes |
|---|---|---|---|---|
| `turn/started` | server→client | `threadId`, `turn.id` | no | `TurnStartedNotification{thread_id, turn: Turn}` |
| `turn/completed` | server→client | `threadId`, `turn.id` | **yes** | status ∈ completed/interrupted/failed; `turn.error` populated only when failed |
| `turn/diff/updated` | server→client | `threadId`, `turnId` | no | progress evidence |
| `turn/plan/updated` | server→client | `threadId`, `turnId` | no | progress evidence |
| `turn/moderationMetadata` | server→client | `threadId`, `turnId` | no | |
| `error` | server→client | `threadId`, `turnId` | **only when `will_retry` is false** | `TurnError` |

`Turn` also carries `startedAt`, `completedAt` (unix seconds) and `items`.

## Thread lifecycle

| Wire | Identity | Notes |
|---|---|---|
| `thread/started` | `threadId` | 8G: reaches connections that never subscribed |
| `thread/status/changed` | `threadId` | `ThreadStatus`, tagged on `type` |
| `thread/tokenUsage/updated` | `threadId`, `turnId` | per-turn tokens, **not** account quota |
| `thread/closed`, `thread/archived`, `thread/deleted`, `thread/unarchived` | `threadId` | |
| `thread/name/updated`, `thread/goal/updated`, `thread/goal/cleared` | `threadId` | |
| `thread/compacted` | `threadId` | |

`ThreadStatus` is `notLoaded` | `idle` | `systemError` | `active{activeFlags}`,
and `ThreadActiveFlag` is **`waitingOnApproval`** or **`waitingOnUserInput`**.

That is §11's *AwaitingHuman*, stated natively by the protocol. cux does not
have to infer it from silence, and must not: a thread `active` with
`waitingOnApproval` produces no token movement and no item events, and a
watchdog reading that as a stall would be killing a runtime that is waiting for
the user.

## Items

`item/started`, `item/completed`, `item/agentMessage/delta`,
`item/reasoning/{textDelta,summaryTextDelta,summaryPartAdded}`,
`item/commandExecution/outputDelta`, `item/fileChange/{outputDelta,patchUpdated}`,
`item/mcpToolCall/progress`, `item/autoApprovalReview/{started,completed}`,
`item/plan/delta`, `item/commandExecution/terminalInteraction`.

All carry `threadId` and an item id; the deltas carry content. **cux keeps the
identifiers and the shape and drops the content** — this is operational state,
not conversation memory.

## Server→client requests (human interaction)

These are *requests*, not notifications: the server waits for an answer.

`item/commandExecution/requestApproval`, `item/fileChange/requestApproval`,
`item/permissions/requestApproval`, `item/tool/requestUserInput`,
`mcpServer/elicitation/request`, `item/tool/call`.

Plus the two cux reserves and will never answer:
`account/chatgptAuthTokens/refresh`, `attestation/generate`.

`serverRequest/resolved` (a notification) says a pending one was answered.

## Structured errors — no string parsing

`TurnError{message, codexErrorInfo, additionalDetails}`, where `codexErrorInfo`
is `CodexErrorInfo` (`protocol/src/protocol.rs:1758`), serialised `snake_case`:

`context_window_exceeded`, `session_budget_exceeded`, `usage_limit_exceeded`,
`server_overloaded`, `cyber_policy`, `http_connection_failed{httpStatusCode}`,
`response_stream_connection_failed{…}`, `internal_server_error`,
`unauthorized`, `bad_request`, `sandbox_error`,
`response_stream_disconnected{…}`, `response_too_many_failed_attempts{…}`,
`active_turn_not_steerable{turnKind}`, `thread_rollback_failed`, `other`.

Upstream's own `affects_turn_status()` excludes exactly two —
`thread_rollback_failed` and `active_turn_not_steerable` — from failing a turn.

**`usage_limit_exceeded` is not a network error and not `unauthorized`.** They
drive different future recovery and are three different variants here, so cux
never has to guess. `codexErrorInfo` is `Option`, so a missing one is
"unclassified", never a default class.

## Account and rate limits

`account/updated`, `account/rateLimits/updated`. These are the *account quota*
surface and are distinct from `thread/tokenUsage/updated`, which is the *turn*'s
token consumption. The existing usage monitor stays authoritative for quota;
turn tokens feed live task state only.

## Ordering

Phase 8 observed responses arriving out of order (ids 6, 3, 4, 2), which is why
id correlation is mandatory. **Notification ordering within one thread has not
been characterised** and is not assumed: cux's state machine rejects impossible
transitions rather than trusting arrival order, and a `turn/completed` for an
unknown turn is recorded as such rather than inventing the turn.

## Absence has no meaning

There is no notification for "the model is thinking", and no heartbeat. So:

- **absence of events is not failure** — it is a long tool call, a long
  reasoning block, or a human being asked something;
- **absence of `turn/completed` is not success**, which is the inverse mistake
  Phase 0 warned about for usage-limit turns;
- the only *positive* evidence of liveness is a frame arriving, and the only
  positive evidence of a terminal outcome is `turn/completed` with a status.

## What cux may synthesize

Nothing that Codex emits. cux may *observe* (a frame arrived), *originate* (cux
sent an interrupt), and *infer* (the watchdog's classification) — and the three
are kept distinct in the event model, so an inferred stall can never be reported
as something Codex said.

---

# The first managed turn, observed

Run on 2026-08-31 against a cux-owned app-server on an **active** slot, over a
unix socket, with the most boring possible prompt (a fixed string, no tools, no
shell, no repository access). One turn, once.

## The sequence

```
remoteControl/status/changed
thread/started
mcpServer/startupStatus/updated
thread/status/changed
turn/started                       status=inProgress
mcpServer/startupStatus/updated    ×3
item/started
item/completed
item/started
item/agentMessage/delta            ×7
item/completed
thread/tokenUsage/updated
account/rateLimits/updated
thread/status/changed
turn/completed                     status=completed
mcpServer/startupStatus/updated
```

## What it confirmed

- **`turn/completed` carries the status**, and the status is what says the turn
  succeeded. The characterisation read from source holds.
- **`turn/started` arrives after the `turn/start` response**, so the response is
  not the only evidence a turn began.
- **`item/started` … `item/completed` bracket each item**, with deltas between.
- **`thread/tokenUsage/updated` and `account/rateLimits/updated` arrive together
  near the end** — and they are different things, which is why cux keeps them
  apart: the first is the turn's tokens, the second is account quota.
- **No `account/chatgptAuthTokens/refresh`.** cux was never asked to refresh,
  which is what the architecture predicted: external auth is only installed
  through `account/login/start`, which cux refuses.
- **Neither credential rotated.** The slot's `auth.json` and the native one were
  byte-identical afterwards, and both still authenticated.
- **Nothing was dropped** — a whole turn fits comfortably in the event buffer.

## What it corrected

Two things cux had wrong, both of which had passing fixture tests written from
the same wrong assumption:

- **`turn/start` returns `{turn: Turn}`**, so the id is at `turn.id`. The
  harness read `turnId`, got an empty string, matched no terminal event and
  waited out its deadline — while the turn completed perfectly. The observation
  was right and the plumbing was wrong.
- **`thread/tokenUsage/updated` carries `{total, last, modelContextWindow}`**,
  each of `total` and `last` being a full breakdown. cux read the breakdown
  fields at the top level, so **every real reading parsed as zero**. The fixture
  agreed with the parser and both disagreed with the server.

That second one is the argument for running a real turn at all. A fixture
written from the same misreading as the code under test proves the two agree,
and nothing else. The fixtures are now built from the shapes above.
