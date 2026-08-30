package codex

import (
	"context"

	"github.com/yatishgoel/cux/internal/provider"
)

// Bridging Codex's own feature names onto provider.Capability.
//
// # A probe here may only refute
//
// This is the whole design, and it follows from what Support means.
// Supported is "cux has an implementation and it is reachable" — a
// statement about CUX, not about Codex. No amount of evidence that
// Codex has a feature can establish that cux implements the capability,
// so `feature exists -> Supported` is not merely discouraged, as #103
// puts it: it is a category error, and the type system cannot catch it.
//
// So the resolver is built the only way that cannot make that mistake.
// It downgrades and never upgrades. A capability whose evidencing
// feature is gone becomes Unsupported; everything else keeps what the
// declaration said. There is no path from RuntimeProbed to Supported
// through this file.
//
// # Why the map is small
//
// Because honest entries are rare. `steer` is the worked example #103
// named: on 0.146.0 the feature is staged `removed` and yet reports
// enabled TRUE, while `turn/steer` is one of the ninety client requests
// the app-server accepts. Three sources, three different stories. That
// is not evidence about a capability, and mapping SteerTurn onto the
// `steer` flag would launder it into one. CODEXCAP-004 already refused
// to identify the flag with the RPC; this file does not undo that.
//
// An invented mapping is worse than an absent one: absent leaves the
// declaration's own answer standing, invented replaces it with a
// confident wrong one.

// refutedBy names, per capability, the Codex features whose absence
// refutes it.
//
// Read strictly: presence of the feature proves nothing and is not
// consulted. Only a feature that the binary reports as removed, or as a
// stage cux cannot read, changes anything -- and the second case yields
// Unresolved rather than a guess.
var refutedBy = map[provider.Capability][]string{
	// Attaching to a Codex running somewhere else needs Codex's remote
	// control, and 0.146.0 stages it `removed`. Nothing cux could
	// implement would make it work.
	provider.RemoteAttach: {"remote_control"},
}

// Resolve answers the capabilities a probe can settle.
//
// It takes the declared set rather than reading it, so a caller can
// resolve a set it built for a test, and returns a copy: the
// declaration is the same for every installation and this answer is
// not.
//
// Failure is not Unsupported. A binary that cannot be asked leaves
// every mapped capability Unresolved -- "cux could not ask" and "Codex
// does not have it" are different sentences, and only one of them is
// true when the probe fails.
func Resolve(ctx context.Context, declared provider.CapabilitySet) (provider.CapabilitySet, error) {
	out := make(provider.CapabilitySet, len(declared))
	for c, s := range declared {
		out[c] = s
	}

	var want []string
	for _, names := range refutedBy {
		want = append(want, names...)
	}
	observed, err := Capabilities(ctx, want)
	if err != nil {
		for c := range refutedBy {
			if _, declaredHere := out[c]; declaredHere {
				out[c] = provider.Unresolved
			}
		}
		return out, err
	}

	for c, names := range refutedBy {
		if _, declaredHere := out[c]; !declaredHere {
			// Not declared is not this file's business. Adding a key
			// here would make a capability APPEAR because a probe ran,
			// which is the upgrade direction this file exists to avoid.
			continue
		}
		for _, n := range names {
			switch observed[n] {
			case provider.Unsupported:
				out[c] = provider.Unsupported
			case provider.Unresolved:
				// One unreadable feature is enough to stop claiming an
				// answer, but it must not overwrite a refutation
				// another feature already produced.
				if out[c] != provider.Unsupported {
					out[c] = provider.Unresolved
				}
			}
		}
	}
	return out, nil
}
