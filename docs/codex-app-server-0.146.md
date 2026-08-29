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

## What is still unknown

- Whether a stock TUI auto-attaches to a cux-started app-server, and what a
  second client can then observe. That is the re-scoped #18, and it is **not**
  answered here.
- Whether `thread/resume` on a managed home authenticates. It cannot be answered
  without an authenticated turn, which the auth gate forbids.
- What `turn/steer` does at runtime, as opposed to in the schema.
