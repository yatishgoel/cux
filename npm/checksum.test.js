// Parity tests for the npm postinstall checksum gate.
//
// The same gate exists twice, in two languages: this one and
// internal/updater/selfupdate.go. `cux upgrade` routes npm-installed
// users down this path, so a divergence here means an unverified
// binary on a user's machine while the Go suite stays green.
//
// Every case below mirrors a subtest of TestParseChecksumSidecar in
// internal/updater/selfupdate_test.go, by the same name, so a reviewer
// can diff the two lists. Before this file the parity was checked by
// hand during #4 and was not repeatable.
//
// Run: node --test   (from npm/, or `npm test`)

import test from "node:test";
import assert from "node:assert/strict";
import { parseChecksumSidecar } from "./checksum.js";

const valid = "ab".repeat(32); // 64 hex chars

// Accepted forms — each must yield the same lowercase digest.
const accepted = [
  ["bare", valid],
  ["sha256sum format", `${valid}  cux-linux-amd64`],
  ["binary marker", `${valid} *cux.exe`],
  ["uppercase", valid.toUpperCase()],
  ["leading whitespace", `\n  ${valid}`],
];

for (const [name, body] of accepted) {
  test(`accepts: ${name}`, () => {
    assert.equal(parseChecksumSidecar(body), valid);
  });
}

// Rejected forms. Throwing is the contract: install.js's catch deletes
// the unverified binary, so "returns falsy" would be a fail-OPEN bug —
// exactly the one #4 fixed, where an empty sidecar made the comparison
// silently skip.
const rejected = [
  ["empty", ""],
  ["whitespace only", " \n\t "],
  ["short", "abc"],
  ["long", `${valid}ab`],
  ["non-hex", "zz".repeat(32)],
  // The Go side lowercases before checking length, which turns each
  // invalid UTF-8 byte into U+FFFD and fails the length check. JS
  // strings are UTF-16 and toLowerCase() leaves lone surrogates alone,
  // so this input reaches the hex regex instead — a different route to
  // the same rejection. Asserted because the ROUTE differing is fine
  // but the OUTCOME differing would not be.
  ["invalid utf-8", "�".repeat(64)],
  // Not in the Go list: a fetched HTML error page. The npm path is the
  // one that downloads over the network, so this is the shape a
  // proxy or a 404 actually delivers here.
  ["html error page", "<html><body>404 Not Found</body></html>"],
  ["truncated digest", valid.slice(0, 40)],
];

for (const [name, body] of rejected) {
  test(`rejects: ${name}`, () => {
    assert.throws(() => parseChecksumSidecar(body), Error);
  });
}

// The gate must not be defeated by a digest that merely starts right.
test("rejects: valid prefix followed by junk in the same field", () => {
  assert.throws(() => parseChecksumSidecar(`${valid}zz`), Error);
});

// Guard the normalisation contract the caller depends on: install.js
// compares against createHash(...).digest("hex"), which is lowercase.
test("normalises to lowercase so the comparison in install.js holds", () => {
  assert.equal(parseChecksumSidecar(valid.toUpperCase()), valid);
  assert.match(parseChecksumSidecar(valid.toUpperCase()), /^[0-9a-f]{64}$/);
});
