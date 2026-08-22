# Phase 5 orchestration audit

Every Claude-specific reference remaining in the orchestration layers
(`wrapper`, `hooks`, `monitor`, `switcher`, `strategy`, `cmd/cux`) after
the Phase 5 slices, classified.

Four categories, from the Phase 5 brief:

- **A** — correctly Claude-specific, inside the adapter
- **B** — cross-version or user-facing compatibility requirement
- **C** — intentional supervisor-owned cux behavior
- **D** — provider-neutral orchestration leak

Every D is fixed or filed. None is fixed here: each needs a seam Phase 5
deliberately did not build, and building one under the "behavior must not
change" rule is what the next phase is for.

## What moved, and what a grep now finds

| Search | Outside `internal/providers` | Class |
|---|---|---|
| `usage.Fetch` | none — the function no longer exists | — |
| `ClaudeProjectsDir` / `ProjectTranscriptDir` / `.jsonl` | none | — |
| `claudeBin` / `CUX_CLAUDE_BIN` / `exec.ExitError` | none | — |
| `api.anthropic.com` / `anthropic-beta` | none | — |
| signal names in a decision | none | — |
| `claudeVerifier` | `switcher/dispatch.go:80`, `swap.go:210-219` | **D** → #80 |
| `creds.*` | `monitor/monitor.go` ×12, `switcher/switcher.go` ×7 | **D** → #81 |
| `claudecfg.ReadOAuthBlock` | `switcher` ×3, `monitor` ×2, `swap.go:257` | **D** → #81 |
| error-prose matching | `hooks/hooks.go:1292` | **D** → #81 |
| `FiveHour` / `SevenDay` field reads | `wrapper` ×8, `slashcmd` ×4, `hooks`, `strategy`, `cmd/cux` | **D** → #82 |
| `signals.Write` | `hooks` ×6, `wrapper/slashcmd.go` ×2 | **C** (see below) |
| `signals.Dir` / `CleanupForPID` | `wrapper/wrapper.go:124-130` | **C** |
| `hookinstall.*` | `cmd/cux/main.go:848,855` | **C** |
| `"claude"` literal | `cmd/cux/main.go:1183,1323` | **B** |

## The C entries, and why they are not leaks

**`signals.Write` from `hooks` and `slashcmd`.** The signal transport is
not Claude's — it is cux's, and it exists because Claude Code runs cux's
hooks. `SwitchRequested` in particular is `EmitOriginated`: cux telling
its own supervisor that a human asked for a switch.

That said, the *read* side moved behind `EventSource` in #64 and the
write side did not, so the seam is asymmetric. Whether that is one
channel with a write path or two channels is a shape question, filed as
**#78**, and it is the one C entry that may yet turn out to be a D.

**`signals.Dir` / `CleanupForPID`.** The lifecycle of cux's own runtime
directory. Nothing about event semantics.

**`hookinstall` in `cmdInstallHooks`.** `cux install-hooks` is a command
explicitly about Claude Code's hooks, in the one package the layering
permits to know both an orchestrator and an adapter. `cux setup` and
`cux uninstall-hooks` go through the integration seam; this one is
hooks-only by design and has no neutral meaning to route.

## The B entry

`cmd/cux/main.go:1183` and `:1323` name `claude` in help text and in the
unknown-subcommand passthrough. The passthrough is a documented contract
— any unrecognised first argument goes to the agent — and users script
against it.

## What this audit does not cover

Reachability. Every D above is reachable **only by Claude today**,
because every dispatch that selects a provider fails closed and no second
provider exists. They become live the moment one does, which is why they
are recorded now rather than discovered then.

The architecture tests cover the shape rather than the reachability:
`ARCH-001` that no dispatch falls back to Claude, `ARCH-003` that no
adapter imports an orchestrator, and the `SAFETY-00x` rows that an
unrecognised provider obtains no runtime, sessions, usage source, event
source, swapper or integration.
