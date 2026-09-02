package buildinfo

import (
	"runtime/debug"
	"strings"
	"testing"
)

// The property the whole package exists for: the value compiled into a
// build nobody stamped must not be a version this project could publish.
//
// The regression this pins is not hypothetical. The old default was
// "0.3.11", which is a real published release of inulute/cux carrying the
// same artefact names this repository builds.
func TestTheDevDefaultIsNotAReleaseVersion(t *testing.T) {
	if IsRelease(DevVersion) {
		t.Fatalf("DevVersion %q passes IsRelease: an unstamped build would claim to be a release", DevVersion)
	}
	if version != DevVersion {
		t.Fatalf("compiled-in default is %q, want %q — the working tree must name no release", version, DevVersion)
	}
	if got := Get(); got.Release {
		t.Fatalf("Get().Release is true for an unstamped build (version=%q)", got.Version)
	}
}

func TestIsRelease(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"0.4.0", true},
		{"1.0.0", true},
		{"0.0.0", true},
		{"10.20.30", true},

		{"0.0.0-dev", false},        // the dev default
		{"0.4.0-rc.1", false},       // pre-release
		{"0.4.0+build7", false},     // build metadata
		{"0.0.0-dev+abc123", false}, // dev with a commit
		{"v0.4.0", false},           // a tag, not a version
		{"V0.4.0", false},
		{"0.4", false}, // not three components
		{"0.4.0.1", false},
		{"", false},
		{"dev", false},
		{"0.04.0", false}, // leading zero
		{"00.4.0", false},
		{"0.4.x", false},
		{"0. 4.0", false},
		{"-1.0.0", false},
	} {
		if got := IsRelease(tc.in); got != tc.want {
			t.Errorf("IsRelease(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestChannel(t *testing.T) {
	if got := (Info{Version: "0.4.0", Release: true}).Channel(); got != "release" {
		t.Errorf("release channel = %q", got)
	}
	if got := (Info{Version: DevVersion}).Channel(); got != "dev" {
		t.Errorf("dev channel = %q", got)
	}
}

func TestString(t *testing.T) {
	const sha = "6febfb00ab07bb6e5175804a94372e4f3c0b3065"
	for _, tc := range []struct {
		name string
		in   Info
		want string
	}{
		{"release with commit", Info{Version: "0.4.0", Commit: sha, Release: true}, "0.4.0 (commit 6febfb00ab07)"},
		{"release from a dirty tree", Info{Version: "0.4.0", Commit: sha, Release: true, Modified: true}, "0.4.0 (commit 6febfb00ab07, modified)"},
		{"release with no commit", Info{Version: "0.4.0", Release: true}, "0.4.0"},
		{"dev with commit", Info{Version: DevVersion, Commit: sha}, "0.0.0-dev+6febfb00ab07"},
		{"dev dirty", Info{Version: DevVersion, Commit: sha, Modified: true}, "0.0.0-dev+6febfb00ab07 (modified)"},
		{"dev with nothing", Info{Version: DevVersion}, "0.0.0-dev"},
		{"dev dirty with no commit", Info{Version: DevVersion, Modified: true}, "0.0.0-dev (modified)"},
	} {
		if got := tc.in.String(); got != tc.want {
			t.Errorf("%s: String() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A dev build must be legible as a dev build without knowing the
// project's version history. "0.4.0" and "0.3.11" are indistinguishable
// to a stranger; "-dev" is not.
func TestADevBuildSaysSoInItsVersionString(t *testing.T) {
	s := Info{Version: DevVersion, Commit: "6febfb00ab07bb6e5175804a94372e4f3c0b3065"}.String()
	if !strings.Contains(s, "dev") {
		t.Fatalf("dev build renders as %q, which does not say it is a dev build", s)
	}
}

func TestShortCommit(t *testing.T) {
	if got := (Info{Commit: "6febfb00ab07bb6e5175804a94372e4f3c0b3065"}).ShortCommit(); got != "6febfb00ab07" {
		t.Errorf("ShortCommit = %q", got)
	}
	if got := (Info{Commit: "abc"}).ShortCommit(); got != "abc" {
		t.Errorf("short input: ShortCommit = %q", got)
	}
	if got := (Info{}).ShortCommit(); got != "" {
		t.Errorf("empty: ShortCommit = %q", got)
	}
}

// The toolchain's stamp is the only thing that binds a binary to a
// commit, so dropping the read is the quiet way to lose §11 entirely.
//
// This tests the fold rather than Get() because Get() can only observe a
// stamp that exists, and the environment where the guards actually run —
// the sabotage harness, which builds inside a linked `git worktree` —
// has none: Go declines to stamp when .git is a file. A test written
// against a real revision would pass there by skipping, and the sabotage
// that deletes this branch would survive.
func TestWithSettingsReadsTheToolchainStamp(t *testing.T) {
	const sha = "6febfb00ab07bb6e5175804a94372e4f3c0b3065"
	for _, tc := range []struct {
		name     string
		settings []debug.BuildSetting
		want     Info
	}{
		{"clean checkout",
			[]debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: sha}, {Key: "vcs.modified", Value: "false"}},
			Info{Commit: sha}},
		{"dirty checkout",
			[]debug.BuildSetting{{Key: "vcs.revision", Value: sha}, {Key: "vcs.modified", Value: "true"}},
			Info{Commit: sha, Modified: true}},
		{"no stamp at all",
			[]debug.BuildSetting{{Key: "-trimpath", Value: "true"}},
			Info{}},
		{"unrelated settings are ignored",
			[]debug.BuildSetting{{Key: "GOARCH", Value: "arm64"}, {Key: "vcs.revision", Value: sha}},
			Info{Commit: sha}},
	} {
		got := withSettings(Info{}, tc.settings)
		if got.Commit != tc.want.Commit {
			t.Errorf("%s: Commit = %q, want %q", tc.name, got.Commit, tc.want.Commit)
		}
		if got.Modified != tc.want.Modified {
			t.Errorf("%s: Modified = %v, want %v", tc.name, got.Modified, tc.want.Modified)
		}
	}
}

// Whatever the toolchain stamped into THIS test binary, Get must surface
// it. Complements the fold test above: that one proves the logic, this
// one proves Get is wired to it.
func TestGetSurfacesThisBinarysOwnStamp(t *testing.T) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		t.Skip("no build info")
	}
	var want string
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			want = s.Value
		}
	}
	if got := Get().Commit; got != want {
		t.Fatalf("Get().Commit = %q, but the toolchain stamped %q", got, want)
	}
}
