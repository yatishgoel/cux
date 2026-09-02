// Package buildinfo answers one question, honestly: which cux is this?
//
// # Why this package exists
//
// Until Phase 17 the answer lived in a single line of cmd/cux:
//
//	var version = "0.3.11"
//
// That string is not a placeholder. `v0.3.11` is a published release of
// inulute/cux — the upstream project this one is derived from — carrying
// the same five artefact names this repository's release workflow
// produces. So every build made from a checkout claimed to be a real
// binary that exists, is downloadable, and is not it. npm/install.js
// built its download URL from the same value.
//
// # The rule
//
// The working tree names no release. A release version exists only at a
// tag, and only the release workflow may stamp it in:
//
//	-ldflags "-X github.com/yatishgoel/cux/internal/buildinfo.version=0.4.0"
//
// DevVersion is what an unstamped build reports, and it is deliberately
// not a version this project could ever publish: IsRelease rejects it by
// construction, because it carries a pre-release suffix and every cux
// release tag is a plain MAJOR.MINOR.PATCH. A sabotage that stamps a
// release number into the default therefore cannot pass IsRelease, and
// the audit guard that scans the tree fails.
//
// # The commit comes free
//
// Go stamps vcs.revision and vcs.modified into every binary built from a
// git checkout, and keeps doing so under -trimpath, which is what the
// release workflow builds with. So a binary can name the commit that
// produced it without any build-time cooperation at all — which is the
// inspectable source→artefact relationship §11 asks for, available even
// for a build nobody planned to release.
//
// That stamp is the only source. Nothing can override it, so a binary
// cannot be made to name a commit other than the one it was built from.
//
// # Not debug.BuildInfo.Main.Version
//
// The same build info carries a Main.Version, and reaching for it to fill
// the gap for `go install …@version` would quietly undo everything above.
// On a checkout of this repository it reads:
//
//	v0.3.12-0.20260902163810-4e6bff64d128
//
// — a pseudo-version Go synthesised from v0.3.12, an inherited upstream
// tag. Using it would put upstream's release number back into cux's
// self-reported identity by a different route.
package buildinfo

import (
	"runtime/debug"
	"strings"
)

// DevVersion is the version reported by a build that no release workflow
// stamped. It is not a number this project can publish.
const DevVersion = "0.0.0-dev"

// version is the ldflags target. It is a var, not a const, for exactly
// that reason, and unexported so nothing in cux can assign to it at
// runtime — a version is decided when the binary is built.
//
// There is deliberately no matching `commit` target. An earlier draft had
// one, preferred over the toolchain's own stamp, which meant a build could
// be told to vouch for a commit that contradicted the vcs.revision sitting
// in the same binary, with nothing surfacing the disagreement. Since the
// commit is the only source→artefact link this repository has, the
// fabricable source is worth less than the discrepancy it can hide: the
// toolchain's stamp is now the only source, and a build with no repository
// honestly reports no commit.
var version = DevVersion

// Info is what a binary knows about its own provenance.
type Info struct {
	// Version has no leading "v". For an unstamped build it is DevVersion.
	Version string

	// Commit is the full source revision the toolchain stamped, or "" when
	// the binary was built outside a repository. It cannot be overridden.
	Commit string

	// Modified reports that the working tree had uncommitted changes when
	// the binary was built. A release binary should never have it set.
	Modified bool

	// Release reports that Version names a version this project could have
	// published. False for every unstamped build.
	Release bool
}

// Get returns the running binary's provenance.
func Get() Info {
	i := Info{
		Version: version,
		Release: IsRelease(version),
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		i = withSettings(i, bi.Settings)
	}
	return i
}

// withSettings folds the toolchain's build settings into i.
//
// Split out from Get so it can be tested without a stamp to read. The
// stamp is exactly what a test cannot conjure: Go declines to record one
// when .git is a file rather than a directory, which is what a linked
// `git worktree` has — and the sabotage harness builds in a worktree. A
// test that needed a real revision would silently stop testing anything
// in the one environment where the guards are checked.
func withSettings(i Info, settings []debug.BuildSetting) Info {
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			i.Commit = s.Value
		case "vcs.modified":
			i.Modified = s.Value == "true"
		}
	}
	return i
}

// ShortCommit is the first 12 characters of Commit, or "" when unknown.
// Twelve rather than seven: this repository is past the point where seven
// hex digits are comfortably unambiguous, and every SHA quoted in the
// phase docs is at least twelve.
func (i Info) ShortCommit() string {
	if len(i.Commit) < 12 {
		return i.Commit
	}
	return i.Commit[:12]
}

// Channel names where this binary came from, for display and for the
// release resolver. Two values only; cux has no prerelease channel and
// §34 says not to build one before it is useful.
func (i Info) Channel() string {
	if i.Release {
		return "release"
	}
	return "dev"
}

// String renders the identity a human should see.
//
// A release says its version and the commit behind it. A dev build says
// it is a dev build, first, so the reader never has to know the project's
// version history to tell the two apart:
//
//	0.4.0 (commit 6febfb00ab07)
//	0.0.0-dev+6febfb00ab07
//	0.0.0-dev+6febfb00ab07 (modified)
//
// Nothing here is derived from the environment: no paths, no hostname,
// no user, no build machine (§6).
func (i Info) String() string {
	var b strings.Builder
	b.WriteString(i.Version)
	switch {
	case i.Release && i.Commit != "":
		b.WriteString(" (commit " + i.ShortCommit())
		if i.Modified {
			// A release built from a dirty tree is a real defect, and the
			// binary is the last place it can still be noticed.
			b.WriteString(", modified")
		}
		b.WriteString(")")
	case !i.Release && i.Commit != "":
		b.WriteString("+" + i.ShortCommit())
		if i.Modified {
			b.WriteString(" (modified)")
		}
	case i.Modified:
		b.WriteString(" (modified)")
	}
	return b.String()
}

// IsRelease reports whether v names a version this project could have
// published: exactly MAJOR.MINOR.PATCH, decimal, no leading zeros, and
// no pre-release or build metadata.
//
// It is the single definition of "is this a release", used by Get, by the
// audit guard that scans the working tree, and — via scripts/relver — by
// the release workflow, which refuses to build a tag this rejects.
// Loosening it to accept a pre-release suffix would let DevVersion pass
// and is therefore a sabotage target.
func IsRelease(v string) bool {
	if strings.HasPrefix(v, "v") || strings.HasPrefix(v, "V") {
		return false // callers strip the tag prefix; "v0.4.0" is a tag, not a version
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if !isDecimal(p) {
			return false
		}
	}
	return true
}

func isDecimal(p string) bool {
	if p == "" {
		return false
	}
	if len(p) > 1 && p[0] == '0' {
		return false // no leading zeros
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	return true
}
