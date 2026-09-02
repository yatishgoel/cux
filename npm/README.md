# @yatishgoel/cux

Multi-account switcher for Claude Code with hook-driven auto-resume.

This package is a thin npm wrapper. On install it downloads the right
prebuilt `cux` binary for your platform (Linux x64/arm64, macOS
x64/arm64, Windows x64) from the
[GitHub release matching its version](https://github.com/yatishgoel/cux/releases)
and exposes it as the `cux` command on your `PATH`.

> **This package is not published.** `@yatishgoel/cux` does not exist on the npm
> registry, and its postinstall downloads a GitHub release asset that anonymous
> callers cannot reach while `yatishgoel/cux` is private. Publishing it would put
> a knowingly broken installer on a public registry.
>
> Install cux the supported way instead:
>
> ```sh
> gh api repos/yatishgoel/cux/contents/scripts/install.sh \
>   -H 'Accept: application/vnd.github.raw' | sh
> ```
>
> The rest of this file describes how the package would work if it were
> published. Its checksum gate is real and tested, and is kept working so the
> path can be revived if this repository ever becomes public.

```bash
npm install -g @yatishgoel/cux
cux setup
cux add        # or /cux:add inside Claude while logged in
```

For full documentation (auto-swap on rate-limit, threshold-based
swaps, strategies, history, configuration), see the main repository:

- **Docs:** https://github.com/yatishgoel/cux/tree/main/docs
- **Website:** https://github.com/yatishgoel/cux
- **README:** https://github.com/yatishgoel/cux#readme
- **Releases:** https://github.com/yatishgoel/cux/releases
- **Issues:** https://github.com/yatishgoel/cux/issues

## What it does

- `/switch` from inside a Claude session to swap accounts and resume
  the same conversation.
- `/cux:switch`, `/cux:add`, `/cux:list`, `/cux:support`, `/cux:config`, and related commands for in-session
  account management.
- `cux support` and `/cux:support` show the support URL.
- Automatic swap when an account hits a rate limit, with auto-resume.
- Threshold-based pre-emptive swap before a window caps.
- One Go binary, no Python, no Bash version requirement, no `jq`.

## How the npm wrapper works

`postinstall` runs `install.js`, which:

1. Reads `process.platform` and `process.arch` to pick the right
   release artefact name (e.g. `cux-darwin-arm64`).
2. Downloads the binary from
   `https://github.com/yatishgoel/cux/releases/download/v<version>/<asset>`.
3. Verifies the sidecar `<asset>.sha256` if present.
4. `chmod +x` on POSIX, then exposes it as the `cux` command via `bin`.

*(Reminder: this package **is not published** and its postinstall cannot reach a
release asset while the repository is private, so this does not work today.)*

Override the source repo with `CUX_RELEASE_REPO=<owner>/<repo>` if you
maintain a fork. To skip the network entirely, install with
`npm install -g @yatishgoel/cux --ignore-scripts` and drop the binary at
`node_modules/@yatishgoel/cux/bin/cux` (or `cux.exe` on Windows) yourself.

## Troubleshooting

*(Reminder: this package **is not published**, so none of the commands below
work today. They describe how the package would behave if it were.)*

**`cux` not recognized after install (Windows)**

npm's global bin directory is likely missing from `Path`. Find it:

```cmd
npm prefix -g
```

Then add the output (e.g. `C:\Users\Admin\AppData\Roaming\npm`) to your `Path` via System Properties → Environment Variables → User variables → Path → New.

Open a new terminal window after saving. Full instructions: https://github.com/yatishgoel/cux/tree/main/docs

**Postinstall failed to download the binary**

```bash
npm install -g @yatishgoel/cux --force
```

If you are behind a corporate proxy, set `HTTPS_PROXY` first. Or download the binary directly from the [releases page](https://github.com/yatishgoel/cux/releases/latest) and drop it at the path shown in the error.

**`cux` not found inside Claude Code hooks (macOS / Linux with nvm)**

Hooks run in non-interactive shells. Add your PATH setup to `~/.zprofile` (macOS) or `~/.profile` (Linux), not just `~/.zshrc` / `~/.bashrc`.

More: https://github.com/yatishgoel/cux/tree/main/docs

---

## License

GPL-3.0-only — see https://github.com/yatishgoel/cux/blob/main/LICENSE.

---

Derived from the [cux](https://github.com/inulute/cux) project by
inulute, licensed under GPL-3.0-only.
