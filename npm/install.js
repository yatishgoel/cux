// Postinstall: detect platform and download the matching cux binary
// from the GitHub release that matches this package's version.
//
// Pattern follows esbuild / swc / biome — the npm package is a thin
// wrapper around a precompiled Go binary. No native compile, no extra
// runtime deps; Node 18+ is enough thanks to global fetch.
//
// Failure here does not abort `npm install` for the rest of the
// dependency tree; we exit 0 so peers don't blow up. The bin shim
// detects a missing binary at runtime and prints a clear error.

import { createWriteStream, existsSync, mkdirSync, chmodSync, createReadStream, readFileSync, rmSync } from "node:fs";
import { delimiter, dirname, resolve, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createHash } from "node:crypto";
import { pipeline } from "node:stream/promises";

const here = dirname(fileURLToPath(import.meta.url));
const pkg = JSON.parse(readFileSync(join(here, "package.json"), "utf8"));
const version = pkg.version;
const docsURL = "https://cux.inulute.com/docs";
const supportURL = "https://support.inulute.com";

// Banner. Mirrors internal/branding/branding.go and scripts/install.sh.
// Suppressed by:
//   - npm's --silent / loglevel < info (we go through console.error so
//     it lands in postinstall output by default)
//   - the user setting CUX_NO_BANNER=1
//   - non-TTY stderr — we don't want this leaking into CI logs unprompted
function printBanner() {
  if (process.env.CUX_NO_BANNER) return;
  if (!process.stderr.isTTY) return;
  // Use ASCII fallback on Windows unless the user opted in: legacy
  // conhost can mangle the Unicode box-drawing glyphs.
  const unicode =
    process.platform !== "win32" ||
    (process.env.CUX_BANNER || "").toLowerCase() === "unicode";
  const art = unicode
    ? [
        "",
        "  ██████╗ ██╗   ██╗ ██╗  ██╗",
        " ██╔════╝ ██║   ██║ ╚██╗██╔╝",
        " ██║      ██║   ██║  ╚███╔╝",
        " ██║      ██║   ██║  ██╔██╗",
        " ╚██████╗ ╚██████╔╝ ██╔╝ ██╗",
        "  ╚═════╝  ╚═════╝  ╚═╝  ╚═╝",
        "",
      ]
    : [
        "",
        " ##### ##  ##  ##  ##",
        "##     ##  ##   ####",
        "##     ##  ##    ##",
        "##     ##  ##   ####",
        " #####  ####    ##  ##",
        "",
      ];
  console.error(art.join("\n"));
  console.error(" CUX: Run multiple Claude Code Pro/Max accounts as one\n");
}

printBanner();

// Map Node's platform / arch identifiers to the Go release artefact
// names produced by the cux release workflow.
const targets = {
  "linux-x64": "cux-linux-amd64",
  "linux-arm64": "cux-linux-arm64",
  "darwin-x64": "cux-darwin-amd64",
  "darwin-arm64": "cux-darwin-arm64",
  "win32-x64": "cux-windows-amd64.exe",
};

const key = `${process.platform}-${process.arch}`;
const asset = targets[key];

if (!asset) {
  console.error(
    `cux: no prebuilt binary for ${key}. ` +
    "Open an issue at https://github.com/inulute/cux/issues, " +
    "or build from source: https://github.com/inulute/cux#building-from-source",
  );
  process.exit(0); // soft-fail; peers shouldn't break
}

const repo = process.env.CUX_RELEASE_REPO || "inulute/cux";
const baseURL = `https://github.com/${repo}/releases/download/v${version}`;

const binDir = join(here, "bin");
const binPath = join(binDir, process.platform === "win32" ? "cux.exe" : "cux");
const sumPath = `${binPath}.sha256`;

if (!existsSync(binDir)) {
  mkdirSync(binDir, { recursive: true });
}

async function download(url, dest) {
  const r = await fetch(url, { redirect: "follow" });
  if (!r.ok) {
    throw new Error(`HTTP ${r.status} fetching ${url}`);
  }
  await pipeline(r.body, createWriteStream(dest));
}

async function sha256(path) {
  const hash = createHash("sha256");
  await pipeline(createReadStream(path), hash);
  return hash.digest("hex");
}

// parseChecksumSidecar extracts the expected digest from a .sha256 body.
// The release workflow writes `sha256sum` output ("<64 hex>  <name>"),
// but a bare digest is accepted too.
//
// Deliberately strict, mirroring updater.parseChecksumSidecar in Go:
// anything that is not a well-formed SHA-256 digest throws rather than
// silently disabling verification.
function parseChecksumSidecar(body) {
  const fields = String(body).trim().split(/\s+/).filter(Boolean);
  if (fields.length === 0) {
    throw new Error("checksum sidecar is empty");
  }
  const want = fields[0].toLowerCase();
  if (!/^[0-9a-f]{64}$/.test(want)) {
    throw new Error(
      `checksum sidecar is malformed: expected a 64-character SHA-256 digest, got ${want.length} characters`,
    );
  }
  return want;
}

function pathEnvValue() {
  return process.env.PATH || process.env.Path || process.env.path || "";
}

function pathContainsDir(dir) {
  if (!dir) return false;
  const want = normalizePathDir(dir);
  return pathEnvValue()
    .split(delimiter)
    .filter(Boolean)
    .some((entry) => normalizePathDir(entry) === want);
}

function normalizePathDir(dir) {
  let out = dir;
  if (process.platform === "win32") {
    out = out.replace(/%([^%]+)%/g, (_, name) => process.env[name] || `%${name}%`);
  }
  out = resolve(out).replace(/[\\/]+$/, "");
  if (process.platform === "win32") {
    out = out.toLowerCase();
  }
  return out;
}

function npmGlobalBinHint() {
  if (process.platform !== "win32") return;
  if (process.env.npm_config_global !== "true") return;

  const prefix = process.env.npm_config_prefix;
  if (!prefix || pathContainsDir(prefix)) return;

  console.error("");
  console.error("cux: Windows PATH note");
  console.error("  npm installed cux, but npm's global command folder is not on Path:");
  console.error(`    ${prefix}`);
  console.error("");
  console.error("  Temporary fix for this terminal:");
  console.error("    set PATH=%PATH%;%APPDATA%\\npm");
  console.error("");
  console.error("  Permanent fix:");
  console.error("    Add the folder above to User Path, then open a new terminal.");
  console.error(`    ${docsURL}`);
}

function printNextSteps() {
  console.error("");
  console.error("cux: next steps");
  console.error("  1. Run `cux setup` to install /switch, /cux:* and Claude Code hooks.");
  console.error("  2. Run `cux add` while logged in to each Claude account.");
  console.error("  3. Start Claude with `cux` instead of `claude`.");
  console.error("");
  console.error(`Docs: ${docsURL}`);
  console.error(`Support development: ${supportURL}`);
  npmGlobalBinHint();
}

async function main() {
  const binURL = `${baseURL}/${asset}`;
  const sumURL = `${binURL}.sha256`;
  console.error(`cux: downloading ${asset} from ${binURL}`);
  await download(binURL, binPath);

  // Verify the sibling .sha256 before the binary is usable. This is a
  // hard gate, matching internal/updater/selfupdate.go: an unverifiable
  // download is never left in place.
  //
  // This used to fail open in three separate ways — any fetch or read
  // error skipped verification entirely, an empty sidecar made `expected`
  // falsy so the comparison was skipped, and a genuine mismatch exited 0
  // leaving the binary on disk. On Windows no chmod is required, so that
  // mismatched binary was simply the one the bin shim resolved.
  try {
    await download(sumURL, sumPath);
    const expected = parseChecksumSidecar(readFileSync(sumPath, "utf8"));
    const actual = await sha256(binPath);
    if (actual !== expected) {
      throw new Error(
        `SHA256 mismatch: expected ${expected}, got ${actual}`,
      );
    }
  } catch (e) {
    // Remove the unverified binary so the bin shim cannot resolve it.
    rmSync(binPath, { force: true });
    console.error(`cux: refusing to install ${version}: ${e.message || e}`);
    console.error("cux: the downloaded binary could not be verified and has been discarded.");
    process.exit(1);
  }

  if (process.platform !== "win32") {
    chmodSync(binPath, 0o755);
  }
  console.error(`cux ${version} installed at ${binPath}`);
  printNextSteps();
}

main().catch((e) => {
  console.error(`cux: postinstall failed: ${e.message || e}`);
  console.error(
    "If this persists, you can grab the binary directly from " +
    `https://github.com/${repo}/releases/tag/v${version}`,
  );
  process.exit(0); // soft-fail per pattern above
});
