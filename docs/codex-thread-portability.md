# What a Codex thread actually depends on

Phase 11 §14, answered by experiment against the real 0.146.0 binary rather
than by reading Rust, because the experiment is cheap, safe and decisive: an
empty home, no credential, no turn.

## The experiment

1. Took the rollout `.jsonl` written by the Phase 10 managed turn, from slot 1's
   home.
2. Copied **only that one file** into a fresh empty directory, under
   `sessions/2026/08/31/`. No `auth.json`, no `config.toml`, no database, no
   plugins, no cache.
3. Started an app-server with `CODEX_HOME` pointed at it.
4. Called `thread/resume` with the thread id.

## The answer: **A — entirely local state, portable between homes**

`thread/resume` **succeeded**, returning the full thread — id, session id,
preview, status.

Three things follow, and each rules out an alternative the question offered:

- **Not account-bound.** It resumed in a home that has never been logged in to
  anything. There is no account in the thread and nothing checked one.
- **No credential needed.** `auth.json` was absent before and absent after.
  (Consistent with Phase 8, which found resume reaching a local lookup without
  a credential; this shows the lookup *succeeding* that way.)
- **No database migration needed.** The destination **built its own
  `state_5.sqlite`** by scanning `sessions/`. cux does not have to move an index
  row, and must not try.

## Minimum transferable state

**One file**: the rollout `.jsonl`, placed under the destination's
`sessions/YYYY/MM/DD/`.

Everything else the destination created for itself: `state_5.sqlite`,
`goals_1.sqlite`, `logs_2.sqlite`, `memories_1.sqlite`, `installation_id`,
`skills/`, `shell_snapshots/`.

**Never transferred**, and none of it was needed: `auth.json`,
`.credentials.json`, `config.toml`, any `*.sqlite`, `plugins/`, `cache/`,
ownership files, or any other session.

## What this does NOT establish

**That a migrated thread can be *continued* on the destination account.**
Loading a thread and running a turn on it are different operations, and only
the second needs a credential. Whether the continuation is attributed to the
destination account — or whether Codex refuses, or silently attributes it
elsewhere — is exactly what **#19** asks, and #19 remains unrun.

**That the source and destination are different accounts.** The measurement
above moved a thread between two homes; it says nothing about accounts.

**`thread/resume.path` is not available.** The protocol has it, and it is the
obvious way to resume a rollout without placing it in the destination's session
tree — but 0.146.0 answers `thread/resume.path requires experimentalApi
capability`, and the field is marked *"[UNSTABLE] FOR CODEX CLOUD - DO NOT
USE."* So migration means putting the file where the destination looks, not
pointing the destination at the file.

## Consequences for the design

- Thread-only migration is **mechanically trivial**: copy one file. The
  difficulty in Phase 11 was never the mechanism; it is knowing whether the
  destination account may legitimately continue the conversation.
- The rollout contains the **conversation itself** — prompts and replies. Moving
  it moves content between two of the user's own homes, which is fine and worth
  stating: this is the one place cux touches conversation content, and it does
  so by copying a file, never by reading it.
- Because the destination rebuilds its own index, a migration that copies the
  file and stops is complete. There is no half-indexed state to clean up.
