# How cux resolves, downloads and installs a release

## The shape

```
tag ──► release workflow ──► artefacts + .sha256 sidecars ──► GitHub Release
                                                                    │
                                          ┌─────────────────────────┘
                                          ▼
                          resolve ──► plan ──► download ──► verify ──► replace
```

Nothing is installed until verification positively succeeds, and the binary being replaced
is untouched until then. A failed, truncated or tampered download leaves a working cux
exactly where it was.

## Two transports, one order

Release resolution tries **anonymous HTTPS first**, and the **`gh` CLI only when the
anonymous attempt cannot see the repository.**

That order is the whole design. On a public repository the anonymous attempt succeeds and
the authenticated path is never reached — so making this repository public later simply
stops requiring a credential, with no release-identity concept to change and no code path
to delete (§26). A test pins it: the authenticated transport is pointed at a binary that
does not exist, so a public-repository resolution that reaches for it fails loudly rather
than silently working.

### cux never holds a GitHub token

The precedent is `internal/remote/gh.go`, and the reason is identical: authentication
already works through `gh`, keyring-backed, with the token never passing through cux.
Adding token management here would add the one thing this project most wants to avoid —
another credential to hold.

`gh auth token` prints a token to stdout. **Nothing in cux calls it**, and that is enforced
by reading string literals out of the syntax tree rather than grepping for the words — a
text search matches the comment explaining the rule, and a guard needing an exemption list
is matching the wrong thing.

### The 404 that means two things

`GET /releases/latest` answers 404 both when a repository has published nothing and when it
is private and invisible. An anonymous client cannot tell those apart. An authenticated one
can:

```
curl  https://api.github.com/repos/yatishgoel/cux/releases   ->  404
gh api repos/yatishgoel/cux/releases                          ->  []
```

So on a 404 the resolver asks about the repository itself. A public repository answers 200
and gets **"the repository has published no releases"** — without a credential, and without
being told to install the GitHub CLI. Only a repository that is invisible anonymously falls
through to `gh`.

## The tag is a security boundary

A release's `tag_name` is remote-authored text that reaches a URL, a filename and the
terminal. It is validated at the point it is parsed — `^v\d+\.\d+\.\d+$`, the project's own
release policy — and anything else is refused.

This is not tidiness. **github.com collapses dot segments in a release download path**,
verified live:

```
GET github.com/yatishgoel/cux/releases/download/v1/../../../../../golang/go  ->  HTTP 200
```

So a release tagged `v0.5.0/../../../../../attacker/mirror/releases/download/v1` resolved
normally — the asset names come from the same JSON, so the presence checks passed — and then
fetched **both the binary and its `.sha256` from the attacker's repository.** Verification
succeeded, because the attacker supplied both halves. **A checksum sidecar proves
self-consistency, never provenance.**

The same validation removes the second problem with the same string: a tag is printed by
`cux upgrade --check`, so an unvalidated one could carry ANSI escapes that erase and rewrite
cux's own output. Asset names with a path separator are dropped, and a browser link that is
not an ordinary `github.com` URL is not printed.

`--version` gets the same treatment before it becomes a URL segment and a `gh api` argument.
`api.github.com` does not currently collapse dot segments the way the download host does, so
that one is hardening rather than a live hole — but it is one gateway change away from being
the same bug, and a test asserts the rejected value never reaches the network at all.

## Comparison fails closed

`IsNewer` returns **false** for anything it cannot parse. It used to fall back to
`strings.Compare`, and every non-numeric tag sorts above every numeric one in ASCII — so a
release tagged `vlatest`, `vnightly` or `vstable` compared as newer than any version
whatsoever and installed over it with no downgrade warning and no explicit request. The
whole downgrade guard rested on a comparison that answered *true* for input it could not
read.

## Failure vocabulary (§33)

Each is a distinct thing a user can act on, and **none of them carries what the remote
wrote**:

| Error | Means |
|---|---|
| `ErrNoRelease` | the repository is reachable and has published nothing |
| `ErrNoSuchRelease` | it publishes releases, but not the one you named |
| `ErrNotFound` | the repository could not be reached at all |
| `ErrNotAuthenticated` | it is private and no usable credential was available |
| `ErrAssetMissing` | the release carries no artefact for this platform |
| `ErrChecksumMissing` | the artefact is there and its `.sha256` is not |
| `ErrRateLimit` / `ErrNetwork` | GitHub said wait / could not be reached |
| `ErrUnsupportedPlatform` | cux publishes nothing for this GOOS/GOARCH |
| `ErrRefused` | the plan would move the installed version somewhere you did not ask |
| `ErrPermission` | the credential works but cannot see that repository |
| `ErrUnusableRelease` | the release exists but its tag is not a shape cux publishes |

Rate limiting is **counted, not substring-matched** — `X-RateLimit-Remaining` is parsed as an
integer. A `strings.Contains(…, "0")` test matches `40`, `10` and `1000`, which turned every
ordinary 403 into a rate-limit error; and because a rate limit used to be excluded from the
authenticated fallback, cux would report *"wait and try again"* on a shared IP and never try
the credential that would have worked. Being throttled anonymously is precisely when the
credential helps: 60 requests/hour per IP versus 5000/hour per account.

#101 is the precedent for the last rule and §33 restates it. `gh` writes GitHub's own JSON
error body to stderr, so stderr is captured for classification and returned to nobody.

## Direction: cux does not go backwards on its own

`cux upgrade` resolves a **plan** before it does anything, and prints it:

```
Installed: 0.3.12
Release:   0.4.0 (v0.4.0)
Action:    upgrade 0.3.12 -> 0.4.0
```

`cux upgrade --check` stops there. Three directions:

- **upgrade** — the release is newer. Proceeds.
- **already current** — refused, not reinstalled.
- **downgrade** — **refused**, with the explicit command that would do it anyway.

This is not a hypothetical guard. GitHub's "latest" is the most recently *published*
release, not the highest version, so re-publishing an old release makes it latest. Before
Phase 17 the self-updater resolved that endpoint and installed whatever it found **without
ever comparing versions** — `Result.HasUpdate` and `IsNewer` sat directly above it, uncalled
— so one re-publish would have downgraded every user who typed `cux upgrade`.

Downgrading is worse than staying put: cux state is written wholesale, so a field only a
newer cux understands is erased by an older one's next save. Hence `cux upgrade --version
X.Y.Z`, which warns and then does it — and the permission to move backwards comes from **how
the plan was built**, not from an argument a caller can pass by mistake. The field is
unexported and only the explicit resolver sets it.

## Staging is private, and the verified bytes are the installed bytes

The download is staged in a `0700` directory created **beside the target**, so the final
rename is same-filesystem and therefore atomic.

Private, because verification and installation are two separate path lookups — hash the
path, then rename the path. On an install whose bin directory is group- or world-writable
and not sticky (a hand-made `/usr/local/bin`, a shared `/opt/*/bin`), another local account
could replace the staged file in between, and the installed bytes would not be the verified
bytes. A private staging directory closes that window, and takes the debris problem with it:
one `RemoveAll` cleans up everything.

Every download is bounded by the size the caller expects — megabytes for a binary, 4 KiB for
a sidecar. One timeout and one size cannot be right for both.

## What an upgrade must not touch (§43)

An upgrade replaces one file. It must not modify Claude credentials, Codex auth, the active
account, project memory or task ownership — and the guarantee is structural rather than
behavioural: `internal/updater` is **forbidden by an architecture guard from importing** any
of `creds`, `codexstore`, `codexruntime`, `store`, `switcher`, `memory`, `task`,
`ownership`, `wrapper`, `monitor`, `providers` or `remote`. It cannot touch them because it
cannot name them.

Installing and upgrading also never invoke Claude or Codex (§42) — same guard, same reason.

## Installing: `scripts/install.sh`

The same rules, in shell, because the installer is the path a fresh user takes and must
not be the weaker one.

```sh
# public repository
curl -fsSL https://raw.githubusercontent.com/yatishgoel/cux/main/scripts/install.sh | sh

# private repository — the script itself is not anonymously fetchable
gh api repos/yatishgoel/cux/contents/scripts/install.sh   -H 'Accept: application/vnd.github.raw' | sh
```

**The pipeline's exit status is the shell's, not `gh`'s.** If `gh` fails, `sh` reads empty
input and exits 0 — so in a Dockerfile or CI step, check for the binary afterwards rather
than trusting the exit code:

```sh
gh api … | sh && command -v cux
```

Environment variables go **after** the pipe, because a prefix binds to `gh`, not to `sh`:

```sh
gh api … | CUX_VERSION=0.4.0 sh
```

| Variable | Default | Meaning |
|---|---|---|
| `CUX_REPO` | `yatishgoel/cux` | repository to install from |
| `CUX_VERSION` | latest release | install this version exactly; the only way to move backwards |
| `CUX_INSTALL_DIR` | `~/.local/bin` | where the binary goes. Must be writable; cux does not use `sudo` |
| `CUX_NO_BANNER` | unset | suppress the ASCII banner |

What it will not do: install anything it could not verify · replace a working cux with a
download that failed · move you backwards without `CUX_VERSION` · edit a shell rc file (it
prints the `PATH` line for you to add) · require `sudo`.

Checksums are computed with whichever of `sha256sum`, `shasum` or `openssl` exists. Stock
macOS has no `sha256sum` and some Linux images have no `shasum`; requiring either alone
leaves the gate unavailable on half the platforms cux publishes for, and **a gate that
cannot run is a gate that gets skipped.**

### The artefact has to answer

After verification, the installer runs the downloaded binary and requires it to report the
version of the release it came from. An artefact that cannot answer is refused.

This is deliberately not "check it if it answers". The guard used to read
`[ -n "$got_version" ] && [ "$got_version" != "$want" ]`, which fired only for artefacts
that ran — so a zero-byte file, an HTML error page, or a binary for the wrong architecture
all installed cleanly, printed a blank `Installed:` line and exited 0, **each with a
perfectly valid checksum**. An artefact that is not cux is precisely the one that will not
answer `cux version`.

It matters more than it looks: the release workflow executes only one of the five artefacts
it publishes (the native leg), so for the other four this is the last check there is.

### Four causes, four messages

Failing to resolve a release used to produce one message that named the wrong fix for three
of them. They are now separate, because the fixes are:

| Cause | What you do |
|---|---|
| reachable, no releases published | nothing to install yet |
| private, `gh` not installed | install the GitHub CLI |
| `gh` installed, not logged in | `gh auth login` |
| logged in as an account without access | **`gh auth switch --user <account>`** |

That last row is not hypothetical. During Phase 17 the active `gh` account changed to one
without access to this repository, and every remote operation began reporting "not found" —
a message whose obvious fix, logging in again, would not have helped.

## Known limitation while the repository is private

`gh` must be installed and authenticated, and the account must be able to see
`yatishgoel/cux`. There is no way around that: the release assets are private, and the
alternative is cux holding a GitHub token, which it will not do.

If `gh` is absent the error says so, and says the other way out is making the repository
public — rather than reporting a 404 and sending the user to look at their network.
