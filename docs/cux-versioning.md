# Versioning and build identity

## The source of truth is the tag

A cux release version exists in exactly one place: **an annotated tag on
`yatishgoel/cux`**. It is not written down in the repository, and that is deliberate.

The working tree declares no release version at all. `internal/buildinfo` compiles in
`0.0.0-dev`, `npm/package.json` declares `0.0.0-dev`, and the release workflow is the only
thing that ever stamps a real number:

```
-ldflags "-X github.com/yatishgoel/cux/internal/buildinfo.version=<tag minus v>"
```

So the four things §4 says must agree cannot disagree, because three of them are derived
from the fourth:

| | Value |
|---|---|
| git tag | `v0.4.0` |
| binary (`cux version`) | `0.4.0` |
| GitHub release | `v0.4.0` |

`internal/audit` fails the build if either default is edited back into a release number, and
the release workflow refuses to build a tag `buildinfo.IsRelease` rejects — `scripts/relver`
runs the binary's own predicate so a shell regex cannot drift away from it.

**npm is not in that table on purpose.** `npm/package.json` says `0.0.0-dev` and nothing in
the repository can make it say anything else: the audit guard forbids committing a release
number, and the release workflow has no npm step. So `npm/install.js` would resolve
`releases/download/v0.0.0-dev/…` and 404. That is deliberate — the package is unpublished
and unpublishable while the repository is private (see #171) — but it means **the npm path
is currently broken by construction, not merely unpublished.** Publishing it later requires
a release-time `npm version ${VERSION} --no-git-tag-version`, stamped from the tag exactly
as the binary is; the working tree would still say `0.0.0-dev`.

## Why the working tree says `0.0.0-dev`

Until Phase 17 it said `0.3.11`, and that was not a placeholder.

**`v0.3.11` is a published release of `inulute/cux`**, the upstream project this one is
derived from, carrying the same five artefact names this repository's workflow produces.
Every build made from a checkout therefore claimed to be a real, downloadable binary that
it was not — and `npm/install.js` built `releases/download/v${version}` from the same
borrowed identity.

`0.0.0-dev` cannot be published by construction: `buildinfo.IsRelease` accepts only a plain
`MAJOR.MINOR.PATCH`, so a pre-release suffix is structurally disqualifying. Loosening that
predicate is sabotage S321.

## What a build calls itself

```
0.4.0 (commit 6febfb00ab07)              a stamped release
0.4.0 (commit 6febfb00ab07, modified)    a release built from a dirty tree — a defect
0.0.0-dev+6febfb00ab07                   what `go build ./cmd/cux` produces
0.0.0-dev+6febfb00ab07 (modified)        …with uncommitted changes
0.0.0-dev                                built outside a repository, e.g. a source tarball
```

The commit costs nothing to record: Go stamps `vcs.revision` and `vcs.modified` into every
binary built from a checkout and keeps doing so under `-trimpath`, which is what the release
workflow uses. That is §11's inspectable source→artefact relationship, available even for a
build nobody planned to release.

`cux version --verbose` adds the channel (`release` or `dev`) and the full commit. Neither
form reports anything about the machine that built it (§6).

## Version policy

cux is **pre-1.0**, and pre-1.0 means the minor number carries breaking changes:

| Bump | Means |
|---|---|
| **patch** `0.4.0 → 0.4.1` | bug fixes, docs, internal changes. No new command, no changed flag, no changed on-disk format. |
| **minor** `0.4.0 → 0.5.0` | new commands or flags, new provider capability — **and any breaking change**, because there is no major number to spend before 1.0. |
| **major** `0.x → 1.0.0` | the CLI surface and the on-disk formats become things this project promises not to break. Not yet. |

**Pre-release identifiers are not used.** There is no `-rc`, no `-beta`, and no prerelease
channel, because nothing needs one yet (§34). `buildinfo.IsRelease` rejects them, so
introducing one is a deliberate change to a guarded predicate rather than a slip.

### Compatibility before 1.0

The rule is asymmetric on purpose:

- **A newer cux opens an older cux's state.** Every store carries a `Version` field and
  refuses what it does not recognise, so this is enforced rather than hoped for.
- **An older cux is not guaranteed to open a newer cux's state.** `state.json`,
  `swap-history.json` and `config.json` are rewritten wholesale, so a field a newer binary
  wrote is erased by an older one's next save. **Downgrading can silently lose state**, which
  is why nothing downgrades automatically (§20).

## Why the fork does not continue upstream's numbering

Upstream `inulute/cux` has published `v0.2.1` through `v0.3.12`. All 23 tags in this
checkout are inherited upstream identities — every one is an ancestor of `main`, and
`v0.2.4`'s commit subject is literally a merge from `inulute/cux`.

**None of them will be pushed.** Pushing one would claim upstream's release history under
this repository's name and bind it to a commit predating all seventeen phases of work. They
stay local and historical.

A first release here therefore starts at a version that collides with nothing upstream has
published. `v0.4.0` is the first such number: it is past `v0.3.12`, it reuses no inherited
tag, and the 74 commits of new capability on `main` since `v0.3.11` — Codex as a
first-class provider, shared project memory, task coordination, review and integration —
are a minor bump under the policy above, not a patch.

Two projects can still both ship a `0.4.0`. That ambiguity is inherent to a fork and is
resolved where it matters: the binary reports its commit, and no two commits are the same.
