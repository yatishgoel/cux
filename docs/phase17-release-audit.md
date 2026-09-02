# Phase 17 audit — release, distribution, installation, upgrade

Audited against `6febfb00ab07bb6e5175804a94372e4f3c0b3065` (Phase 16 merge), 2026-09-02.

Every external path below was **fetched**, not inferred. Every code claim cites a file and line.

## The one-line summary

cux merges its own pull requests and cannot be installed. Worse than #86 recorded:
**the version every cux binary reports belongs to somebody else's published release.**

---

## 1. Distribution state — measured

| Fact | Value | How established |
|---|---|---|
| Repository visibility | **PRIVATE** | `gh repo view --json visibility` |
| GitHub releases | **0** | `gh release list` → empty |
| Remote tags | **0** | `git ls-remote --tags origin` → empty |
| Local tags | **23** (`v0.2.1`…`v0.3.11`) | `git tag` |
| npm `@yatishgoel/cux` | **unpublished** | registry 404 |
| Commits on `main` after `v0.3.11` | **74** | `git rev-list --count v0.3.11..main` |

Every documented entry point, fetched unauthenticated:

```
https://api.github.com/repos/yatishgoel/cux                              404
https://api.github.com/repos/yatishgoel/cux/releases/latest              404
https://registry.npmjs.org/@yatishgoel/cux                               404
https://raw.githubusercontent.com/yatishgoel/cux/main/scripts/install.sh 404
https://github.com/yatishgoel/cux/releases/latest                        404
```

The fourth line is the one #86 called out and it is worse than a broken install:
**the shell installer cannot fetch its own script.** `docs/installation.md` Option 2 and
`README.md` Option 2 both instruct `curl -fsSL …/install.sh | sh`, which is a 404 piped
into a shell.

## 2. The version identity defect

`cmd/cux/main.go:57`

```go
var version = "0.3.11"
```

`v0.3.11` is not an unclaimed string. It is a **live, published release of the upstream
project this one is derived from**:

```
$ gh release list --repo inulute/cux
v0.3.12  Latest   2026-08-31
v0.3.11           2026-08-21   ← 10 assets, downloadable right now
```

Upstream's `v0.3.11` ships the same five artefact names this repo's workflow produces,
each with a `.sha256` sidecar. So today:

- every locally built cux claims to be a **real binary that exists and is not it**;
- `npm/package.json` declares the same version, and `npm/install.js:88` builds its download
  URL as `releases/download/v${version}` — the npm package points at a version identity
  owned by another repository;
- publishing `yatishgoel/cux v0.3.11` would put **two different binaries behind one version
  string**, one of them already public.

Three further version defects in the same eight lines:

- `cmd/cux/main.go:55` — the doc comment says *"The fallback `0.2.6` is the
  development/unreleased default"*. The code says `0.3.11`. **The comment and the code
  disagree about what the dev default is** (§4's "no hidden mismatches", inside one hunk).
- **No commit is recorded in the binary.** `cmdVersion` (`main.go:987`) prints `cux <version>`
  and nothing else. Nothing binds a running binary to a source commit — §11's
  source→artefact relationship is not inspectable even in principle.
- **A dev build is indistinguishable from a release build.** §5 wants an honest dev
  identity; there is no mechanism for one.

## 3. The 23 local tags (§48)

All 23 are ancestors of `main`. All 23 are **upstream release identities** inherited with
the fork's history — `v0.2.4`'s commit subject is literally
`Merge branch 'main' of https://github.com/inulute/cux`. Upstream has published every one
of them and is now at `v0.3.12`.

**Classification: historical — unsafe to publish.** Pushing them would claim upstream's
release history under this repository's name and bind each tag to a commit that predates
all seventeen phases. Default stands: **leave unpushed.**

Consequence for §49: the fork cannot continue upstream's version line. `v0.3.12` is taken
by upstream; `v0.3.11` and below are taken and published. A first release here needs a
version identity that collides with nothing.

## 4. Installer — `scripts/install.sh`

| § | Property | State |
|---|---|---|
| 10 | Checksum verified before install | **NO** — downloads and `mv`s, no `.sha256` fetch at all |
| 17 | Download to temp, verify, then install | temp yes, verify **no** |
| 17 | Working install survives a failed download | **NO** — see below |
| 25 | Authenticated download for a private repo | **NO** — plain `curl`, structurally cannot work |
| 19 | Detects an existing install | **NO** — overwrites unconditionally |
| 20 | Refuses an automatic downgrade | **NO** — no version comparison exists |
| 17 | Prints the installed version | **NO** |

The checksum gap is the important one: the Go updater (`selfupdate.go:214`) and the npm
postinstall (`install.js:207`) both fail closed on an unverifiable download, and each has
a comment explaining that replacing your own executable makes a tampered artefact arbitrary
code execution. **The shell installer — the path the README recommends second — has no gate
at all.**

`install.sh:104` `tmp=$(mktemp)` allocates in the system temp directory, then `mv "$tmp"
"$target"` moves it into `~/.local/bin`. Across filesystems `mv` degrades to copy-then-unlink,
so the replacement **is not atomic**: an interrupted install can leave a truncated `cux`
where a working one was.

## 5. Updater — `internal/updater`

Strong where it was audited before, with three real gaps:

- **`SelfUpdate` can silently downgrade.** `selfupdate.go:63` resolves `/releases/latest`
  and installs it unconditionally. `Result.HasUpdate()` exists (`updater.go:47`) and
  `IsNewer` is right beside it — **`SelfUpdate` calls neither**. GitHub's "latest" is the
  most recently *published* release, not the highest version, so a re-published older
  release downgrades every user who types `cux upgrade`. Violates §20 and §31.
- **`downloadTo` is unbounded.** `selfupdate.go:159` uses bare `http.Get`. The *sidecar*
  fetch has a dedicated bounded client with a comment explaining why (`sumClient`,
  `selfupdate.go:180`) — the multi-megabyte binary fetch, which is the one that can hang,
  has no timeout at all.
- **No authentication.** `api.github.com` and `github.com/…/releases/download` are hit
  anonymously, so against a private repository every path 404s (§25).

Correct and worth preserving: `verifyChecksum` fails closed on missing/unreachable/empty/
malformed/mismatched (`selfupdate.go:214`); verification precedes `chmod` and
`replaceBinary`; the temp file is created adjacent to the target for a same-filesystem
rename; the Windows rename dance rolls back. `fetchLatest`'s 404 branch already names
`CUX_RELEASE_REPO` instead of reporting a network fault.

## 6. Release workflow — `.github/workflows/release.yml`

- **Publishes without running anything.** The job builds five binaries and uploads them.
  There is no `go test`, no `go vet`, no `gofmt`. A tag push publishes whatever compiles.
  §35 requires validation to be green *before* a release candidate.
- **`permissions: contents: write` is declared at workflow top level**, so the five-way
  build matrix carries write on the repository as well as the release job that needs it.
  §36 wants only what is needed.
- **Nothing records the source SHA.** The tag is checked out and the version is derived from
  `GITHUB_REF_NAME`, but no artefact or release field states which commit produced the bytes,
  so §11's source→artefact relationship cannot be inspected after the fact.
- **`generate_release_notes: true`** produces GitHub's automatic notes — §15 wants bounded,
  factual, user-visible notes for a first release.

Correct and worth preserving: `-trimpath`, `CGO_ENABLED=0`, the ldflags version stamp, and
the load-bearing comment forbidding `shasum --tag` because both verifiers read field 0.

## 7. npm (§27)

`npm/package.json` declares `@yatishgoel/cux@0.3.11`, unpublished. The package's only job is
to download a GitHub release asset (`install.js`) and exec it (`bin/cux.js`) — it provides no
JS API and nothing needs `npx`.

Against a **private** repository the postinstall's `fetch` of
`https://github.com/yatishgoel/cux/releases/download/v…` gets 404 and, by design, deletes the
binary and exits 1. Publishing the package would therefore ship a **knowingly broken
installer** to a public registry. Recommendation: **defer publication**, bind the version
structurally so it cannot drift, and stop documenting npm as the recommended path.

## 8. Distribution model (§2, §3)

The repository is private and Phase 17 must not change that (§3). Given the measurements
above, exactly one honest v1 path exists:

**GitHub Releases on a private repository, fetched with the user's own GitHub credential.**

cux already has the precedent: `internal/remote/gh.go` runs the `gh` CLI specifically so that
"authentication already works through it — keyring-backed, with the token never passing
through cux". The release resolver should reuse that stance rather than learn to hold a
GitHub token (§25).

§26 constrains the shape: the resolver must be written so that a later public repository
simply *stops needing* the credential — authentication is a transport detail, not a
release-identity concept.

---

## Defect register

| # | § | Where | Defect |
|---|---|---|---|
| D01 | 5 | `cmd/cux/main.go:57` | dev builds report `0.3.11`, an upstream release that exists |
| D02 | 4 | `cmd/cux/main.go:55` | doc comment says the dev default is `0.2.6`; code says `0.3.11` |
| D03 | 6,11 | `cmd/cux/main.go:987` | no commit in the binary; source→artefact not inspectable |
| D04 | 4 | `npm/package.json` | version `0.3.11` is upstream's identity and is the download URL base |
| D05 | 48 | 23 local tags | upstream identities, unsafe to publish |
| D06 | 10,17 | `scripts/install.sh` | no checksum verification whatsoever |
| D07 | 25 | `scripts/install.sh` | unauthenticated; cannot work against a private repo |
| D08 | 17 | `scripts/install.sh:104` | cross-filesystem `mv`; replacement is not atomic |
| D09 | 19,20 | `scripts/install.sh` | no existing-install detection; silent overwrite and downgrade |
| D10 | 17 | `scripts/install.sh` | never prints the installed version |
| D11 | 20,31 | `internal/updater/selfupdate.go:63` | `SelfUpdate` never compares versions — can downgrade |
| D12 | 23 | `internal/updater/selfupdate.go:159` | binary download has no timeout |
| D13 | 25 | `internal/updater` | unauthenticated; cannot work against a private repo |
| D14 | 35 | `release.yml` | publishes with no test/vet/gofmt gate |
| D15 | 36 | `release.yml` | `contents: write` granted to the build matrix, not just the release job |
| D16 | 11 | `release.yml` | source SHA is never recorded in the release |
| D17 | 38 | `README.md`, `docs/installation.md` | three install options documented, all three 404 |
| D18 | 27 | `npm/` | documented as "recommended"; unpublished, and unpublishable while private |

`#19` remains **UNRUN**.
