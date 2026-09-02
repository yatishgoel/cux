package main

import (
	gobuildinfo "debug/buildinfo"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ldflagsVersionPath is the symbol the release workflow stamps.
//
// It is written out here rather than derived because deriving it from
// the package would make the test agree with itself: the whole point is
// to pin the exact string a YAML file two directories away must contain.
const ldflagsVersionPath = "github.com/yatishgoel/cux/internal/buildinfo.version"

// The release workflow's only way to give a binary its version is this
// ldflags path. If the path is wrong — a package moved, a var renamed —
// nothing fails: the build succeeds and publishes a binary that calls
// itself 0.0.0-dev. Every checksum matches, every asset uploads, and the
// release is silently mislabelled.
//
// The only way to catch that is to actually build with the flag and ask
// the binary what it thinks it is.
func TestTheReleaseLdflagsPathStampsTheVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cux")
	if os.Getenv("GOOS") == "windows" {
		bin += ".exe"
	}

	build := exec.Command("go", "build",
		"-trimpath",
		"-ldflags=-s -w -X "+ldflagsVersionPath+"=9.9.9",
		"-o", bin, ".")
	build.Dir = "."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	out, err := exec.Command(bin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("cux version: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	if !strings.HasPrefix(got, "cux 9.9.9") {
		t.Fatalf("a binary stamped via %s reports %q.\n"+
			"The ldflags path is wrong, so a release would publish a binary "+
			"labelled as a dev build while every other step succeeded.",
			ldflagsVersionPath, got)
	}
	if strings.Contains(got, "dev") {
		t.Fatalf("stamped binary still calls itself a dev build: %q", got)
	}
}

// The workflow and the test above must name the same symbol. Nothing
// else connects them, and a rename that updated only one would leave the
// test passing against a path the release does not use.
func TestTheReleaseWorkflowStampsThePathTheTestPins(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("reading release workflow: %v", err)
	}
	if !strings.Contains(string(b), ldflagsVersionPath) {
		t.Fatalf("release.yml does not stamp %s.\n"+
			"TestTheReleaseLdflagsPathStampsTheVersion would then be proving "+
			"a path the release never uses.", ldflagsVersionPath)
	}
	// The old path, which stamped a var that no longer exists. Left as a
	// named check because the failure it causes is silent.
	if strings.Contains(string(b), "-X main.version=") {
		t.Error("release.yml still stamps main.version, which no longer exists; " +
			"the build would succeed and publish a binary labelled 0.0.0-dev")
	}

	// And the workflow must ask the artefact what it thinks it is. ci.yml
	// runs on pull_request and push-to-main only, so no test in this
	// repository executes during a tag build: the smoke step is the only
	// thing standing between a mislabelled binary and a published release.
	if !strings.Contains(string(b), `"cux $VERSION"*)`) {
		t.Error("release.yml no longer checks that the built artefact reports the " +
			"tag's version; a mislabelled binary would publish with every " +
			"checksum matching")
	}
}

// An unstamped build — which is what `go build ./cmd/cux` produces, and
// what every contributor runs — must not claim a release version.
func TestAnUnstampedBuildIsNotARelease(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "cux")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("cux version: %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(out))
	if !strings.Contains(got, "-dev") {
		t.Fatalf("an unstamped build reports %q, which does not identify itself "+
			"as a dev build", got)
	}
	// The specific string this phase exists to remove.
	if strings.Contains(got, "0.3.11") {
		t.Fatalf("build reports %q — 0.3.11 is a published release of "+
			"inulute/cux, not this binary", got)
	}

	// If the toolchain stamped a revision into this binary, the binary
	// must say so. Anything else means buildinfo stopped reading
	// vcs.revision, and a dev build becomes unattributable.
	//
	// The condition is read from the artefact itself rather than from
	// "am I in a git repository", because those are not the same
	// question. Go declines to stamp when .git is a file rather than a
	// directory -- which is exactly what a linked `git worktree` has, and
	// what the sabotage harness builds in. Asking git instead of asking
	// the binary made this test fail inside every worktree with no
	// sabotage applied at all, which would have made every sabotage it
	// "caught" meaningless.
	rev := stampedRevision(t, bin)
	if rev == "" {
		return // nothing was stamped, so there is nothing to surface
	}
	if !strings.Contains(got, rev[:12]) {
		t.Fatalf("the toolchain stamped revision %s, but the binary reports %q. "+
			"buildinfo is not surfacing the commit it was built from.", rev[:12], got)
	}
}

// stampedRevision returns the vcs.revision the Go toolchain embedded in
// the binary at path, or "" if it embedded none.
func stampedRevision(t *testing.T, path string) string {
	t.Helper()
	bi, err := gobuildinfo.ReadFile(path)
	if err != nil {
		t.Fatalf("reading build info from %s: %v", path, err)
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

// The commit a binary reports cannot be dictated at build time.
//
// An earlier draft of internal/buildinfo carried a `commit` ldflags
// target that took precedence over the toolchain's own vcs.revision, and
// never compared the two. A build could therefore be told to vouch for a
// commit that contradicted the revision stamped into the same binary,
// with nothing surfacing the disagreement — and the commit is the only
// source→artefact link this repository has.
//
// The target is gone. `-X` against a symbol that does not exist is not a
// build error, so the only way to know it is gone is to try to use it and
// check that the binary ignored it.
func TestTheReportedCommitCannotBeDictatedAtBuildTime(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a binary")
	}
	const fake = "0123456789abcdef0123456789abcdef01234567"

	dir := t.TempDir()
	bin := filepath.Join(dir, "cux")
	build := exec.Command("go", "build",
		"-ldflags=-X "+ldflagsVersionPath+"=9.9.9 -X github.com/yatishgoel/cux/internal/buildinfo.commit="+fake,
		"-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	out, err := exec.Command(bin, "version", "--verbose").CombinedOutput()
	if err != nil {
		t.Fatalf("cux version --verbose: %v\n%s", err, out)
	}
	if strings.Contains(string(out), fake[:12]) {
		t.Fatalf("the binary reports a commit supplied by ldflags:\n%s\n"+
			"buildinfo has a writable commit target again, so a release can be "+
			"made to vouch for a commit it was not built from.", out)
	}
}
