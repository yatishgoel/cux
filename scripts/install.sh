#!/usr/bin/env sh
# cux installer.
#
# Resolves a release, downloads the binary for this platform, VERIFIES ITS
# SHA-256, and installs it atomically at ~/.local/bin/cux.
#
# Public repository:
#     curl -fsSL https://raw.githubusercontent.com/yatishgoel/cux/main/scripts/install.sh | sh
#
# Private repository (which is what yatishgoel/cux is today) — the script
# itself is not anonymously fetchable, so it comes through gh as well:
#     gh api repos/yatishgoel/cux/contents/scripts/install.sh \
#       -H 'Accept: application/vnd.github.raw' | sh
#
# The script writes only inside $HOME, needs no sudo, and never edits a
# shell rc file. It prints the PATH line to add rather than adding it.
#
# What it will not do:
#   - install anything it could not verify
#   - replace a working cux with a download that failed
#   - move you backwards a version without being asked explicitly
#
# Before Phase 17 this script fetched a binary and `mv`d it into place
# with no checksum step at all, while the Go updater and the npm
# postinstall both failed closed — each carrying a comment explaining
# that replacing your own executable makes a tampered artefact arbitrary
# code execution.

set -eu

REPO="${CUX_REPO:-yatishgoel/cux}"
INSTALL_DIR="${CUX_INSTALL_DIR:-$HOME/.local/bin}"
BIN_NAME="cux"
WANT_VERSION="${CUX_VERSION:-}"

die() { echo "cux-install: $*" >&2; exit 1; }

# path_hint says how to reach the binary if the install directory is not on
# PATH. It is a function because the commonest reason to re-run an installer
# is `cux: command not found`, and the "already installed" path exits before
# the end of the script -- so that user used to get nothing actionable.
path_hint() {
    case ":$PATH:" in
        *":$INSTALL_DIR:"*) return 0 ;;
    esac
    echo
    echo "cux-install: ${INSTALL_DIR} is not on your PATH. Add this to your shell rc:"
    echo "    export PATH=\"$INSTALL_DIR:\$PATH\""
}

# --- banner ---------------------------------------------------------------
# Kept in lockstep with internal/branding/branding.go. Suppressed by
# CUX_NO_BANNER=1 so scripted installers can stay quiet.
print_banner() {
    [ -n "${CUX_NO_BANNER:-}" ] && return 0
    cat <<'EOF'

  ██████╗ ██╗   ██╗ ██╗  ██╗
 ██╔════╝ ██║   ██║ ╚██╗██╔╝
 ██║      ██║   ██║  ╚███╔╝
 ██║      ██║   ██║  ██╔██╗
 ╚██████╗ ╚██████╔╝ ██╔╝ ██╗
  ╚═════╝  ╚═════╝  ╚═╝  ╚═╝

 CUX: Run multiple Claude Code Pro/Max accounts as one

EOF
}
print_banner

# --- detect platform ------------------------------------------------------

uname_s=$(uname -s)
uname_m=$(uname -m)

case "$uname_s" in
    Linux)  os="linux" ;;
    Darwin) os="darwin" ;;
    MINGW*|MSYS*|CYGWIN*) os="windows" ;;
    *) die "unsupported OS $uname_s" ;;
esac

case "$uname_m" in
    x86_64|amd64) arch="amd64" ;;
    arm64|aarch64) arch="arm64" ;;
    *) die "unsupported architecture $uname_m" ;;
esac

# Windows is published for amd64 only.
if [ "$os" = "windows" ] && [ "$arch" = "arm64" ]; then
    echo "cux-install: no Windows arm64 build; using amd64" >&2
    arch="amd64"
fi

asset="cux-${os}-${arch}"
[ "$os" = "windows" ] && asset="${asset}.exe"

# --- pick a checksum tool -------------------------------------------------
#
# Stock macOS has shasum and openssl but no sha256sum, and stock Linux has
# sha256sum but not always shasum. Requiring either one alone means the
# verification gate is unavailable on half the platforms cux publishes for
# -- and a gate that cannot run is a gate that gets skipped.

sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    elif command -v openssl >/dev/null 2>&1; then
        openssl dgst -sha256 "$1" | awk '{print $NF}'
    else
        die "no SHA-256 tool found (need sha256sum, shasum or openssl). \
Refusing to install without verifying the download."
    fi
}

# --- transport ------------------------------------------------------------
#
# Anonymous first, gh only if the repository is not anonymously visible --
# the same order, and the same reason, as internal/updater: when the
# repository is public the credential path is never reached, so making it
# public simply stops requiring gh.

have_gh() { command -v gh >/dev/null 2>&1; }

# anon_ok distinguishes "visible without a credential" from everything else.
# The status code matters: a 403 with no remaining quota is an anonymous rate
# limit (60/hour per IP -- ordinary on office NAT, a university network or
# shared CI), and reporting that as "the repository is private" sends the
# user to fix the wrong thing.
anon_status=$(curl -sSL -o /dev/null -w '%{http_code}' \
    "https://api.github.com/repos/${REPO}" 2>/dev/null || echo "000")
anon_ok=0
anon_throttled=0
case "$anon_status" in
    200) anon_ok=1 ;;
    403|429) anon_throttled=1 ;;
esac

if [ "$anon_ok" = "0" ] && ! have_gh; then
    if [ "$anon_throttled" = "1" ]; then
        die "GitHub is rate-limiting anonymous requests from this network.
Install the GitHub CLI (https://cli.github.com) and run \`gh auth login\` to use
your own, much larger, quota -- or wait and try again."
    fi
    die "${REPO} is not publicly visible and the GitHub CLI is not installed.
Install gh (https://cli.github.com), run \`gh auth login\`, and try again."
fi

# resolve_tag prints the tag to install.
resolve_tag() {
    if [ -n "$WANT_VERSION" ]; then
        printf 'v%s\n' "${WANT_VERSION#v}"
        return 0
    fi
    # (validated below, together with a tag that came from the network)
    if [ "$anon_ok" = "1" ]; then
        curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null \
          | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1
        return 0
    fi
    gh api "repos/${REPO}/releases?per_page=100" \
        --jq 'map(select(.draft==false and .prerelease==false))[0].tag_name' 2>/dev/null
}

tag=$(resolve_tag || true)
# gh's --jq prints the literal string "null" for an empty release list, which
# is non-empty and would sail past the check below into
# "could not download ... from null".
[ "$tag" = "null" ] && tag=""

if [ -z "$tag" ]; then
    # One message for four different causes told three of them the wrong
    # fix. Separate them, because the fixes are completely different.
    if [ "$anon_ok" = "1" ]; then
        die "${REPO} is reachable but has published no releases yet.
There is nothing to install."
    fi
    if ! have_gh; then
        die "could not reach ${REPO}, and the GitHub CLI is not installed.
If the repository is private, install gh (https://cli.github.com) and run
\`gh auth login\`. If it is public, this is probably a network problem or an
anonymous rate limit."
    fi
    who=$(gh api user --jq .login 2>/dev/null || true)
    if [ -z "$who" ]; then
        die "the GitHub CLI is installed but not logged in.
Run \`gh auth login\`."
    fi
    if ! gh api "repos/${REPO}" >/dev/null 2>&1; then
        die "the GitHub account '${who}' cannot see ${REPO}.
If you have another account with access, run:
    gh auth switch --user <account>
Otherwise ask for access, or check CUX_REPO for a typo."
    fi
    die "${REPO} is reachable as '${who}' but has published no releases yet.
There is nothing to install."
fi

# A tag becomes a URL path segment. github.com collapses dot segments in a
# release download path, so an unvalidated tag can redirect the download --
# binary AND checksum -- to a completely different repository, where
# verification then passes because the same place supplied both halves. A
# checksum proves self-consistency, never provenance.
#
# internal/updater applies exactly this pattern; the shell installer is the
# documented primary path and must not be the weaker one.
case "$tag" in
    v[0-9]*.[0-9]*.[0-9]*)
        case "$tag" in
            *[!v0-9.]*|*..*|*/*)
                die "the release tag is not a plain vMAJOR.MINOR.PATCH; refusing to use it." ;;
        esac
        ;;
    *)
        die "the release tag is not a plain vMAJOR.MINOR.PATCH; refusing to use it." ;;
esac

# release_exists <tag> -- true when the repository publishes that release.
release_exists() {
    if [ "$anon_ok" = "1" ]; then
        curl -fsSL -o /dev/null \
            "https://api.github.com/repos/${REPO}/releases/tags/$1" 2>/dev/null && return 0
        return 1
    fi
    have_gh || return 1
    gh api "repos/${REPO}/releases/tags/$1" >/dev/null 2>&1
}

# fetch <asset> <destination>
fetch() {
    if [ "$anon_ok" = "1" ]; then
        curl -fsSL -o "$2" \
            "https://github.com/${REPO}/releases/download/${tag}/$1" 2>/dev/null && return 0
    fi
    have_gh || return 1
    gh release download "$tag" --repo "$REPO" --pattern "$1" --dir "$(dirname "$2")" \
        --clobber >/dev/null 2>&1 || return 1
    [ -f "$(dirname "$2")/$1" ] || return 1
    [ "$(dirname "$2")/$1" = "$2" ] || mv "$(dirname "$2")/$1" "$2"
}

# --- existing install -----------------------------------------------------

target="${INSTALL_DIR}/${BIN_NAME}"
[ "$os" = "windows" ] && target="${target}.exe"

version_of_tag="${tag#v}"
installed=""
if [ -e "$target" ]; then
    if [ -x "$target" ]; then
        installed=$("$target" version 2>/dev/null | awk '{print $2}' || true)
    fi
    if [ -z "$installed" ]; then
        # Something is already at the target and it cannot say what it is.
        # Reporting that is the point: silently skipping the guards below is
        # how one bad install compounds into several, because the
        # same-version check AND the downgrade refusal would both be
        # disabled without anyone being told.
        echo "cux-install: ${target} exists but cannot report a version; it will be replaced" >&2
    else
        if [ "$installed" = "$version_of_tag" ]; then
            echo "cux-install: ${version_of_tag} is already installed at ${target}"
            path_hint
            exit 0
        fi
        # Refuse to move backwards unless the version was named explicitly.
        # An installer that silently downgrades is worse than one that does
        # nothing: cux state is written wholesale, so a field only a newer
        # cux understands is erased by an older one's next save.
        newest=$(printf '%s\n%s\n' "$installed" "$version_of_tag" \
            | sort -t. -k1,1n -k2,2n -k3,3n | tail -n1)
        if [ "$newest" = "$installed" ] && [ -z "$WANT_VERSION" ]; then
            die "the latest release (${version_of_tag}) is older than the installed
version (${installed}). Re-run as:
    ... | CUX_VERSION=${version_of_tag} sh
if that is really what you want."
        fi
        echo "cux-install: replacing ${installed} with ${version_of_tag}"
    fi
fi

# --- download, verify, install -------------------------------------------
#
# The staging directory is created INSIDE the install directory so the
# final move is same-filesystem and therefore atomic. mktemp in /tmp and
# `mv` across filesystems degrades to copy-then-unlink, which can leave a
# truncated binary where a working one was.

mkdir -p "$INSTALL_DIR" 2>/dev/null || die "could not create ${INSTALL_DIR}."
[ -w "$INSTALL_DIR" ] || die "${INSTALL_DIR} is not writable.
Choose somewhere in your own home directory:
    ... | CUX_INSTALL_DIR=\$HOME/.local/bin sh
cux does not install with sudo by default."

# Reap staging directories left by a previous run that was killed outright.
# The trap below covers every ordinary exit, but SIGKILL leaves the staged,
# unverified download sitting in a directory that is on the user's PATH, and
# nothing else ever removes it.
rm -rf "${INSTALL_DIR}"/.cux-install.* 2>/dev/null || true

tmpdir=$(mktemp -d "${INSTALL_DIR}/.cux-install.XXXXXX") \
    || die "could not create a staging directory inside ${INSTALL_DIR}."
trap 'rm -rf "$tmpdir"' EXIT INT TERM

echo "cux-install: downloading ${asset} ${tag}"
if ! fetch "$asset" "${tmpdir}/${asset}"; then
    # Separate "that release does not exist" from "it exists but has no
    # artefact for this platform": the fixes are different, and a named
    # version that was simply mistyped is the commonest case.
    if [ -n "$WANT_VERSION" ] && ! release_exists "$tag"; then
        die "${REPO} has no release tagged ${tag}."
    fi
    die "${tag} has no ${asset}.
cux publishes linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 and
windows/amd64; this platform may not be one of them for that release."
fi
fetch "${asset}.sha256" "${tmpdir}/${asset}.sha256" \
    || die "could not download ${asset}.sha256.
The checksum is not optional: refusing to install an unverifiable binary."

expected=$(awk '{print $1}' "${tmpdir}/${asset}.sha256" | head -n1 | tr 'A-Z' 'a-z')
# 64 characters AND all of them hex. `?` matches any character, so a length
# check alone reported a garbage sidecar as a checksum mismatch -- which
# sends the reader looking at the binary rather than at the sidecar.
case "$expected" in
    ????????????????????????????????????????????????????????????????)
        case "$expected" in
            *[!0-9a-f]*) die "checksum sidecar is malformed: not hexadecimal." ;;
        esac
        ;;
    *) die "checksum sidecar is malformed: expected a 64-character SHA-256 digest." ;;
esac
actual=$(sha256_of "${tmpdir}/${asset}")
if [ "$expected" != "$actual" ]; then
    die "SHA-256 mismatch for ${asset}
  expected ${expected}
  got      ${actual}
Refusing to install. The binary already on your PATH is untouched."
fi

chmod 755 "${tmpdir}/${asset}"

# Ask the artefact what it is, and REQUIRE an answer.
#
# This used to be `[ -n "$got_version" ] && [ ... != ... ]`, which fired only
# for artefacts that ran. A binary that cannot run produced an empty version
# and went straight through to the install -- so a zero-byte file, an HTML
# error page, or a binary for the wrong architecture all installed cleanly,
# printed a blank "Installed:" line and exited 0, each with a perfectly valid
# checksum. An artefact that is not cux is precisely the one that will not
# answer `cux version`.
#
# The release workflow only executes one of the five artefacts it publishes
# (the native leg), so for the other four this is the last check there is.
got_version=$("${tmpdir}/${asset}" version 2>/dev/null | awk '{print $2}' || true)
if [ -z "$got_version" ]; then
    die "the artefact in ${tag} could not report its version.
It verified against its checksum, but it does not behave like cux -- a
truncated download, an error page, or a binary for another platform all look
like this. Refusing to install it."
fi
if [ "$got_version" != "$version_of_tag" ]; then
    die "the artefact in ${tag} reports version '${got_version}'.
Refusing to install a binary that disagrees with the release it came from."
fi

mv -f "${tmpdir}/${asset}" "$target"

# --- report ---------------------------------------------------------------

echo
echo "Installed: $("$target" version)"
echo "Location:  $target"

path_hint

echo
echo "Next: run \`cux setup\` once to install the /switch slash command."
