# Phase 17 — release readiness

Recorded at `c29d7e82f0fed2c5737413e2014f95eaffda9619`, after all six slices merged and
before any tag exists.

## What changed, in one line each

| Slice | PR | What it fixed |
|---|---|---|
| 17A | #173 | The working tree declared **upstream's published release version** as its own |
| 17B | #174 | The updater could downgrade, hang, and install a tag it never validated |
| 17C | #175 | The shell installer had **no checksum gate at all**, then two that failed open |
| 17D | #176 | The release workflow published with no validation — and could never have published |
| 17E | #177 | The docs advertised three install paths and all three 404'd |
| 17F | #178 | Nothing proved an upgrade leaves credentials, memory and task ownership alone |

## The three defects that mattered most

**`v0.3.11` was never ours.** `cmd/cux/main.go` carried `var version = "0.3.11"`, and that
is a *live published release of `inulute/cux`* — the upstream project this one is derived
from — shipping the same five artefact names this repository builds. Every build made from a
checkout reported itself as a real, downloadable binary that it was not, and
`npm/install.js` built its download URL from the same borrowed identity.

**A malicious release tag was arbitrary code execution.** `tag_name` went unvalidated into
the artefact URL, and github.com collapses dot segments there — verified live, twice:

```
GET github.com/yatishgoel/cux/releases/download/v1/../../../../../golang/go  ->  HTTP 200
```

So a release tagged `v0.5.0/../../../../../attacker/mirror/releases/download/v1` fetched
**both the binary and its `.sha256` from the attacker's repository**, and verification
passed, because the same place supplied both halves. A reviewer reproduced the whole chain
against the shell installer and watched a foreign binary install with exit 0.

**A guard that fires only sometimes is worse than no guard.** The installer's
artefact-identity check read `[ -n "$got_version" ] && [ "$got_version" != "$want" ]`, so it
fired only for artefacts that *ran*. A zero-byte file, an HTML error page, a
wrong-architecture binary and a script that exits 3 each installed cleanly — with a valid
checksum, a blank `Installed:` line, and exit 0. The same shape sat on the *existing*
install, so one bad install silently disabled the guards that would have caught the next.

## What is true now

- The working tree declares **no release version at all**. One exists only at a tag, stamped
  by the release workflow, and `scripts/relver` runs the binary's own predicate so there is
  one definition rather than a Go constant and a shell regex that can drift.
- Every build names the commit it came from, and **that cannot be overridden** — the
  fabricable ldflags source was deleted rather than cross-checked.
- Tags, asset names, browser links and `--version` are validated where they are parsed.
- `IsNewer` **fails closed**. It used to fall back to `strings.Compare`, where every
  non-numeric tag outranks every version, so `vlatest` installed over anything.
- Anonymous first, `gh` only when the repository is not anonymously visible — so **going
  public simply stops requiring a credential**, and cux never holds a token.
- The installer, the updater and the npm postinstall all fail closed on an unverifiable
  download, and all three now interrogate the artefact before trusting it.
- The release workflow validates before publishing, holds a write token in one job, pins
  every action to a commit, checks every artefact's platform/commit/cleanliness, publishes
  from a draft, and reads the release back.
- An upgrade changes **nothing on disk but the binary** — proven by snapshotting a whole
  seeded home directory, not by listing the files someone remembered.

## Platform support — what has been run

| Platform | State |
|---|---|
| `darwin/arm64` | Supported. Developed on; full suite. |
| `linux/amd64` | Supported. Full suite on every CI run. |
| `darwin/amd64` | Built, never executed. |
| `linux/arm64` | Built, never executed. |
| `windows/amd64` | **Experimental.** Never executed, and #16 is an open Windows defect. |

A cross-build proves the code compiles for a target. It proves nothing about how it behaves
there (§8).

## Known limitations, stated rather than discovered later

- **A tag pushed at a commit whose own copy of `release.yml` has been edited** runs that
  edited workflow. A push-tag event always does. The only real control is a tag-creation
  ruleset, and branch protection is unreadable on this plan.
- **`overwrite_files: false` does not refuse** — at the pinned action SHA it logs and skips,
  returning success. It protects same-named asset bytes and nothing else; a second publish
  still rewrites the release body. The guard job is the actual stop.
- **Version collision with upstream is a judgement, not a mechanism.** `relver` validates
  shape, not novelty; nothing stops someone tagging `v0.3.11`, which upstream has published.
  `docs/cux-versioning.md` records why the fork starts at `v0.4.0`.
- **`gh` is required while the repository is private**, and there is no way around it short
  of cux holding a GitHub token, which it will not do.
- **npm is unpublished and unpublishable** while the repository is private. Deferred, not
  abandoned.

## Outcome

**`v0.4.0` was approved and published** at `afd5b98e47142ac211ffdc97d33399432f9c5bb1` — the
first release this repository has ever had, and the first tag ever pushed to it.

Verified rather than assumed:

- The tag dereferences to exactly the approved commit.
- Eleven assets: five binaries, five `.sha256` sidecars, and a `SHA256SUMS` manifest with
  five entries.
- Installed through the **documented command**, into a temporary directory, on a machine
  that already had a different cux — which was byte-identical afterwards.
- The installed binary's digest matches the published sidecar and the manifest.
- It reports `cux 0.4.0 (commit afd5b98e4714)` and `Channel: release`, so the ldflags stamp
  and the toolchain's VCS stamp both survived the real build.
- `cux upgrade --check` resolves the private release through `gh`; a real upgrade from an
  isolated 0.3.0 build downloaded, verified, interrogated and replaced it, producing bytes
  identical to the published artefact and leaving no debris.

One thing worth recording because it happened for real: the first attempt at the documented
install ran with an isolated `HOME`, so `gh` had no configuration — and **the pipeline
exited 0 having installed nothing**, exactly as `docs/installation.md` warns. The warning
is there because this is easy to do, and the answer is the one the doc gives: check for the
binary, not the exit code.

`#19` remains **UNRUN**.
