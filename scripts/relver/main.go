// relver decides whether a string is a version cux may publish.
//
// It exists so the release workflow and the binary share one definition
// instead of two. A shell regex in release.yml would be a second
// definition of "release version", and the whole point of Phase 17's
// version model is that there is exactly one — buildinfo.IsRelease.
//
// Without this, the tag glob is `v*` and nothing else checks: a tag like
// v2.0.0-rc1 builds and publishes a real GitHub Release, while the binary
// inside it reports Channel "dev" because IsRelease rejects the same
// string. Worse, updater.IsNewer ignores pre-release suffixes when it
// compares, so that release reads as a straight upgrade to every user on
// a stable version. A stray tag would ship to everyone as stable, in a
// binary that calls itself a dev build.
//
//	go run ./scripts/relver 0.4.0    # exit 0
//	go run ./scripts/relver v0.4.0   # exit 1 — a tag, not a version
//	go run ./scripts/relver 0.4.0-rc1
//	                                 # exit 1 — cux publishes no pre-releases
package main

import (
	"fmt"
	"os"

	"github.com/yatishgoel/cux/internal/buildinfo"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: relver <version>")
		os.Exit(2)
	}
	v := os.Args[1]
	if !buildinfo.IsRelease(v) {
		fmt.Fprintf(os.Stderr,
			"relver: %q is not a version cux can publish.\n"+
				"A release tag is vMAJOR.MINOR.PATCH with no pre-release or build\n"+
				"metadata (see docs/cux-versioning.md). Refusing to build.\n", v)
		os.Exit(1)
	}
	fmt.Println(v)
}
