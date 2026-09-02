# Installation

## One supported path

`yatishgoel/cux` is a **private** repository, so its release assets are not anonymously
downloadable and neither is the installer script. Installing therefore uses your own GitHub
credential, through the GitHub CLI:

```sh
gh api repos/yatishgoel/cux/contents/scripts/install.sh \
  -H 'Accept: application/vnd.github.raw' | sh
```

Then confirm and set up:

```sh
cux version
cux setup
```

You need [`gh`](https://cli.github.com) installed, `gh auth login` done, and an account with
read access to the repository. If you have several GitHub accounts, the installer will tell
you when the active one is the wrong one, and what to run.

> **The pipeline's exit status is the shell's, not `gh`'s.** If `gh` fails, `sh` reads empty
> input and exits 0. In a Dockerfile or CI step, check for the binary rather than the exit
> code:
>
> ```sh
> gh api … | sh && command -v cux
> ```

### If the repository is ever made public

The same script works without a credential, and nothing about cux changes:

```sh
curl -fsSL https://raw.githubusercontent.com/yatishgoel/cux/main/scripts/install.sh | sh
```

The installer and `cux upgrade` both try anonymous access first and only reach for `gh` when
the repository is not anonymously visible — so going public simply stops requiring the
credential.

## What the installer does

1. Detects your OS and architecture.
2. Resolves the release to install (latest, or `CUX_VERSION`).
3. Downloads the binary **and its `.sha256`** into a private staging directory inside the
   install directory.
4. **Verifies the SHA-256.** A mismatch, a malformed sidecar, or a missing one all stop the
   install.
5. Runs the downloaded binary and **requires it to report the version of the release it came
   from.** An artefact that cannot answer is refused.
6. Moves it into place atomically, and prints what it installed.

It never installs anything it could not verify, never replaces a working cux with a download
that failed, never moves you backwards without being asked, never edits a shell rc file, and
never uses `sudo`.

### Options

Environment variables go **after** the pipe — a prefix binds to `gh`, not to `sh`:

```sh
gh api … | CUX_VERSION=0.4.0 sh
```

| Variable | Default | Meaning |
|---|---|---|
| `CUX_REPO` | `yatishgoel/cux` | repository to install from |
| `CUX_VERSION` | latest release | install this version exactly; the only way to move backwards |
| `CUX_INSTALL_DIR` | `~/.local/bin` | where the binary goes; must be writable |
| `CUX_NO_BANNER` | unset | suppress the banner |

## Platform support

Honest about what has been **run**, not about what compiles:

| Platform | State |
|---|---|
| `darwin/arm64` | **Supported.** Developed on; full test suite. |
| `linux/amd64` | **Supported.** Full test suite on every CI run. |
| `darwin/amd64` | **Built, not run.** Cross-compiled in CI; no test has ever executed on it. |
| `linux/arm64` | **Built, not run.** Same. |
| `windows/amd64` | **Experimental.** Cross-compiled only, never executed, and there is a known open defect ([#16](https://github.com/yatishgoel/cux/issues/16)) in the Windows wrapper loop. |

A cross-build proves the code compiles for a target. It proves nothing about how it behaves
there, so the table says so rather than listing five platforms as equals.

## Upgrading

```sh
cux upgrade --check   # what would happen
cux upgrade           # do it
```

`--check` prints the plan and changes nothing:

```
Installed: 0.4.0
Release:   0.5.0 (v0.5.0)
Action:    upgrade 0.4.0 -> 0.5.0
```

cux will not move backwards on its own. If the newest release is older than what you have,
it says so and stops; `cux upgrade --version X.Y.Z` does it anyway, with a warning, because
cux state is written wholesale and an older binary erases fields it does not understand on
its next save.

An upgrade replaces one file. It does not touch your Claude credentials, your Codex auth,
the active account, project memory or task ownership — and that is structural: the updater
is forbidden by an architecture test from importing any of them.

## Uninstalling

Remove the binary:

```sh
rm ~/.local/bin/cux        # or wherever CUX_INSTALL_DIR put it
```

Optionally remove the hooks cux installed into Claude Code:

```sh
cux uninstall-hooks        # run this BEFORE deleting the binary
```

**Your data is separate and is not deleted with the binary.** cux keeps its state under
`~/.local/share/cux` (Linux) or the equivalent on macOS, and your Claude and Codex logins
live in their own tools' directories. Nothing in the uninstall path touches them. If you
want that data gone, delete it deliberately — and be aware it includes the account backups
cux made, which are the only copy of some credentials.

## npm

**The npm package is not published, and installing from npm does not work.**

`npm/package.json` declares `@yatishgoel/cux`, which is unpublished, and its postinstall
downloads a GitHub release asset — which is not anonymously reachable while this repository
is private. Publishing it would put a knowingly broken installer on a public registry.

The package's checksum gate is real, tested, and kept working, so the path can be revived if
the repository is ever made public. Until then it is deferred; use the installer above.

## Verifying a download by hand

Every artefact ships a `.sha256` sidecar, and each release also carries a `SHA256SUMS`
manifest assembled from those same sidecars:

```sh
gh release download v0.4.0 --repo yatishgoel/cux \
  --pattern 'cux-darwin-arm64*' --dir .
shasum -a 256 -c cux-darwin-arm64.sha256
```

`cux version --verbose` reports the commit the binary was built from, and the release
workflow refuses to publish an artefact whose reported version or commit disagrees with the
tag.

## Troubleshooting

- **`cux: command not found`** — `~/.local/bin` is probably not on your `PATH`. The
  installer prints the line to add; re-running it will print it again.
- **`the GitHub account '…' cannot see yatishgoel/cux`** — you are logged in as the wrong
  account. `gh auth switch --user <account>`.
- **`the repository has published no releases yet`** — exactly that; there is nothing to
  install.
- **`GitHub is rate-limiting anonymous requests`** — anonymous access is 60/hour per IP.
  Install `gh` and `gh auth login` to use your own quota.

Per-platform notes: [Windows](./windows.md) · [macOS](./macos.md) · [Linux](./linux.md).
