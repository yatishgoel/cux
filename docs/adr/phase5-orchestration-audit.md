# Phase 5 orchestration audit

Every Claude-specific reference remaining in the orchestration layers
after the Phase 5 slices, classified.

**Scope.** All non-test `.go` files in `internal/wrapper`,
`internal/hooks`, `internal/monitor`, `internal/switcher`,
`internal/strategy`, and `cmd/cux` — including `cmd/cux/attach.go` and
`cmd/cux/runtime.go`, not only `main.go`.

**Counts are occurrences, not lines**, and were produced by a script over
that file set rather than by hand. The first version of this document had
hand-written counts: one was wrong by a factor of four, one omitted two
of its four files, one "none" was false, and the largest category —
user-facing strings — had no row at all. Counting by hand is how an audit
becomes a claim about what its author remembered looking at.

Four categories, from the Phase 5 brief:

- **A** — correctly Claude-specific, inside the adapter
- **B** — cross-version or user-facing compatibility requirement
- **C** — intentional supervisor-owned cux behavior
- **D** — provider-neutral orchestration leak

## What a grep no longer finds

These are the useful "none"s, each verified by the script rather than
asserted:

| Search | Occurrences |
|---|---|
| `usage.Fetch` | 0 — the function no longer exists |
| `ProjectTranscriptDir` / `paths.ClaudeDir` | 0 |
| `claudeBin` / `CUX_CLAUDE_BIN` | 0 |
| `api.anthropic.com` / `anthropic-beta` | 0 |
| `hookinstall.*` | 0 |
| a signal name in a decision | 0 |

`hookinstall` reached 0 in this slice. The first version of it left `cux
install-hooks` calling the package directly — the one caller the refactor
skipped — with the same VerifyOnPATH-then-Install logic written a second
time in four different strings and a warning indent one space narrower.
It now goes through `InstallRuntimeOnly`, keeping its own wording.

## What remains

| Reference | Where | Count | Class |
|---|---|---|---|
| `claudeVerifier` | `switcher/dispatch.go` 1, `swap.go` 6 | 7 | **D** → #80 |
| `creds.*` | `switcher/switcher.go` 13, `swap.go` 7, `monitor` 12, `cmd/cux/main.go` 6 | 38 | **D** → #81 |
| `claudecfg.*` | `switcher/switcher.go` 3, `swap.go` 1, `monitor` 2 | 6 | **D** → #81 |
| error-prose matching | `hooks/hooks.go:1292` | 1 | **D** → #81 |
| `FiveHour` / `SevenDay` | `wrapper.go` 29, `hooks` 26, `cmd/cux/main.go` 15, `strategy` 11, `slashcmd` 4 | 85 | **D** → #82 |
| `SevenDayOpus` / `SevenDaySonnet` | `strategy/strategy.go` | 2 | **D** → #82 |
| `paths.ClaudePIDFile` | `wrapper.go` 3, `slashcmd.go` 1 | 4 | **D** → #84 |
| strings naming Claude | `cmd/cux` 22, `switcher` 10, `hooks` 3, `wrapper` 5, `monitor` 1 | 41 | **B/C** — see below |
| `settings.json` in prose | `cmd/cux/main.go` 2, `hooks` 1 | 3 | **B** |
| `CLAUDE_CONFIG_DIR` in prose | `switcher` 1, `cmd/cux` 1 | 2 | **B** |
| `.jsonl` in a comment | `hooks/hooks.go:1014` | 1 | **D** → #84 |
| `signals.Write` | `hooks` 8, `slashcmd` 2 | 10 | **C** → #78 |
| `signals.Dir` / `CleanupForPID` | `wrapper.go` | 3 | **C** |
| `provider.NewContext(provider.Claude)` | `cmd/cux/main.go` 5, `runtime.go` 1 | 6 | **C** |

### The 85 window-field reads, and the 2 model ones

The largest D by an order of magnitude, and the one whose size is the
useful number: 85 occurrences across five files, not the "×8 / ×4 / three
unnamed" the first version of this document reported.

`SevenDayOpus` and `SevenDaySonnet` are a strictly stronger form of the
same leak — they name Anthropic *models* — and belong to the same fix.

Filed as #82, with the reason it is not a mechanical substitution: the
two decisive windows have different caps and are consulted in **opposite
orders** by the two threshold branches, and there are four hand-written
copies of the hard-limit rule, two of which already disagree.

### The 41 strings, which the first version omitted entirely

Split by what they are:

- **B — naming what the user must type or has configured.** `claude
  login`, `cux add`, `CLAUDE_CONFIG_DIR`, `~/.claude/settings.json`, the
  `claude` theme name (a persisted config value), and the `claude`
  binary in the passthrough help. A user reading these needs the real
  name; a provider-neutral phrasing would be less useful, not more.
- **C — cux narrating its own behavior**, e.g. "no active cux wrapper
  found — start Claude with `cux` first". These become wrong the day a
  second provider exists, and the fix is per-message rather than
  structural: each is a sentence to be re-worded by whoever adds the
  provider that makes it false.

Not filed as a D because there is no seam that would fix them — a string
table keyed by provider is a worse artifact than 41 sentences someone
reads once. Recorded so that the next phase knows the count.

### The C entries, and the one that is arguable

**`signals.Write`.** The transport is not Claude's — it is cux's, and it
exists because Claude Code runs cux's hooks. `SwitchRequested` in
particular is `EmitOriginated`: cux telling its own supervisor that a
human asked for a switch.

The honest caveat is that the *read* side moved behind `EventSource` in
#64 and the write side did not, so the seam is asymmetric. That is a
shape question, filed as #78, and it is the one row here that may yet
turn out to be a D. It is marked C because the transport's ownership is
what the classification is about, not the symmetry of the interface.

**`provider.NewContext(provider.Claude)` ×6.** The supervisor *asserts*
Claude rather than resolving it. `internal/provider/context.go` names
this class explicitly, and this slice added two more instances. It is C
rather than D because there is nothing to resolve from yet: no config
key, no flag, no stored provider. It becomes a D the moment there is,
and the six sites are where the resolution lands.

**`signals.Dir` / `CleanupForPID`.** Runtime-directory lifecycle. No
event semantics.

## What this audit does not cover

Reachability. Every D above is reachable **only by Claude today**,
because every dispatch that selects a provider fails closed and no second
provider exists. They become live the moment one does, which is why they
are recorded now rather than discovered then.

The architecture tests cover shape rather than reachability: `ARCH-001`
that no dispatch falls back to Claude, `ARCH-002` and `ARCH-004` that the
leaf packages stay leaves, `ARCH-003` that no adapter imports an
orchestrator, and the `SAFETY-00x` rows that an unrecognised provider
obtains no runtime, sessions, usage source, event source, swapper or
integration.
