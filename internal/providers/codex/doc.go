// Package codex is the Codex adapter: what cux can observe about a Codex
// installation without touching it.
//
// # Read-only, and the reason is not caution
//
// Codex refresh tokens rotate and are single-use. A second holder of a
// copy loses the race the moment the live process refreshes, and the
// loser is permanently logged out. `FileAuthStorage::save` is
// truncate-then-write rather than atomic, so even a reader has to expect
// to see a partial file. And the keyring credential store's save()
// deletes auth.json outright.
//
// So this package reads. It does not write auth, does not copy tokens,
// does not refresh, does not log in or out, and does not start anything
// that might. Where a probe could plausibly mutate, it is not used until
// immutability has been demonstrated.
//
// # What it may not import
//
// Nothing above it: not wrapper, hooks, monitor, switcher, cmd/cux, and
// not the Claude adapter. ARCH-003 enforces the first; the last is not a
// rule anyone wrote down because it should never be tempting — the two
// providers share the neutral vocabulary in internal/provider and
// nothing else.
package codex
