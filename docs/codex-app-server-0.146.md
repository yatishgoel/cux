# The Codex app-server, as 0.146.0 actually behaves

**Phase 8A. Read-only discovery, safety LEVEL 1 (real binary, no authentication,
no model turn, no login/logout, no credential refresh).**

Every claim here was produced by running the **real** 271 MB binary at
`…/@openai/codex-darwin-arm64/vendor/aarch64-apple-darwin/bin/codex`. `codex` on
`PATH` is a ~50-line Node shim; Phase 6 drew three wrong conclusions from probing
it, so nothing below comes from the shim.

Where this contradicts `docs/codex-integration-phase0.md`, **the binary wins**
and the contradiction is called out.

---

## The protocol is self-describing, offline

```
codex app-server generate-json-schema --out DIR
```

emits the whole protocol — 590 KB v1, 498 KB v2 — with no network, no auth, no
config. That is the source of truth, and it removes the need to guess.

| direction | count |
|---|---|
| client → server requests | 90 |
| **server → client requests** | **10** |
| server → client notifications | 70 |
| client → server notifications | 1 (`initialized`) |

`testdata/codex-protocol/methods-0.146.0.json` pins the **method names only**.
Not the payload shapes: cux depends on a small subset, and checking in half a
megabyte of schema would make a diff unreadable at exactly the moment a version
bump made it matter.

## The finding that shapes the whole phase

**`account/chatgptAuthTokens/refresh` is a *server → client* request.**

```
params:   { reason: "unauthorized", previousAccountId: string|null }
response: { accessToken: string, chatgptAccountId: string, chatgptPlanType: string|null }
```

Its own description: *"Codex attempted a backend request and received 401
Unauthorized"*, and *"Clients that manage multiple accounts/workspaces can use
this as a hint to refresh the token for the correct workspace."*

So the app-server does not refresh on its own — **it asks whichever client is
connected to hand back a fresh access token**. The refresh lifecycle belongs to
whoever answers.

That converts Phase 7's open custody question into something enforceable in
code. A cux client that never implements this method never spends a refresh
token, and "never implements it" is a property a test can hold to. It is a far
better gate than "do not launch Codex", because it survives someone launching
Codex.

Nothing negotiates it: `InitializeCapabilities` has `experimentalApi`,
`mcpServerOpenaiFormElicitation`, `optOutNotificationMethods` and
`requestAttestation` — no auth-refresh opt-in. The server may ask any client.
Refusing is the client's only lever.

## Two transports, two framings

| `--listen` | framing | notes |
|---|---|---|
| `stdio://` (default) | **newline-delimited JSON** | no `Content-Length`; **stdin EOF terminates the server** |
| `unix://` | **WebSocket** | `HTTP/1.1 101 Switching Protocols`, verified by handshake |
| `ws://IP:PORT` | WebSocket | `--ws-auth capability-token \| signed-bearer-token` for non-loopback |
| `off` | — | |

Plain NDJSON written to the unix socket gets the connection closed. Phase 0 was
right that the UDS transport is WebSocket; it did not record that stdio is *not*.

**Responses arrive out of order.** In one probe, ids came back 6, 3, 4, 2.
Correlation by request id is mandatory, not an optimisation.

An unknown method returns JSON-RPC `-32600` and enumerates every valid variant
in the message.

## The socket, and a hard macOS constraint

`unix://` with no path puts the socket at
`$CODEX_HOME/app-server-control/app-server-control.sock`, created by Codex at
mode `0600`.

That default is **unusable for a cux managed home on macOS**:

```
managed home  /Users/…/.cux/providers/codex/accounts/01-…-gmail.com   77 chars
+ suffix      /app-server-control/app-server-control.sock             43 chars
= socket path                                                        120 chars
macOS SUN_LEN                                                        104
```

Measured, not estimated — the first attempt from the scratchpad died with
`Error: path must be shorter than SUN_LEN`. Phase 0 warned about this in the
abstract; here is the concrete number, and it means **cux must place the socket
somewhere short and pass it explicitly**, not inherit the default.

`unix://PATH` parses PATH as a URL authority, so `unix:///tmp/x` is read as host
`tmp`, and it wants a **directory** rather than a socket file. The bare `unix://`
form is the one that behaves predictably.

## What runs without authentication

Verified against an empty fixture `CODEX_HOME`:

- `initialize` → `{ userAgent, codexHome, platformFamily, platformOs }`
- `thread/list` → `{ data: [], nextCursor: null, backwardsCursor: null }`
- `thread/loaded/list` → `{ data: [], nextCursor: null }`
- `model/list` → the full model catalogue
- an unknown method → a proper JSON-RPC error

The server emits `remoteControl/status/changed` unprompted on connect.

**app-server startup writes to `CODEX_HOME`** — `installation_id`,
`state_5.sqlite`, `logs_2.sqlite`, `memories_1.sqlite`, `goals_1.sqlite`, skills
markers — but **creates no `auth.json`** in an unauthenticated home. Runtime
state changing is expected and allowed; credential mutation is the red line.

## Where Phase 0 and Phase 6 are now out of date

**`remote_control` is not simply "removed".** The *feature flag* reports removed,
and yet `codex remote-control` is a live top-level subcommand, `app-server
daemon` has `enable-remote-control` / `disable-remote-control`, and
`remoteControl/status/changed` is a protocol notification the server sends
unprompted. A feature flag is not a capability, and #106 should stop treating
the flag as the answer.

**`turn/steer` exists in the protocol** — it is one of the 90 client requests in
0.146.0 — even though the `steer` feature flag reports `removed`. `CODEXCAP-004`
was right to refuse to identify the flag with the RPC. The RPC is real; whether
it *works* is a runtime question, not a flag question.

**`app-server` is still `[experimental]`** in the binary's own help, as are
`remote-control`, `cloud`, `exec-server`, `generate-ts` and
`generate-json-schema`. Phase 0 called the methods stable.

## Many clients, one app-server (8G, #18)

All of this is runtime evidence from 0.146.0 against an **empty** home, asserted
by `internal/codexruntime.Test*` in `multiclient_test.go`. No turn was sent.

**Connections are not exclusive.** One app-server on one unix socket answers
several clients. Each performs its own `initialize` and each is told the same
`codexHome`. `stdio` cannot do this — one process, one pair of pipes — so the
multi-client question only exists on the socket transport.

**A thread belongs to the server, not to a connection.** A thread client A
creates appears in B's `thread/loaded/list` immediately, and `thread/read`
expands it for B with no subscription of any kind. When A disconnects, the
thread is still there.

**`thread/list` and `thread/loaded/list` answer different questions.** A thread
that has had no turn appears in `loaded/list` and NOT in `list`, and
`thread/resume` on it fails with *"no rollout found for thread id"*. So `list`
enumerates rollouts on DISK and `loaded/list` enumerates what the server holds
in memory. Anything cux calls "the sessions" has to say which it means.

**Subscription follows the creator.** The connection that started a thread is
subscribed to it (`thread/unsubscribe` → `unsubscribed`); a connection that
merely observes the same thread is `notSubscribed`.

**Delivery is not subscription.** That same `notSubscribed` connection receives
`thread/started` for the thread anyway. So neither direction of the inference
holds: not being subscribed is no reason to expect silence, and receiving events
is not evidence of a subscription.

**`optOutNotificationMethods` is real, and it is per-connection.** Same server,
same action by A: a plain second client receives `thread/started`; one that
passed `capabilities.optOutNotificationMethods: ["thread/started"]` at
`initialize` does not. Filtering is negotiated per connection, not configured on
the server.

**A daemon topology exists and is opt-in.** `codex app-server` has `daemon`
(`bootstrap`, `start`, `restart`, `stop`, `version`, and remote-control
enable/disable) and `proxy` — *"proxy stdio bytes to the running app-server
control socket"*. The binary carries the matching errors: *"app-server control
socket is already in use at"*, *"failed to upgrade control socket websocket
connection"*. Nothing observed suggests a stock TUI starts one: this machine has
run the TUI for months and has no control socket under `~/.codex` and no codex
process running.

**Which is why `Connect` may never authenticate.** cux dials a socket it did not
create only through `codexruntime.Connect`, and the `Peer` it returns carries
`MayAuthenticate: false` and `NotOwned` — because the server on the other end
may be that shared daemon, serving the NATIVE home with the real refresh token.
The home a peer reports is recorded as `ClaimedHome`, never as identity.

## What is still unknown

- **Who the server asks to refresh when several clients are connected.** A
  second connection is a second candidate answerer for
  `account/chatgptAuthTokens/refresh`, and the routing rule cannot be observed
  without a credential and a 401 — which needs a turn. cux does not depend on
  the answer: the reservation refuses that request on *every* client, so no
  routing rule makes cux the refresh owner. That is the safety property, not
  knowledge of the routing.
- Whether per-thread ITEM events (as opposed to lifecycle events like
  `thread/started`) are subscription-scoped. Producing one requires a turn.
- Whether `thread/resume` on a managed home authenticates. It cannot be answered
  without an authenticated turn, which the auth gate forbids.
- What `turn/steer` does at runtime, as opposed to in the schema.
