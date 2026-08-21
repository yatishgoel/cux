// Checksum sidecar parsing for the postinstall verification gate.
//
// Extracted from install.js so it can be imported by a test without
// executing the installer's top-level side effects (platform detection,
// package.json read, network download).
//
// This is the npm half of a gate that exists twice, in two languages:
// internal/updater/selfupdate.go carries the Go half, and `cux upgrade`
// routes npm-installed users down THIS path. The two must agree, which
// is what checksum.test.js enforces case-for-case against
// TestParseChecksumSidecar.

// parseChecksumSidecar extracts the expected digest from a .sha256 body.
// The release workflow writes `sha256sum` output ("<64 hex>  <name>"),
// but a bare digest is accepted too.
//
// Deliberately strict, mirroring updater.parseChecksumSidecar in Go:
// anything that is not a well-formed SHA-256 digest throws rather than
// silently disabling verification. Throwing is the fail-closed signal —
// install.js's catch deletes the unverified binary.
export function parseChecksumSidecar(body) {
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
