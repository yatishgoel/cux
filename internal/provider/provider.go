// Package provider carries the vocabulary cux uses to talk about more
// than one coding-agent runtime. It holds primitives only — identifiers,
// references, and the encodings that keep them apart.
//
// There is deliberately no Provider interface here. Claude and Codex are
// asymmetric in opposite directions: Claude can swap credentials in place
// but can barely observe its own runtime, while Codex reports typed
// events but cannot adopt new credentials without a restart. A single
// interface spanning both would carry methods half its implementers
// answer with ErrUnsupported, and callers would branch on that anyway —
// reproducing `if provider == "codex"` behind a facade. Capability
// contracts live next to the behavior they describe; this package only
// names things.
//
// # Absent is not unknown
//
// Two different inputs must never collapse:
//
//   - an ABSENT provider on data cux stored before providers existed is
//     Claude. Every account in every current installation is one.
//   - an UNKNOWN provider string is an error. It is never Claude.
//
// Parse enforces the second. The first is a decision about legacy
// storage, made explicitly at the storage boundary (store.Account.Ref)
// rather than by letting the zero value mean something.
//
// Getting this backwards is not a style question. cux's swap transaction
// asks a provider's own verifier whether a credential write actually took
// effect, and Claude's answers "yes, applied" on evidence that a runtime
// caching auth at construction would also produce. A zero value that fell
// through to Claude would hand that answer to a runtime nobody examined.
package provider

import "fmt"

// ID names a coding-agent runtime cux can manage.
//
// The string values are stable: they appear in lock paths, storage
// namespaces, and eventually on disk, so changing one is a breaking
// change rather than a rename.
type ID string

const (
	// Unknown is the zero value. It is not a provider, and it is
	// specifically NOT Claude — see the package doc.
	Unknown ID = ""

	// Claude is Anthropic's Claude Code.
	Claude ID = "claude"

	// Codex is OpenAI's Codex CLI. Naming it costs nothing and keeps
	// the fail-closed paths testable against a real second value rather
	// than a fabricated one. No Codex behavior exists.
	Codex ID = "codex"
)

// Known reports whether id names a provider cux has a definition for.
// The zero value is not known.
//
// A switch rather than a package-level map: a map literal cannot be
// built statically, so it would add an init task to every binary that
// links this package. That cost is trivial, but the point stands on its
// own — the closed set is deliberately not a registry. A registry
// invites registration at init time, and a provider that registers
// itself is a provider whose absence cannot be tested.
func (id ID) Known() bool {
	switch id {
	case Claude, Codex:
		return true
	default:
		return false
	}
}

// String makes ID printable without leaking the underlying type into
// format verbs. Unknown renders as a marker rather than an empty string,
// so a log line missing a provider is visible instead of blank.
func (id ID) String() string {
	if id == Unknown {
		return "<unknown-provider>"
	}
	return string(id)
}

// Parse converts a string to an ID, failing closed.
//
// An empty string is an error, not Claude, and not Unknown-as-success:
// callers reading a provider out of data or configuration need to be
// told the value was missing rather than handed a default that happens
// to work today.
func Parse(s string) (ID, error) {
	id := ID(s)
	if id.Known() {
		return id, nil
	}
	if s == "" {
		return Unknown, fmt.Errorf("provider: no provider given")
	}
	return Unknown, fmt.Errorf("provider: unknown provider %q", s)
}

// All returns every known provider, for tests and for iteration in
// diagnostics. Order is fixed so output is stable.
//
// TestAllMatchesKnown pins that this list and Known agree, so the two
// cannot drift.
func All() []ID { return []ID{Claude, Codex} }
