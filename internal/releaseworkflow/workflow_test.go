// Package releaseworkflow holds no code. It exists so the release
// workflow has tests.
//
// The workflow cannot be run without publishing a release, so these read
// it as structured data rather than as text: a grep for "contents: write"
// says nothing about WHICH job holds it, and that distinction is the
// whole of §36.
package releaseworkflow

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Minimal YAML reading, because the repository has no YAML dependency and
// adding one to assert about a CI file is not worth it. These helpers
// understand exactly the shapes release.yml uses and fail loudly on
// anything else.
type workflow struct {
	raw   string
	lines []string
}

func load(t *testing.T) *workflow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("reading release.yml: %v", err)
	}
	if strings.Contains(string(b), "\t") {
		t.Fatal("release.yml contains a tab; YAML forbids it for indentation")
	}
	return &workflow{raw: string(b), lines: strings.Split(string(b), "\n")}
}

// step is one `- uses:` step and its parsed `with:` block.
type step struct {
	job  string
	uses string
	with map[string]string
}

// jobNames lists every job, so a test can be exhaustive rather than
// enumerate names by hand and miss one added later.
func (w *workflow) jobNames() []string {
	var out []string
	re := regexp.MustCompile(`^  ([a-zA-Z][\w-]*):\s*$`)
	inJobs := false
	for _, l := range w.lines {
		if l == "jobs:" {
			inJobs = true
			continue
		}
		if !inJobs {
			continue
		}
		if m := re.FindStringSubmatch(l); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// steps returns every step whose `uses:` contains match, with its `with:`
// block parsed into key/value pairs.
//
// Parsed rather than counted, because a substring count is satisfied by a
// comment: removing a setting and leaving a mention of it in a comment
// keeps the count identical and the property gone.
func (w *workflow) steps(t *testing.T, match string) []step {
	t.Helper()
	var out []step
	job := ""
	jobRe := regexp.MustCompile(`^  ([a-zA-Z][\w-]*):\s*$`)
	kvRe := regexp.MustCompile(`^\s*([a-zA-Z][\w.-]*):\s*(.*?)\s*$`)

	for i, l := range w.lines {
		if m := jobRe.FindStringSubmatch(l); m != nil {
			job = m[1]
			continue
		}
		if !strings.Contains(l, "uses:") || !strings.Contains(l, match) {
			continue
		}
		st := step{job: job, uses: strings.TrimSpace(l), with: map[string]string{}}
		// The indent of the `uses:` line. A step is written either as
		// `- uses: X` (dash and key on one line) or as `- name: …` with
		// `uses:` beneath it, and those put the key at different columns —
		// so the body boundary is "shallower than this line, or a new list
		// item at the same depth", not "not deeper".
		//
		// Getting this wrong is silent: the loop breaks immediately, every
		// `with:` map comes back empty, and the assertions read as "the
		// setting is missing" for settings that are right there.
		indent := len(l) - len(strings.TrimLeft(l, " "))

		inWith := false
		for _, nl := range w.lines[i+1:] {
			trimmed := strings.TrimSpace(nl)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			ni := len(nl) - len(strings.TrimLeft(nl, " "))
			if ni < indent || (ni <= indent && strings.HasPrefix(trimmed, "- ")) {
				break // next step or end of the list
			}
			if trimmed == "with:" {
				inWith = true
				continue
			}
			if !inWith {
				continue
			}
			if m := kvRe.FindStringSubmatch(trimmed); m != nil {
				st.with[m[1]] = strings.Trim(m[2], `"'`)
			}
		}
		out = append(out, st)
	}
	return out
}

// code returns a job's lines with comments removed.
//
// Matching against the raw block is how a guard gets bypassed by writing
// a comment: `true # sha256sum -c SHA256SUMS` still contains the string,
// and a comment that quotes the command it is describing satisfies a
// Contains() check on its own. Both happened here — two sabotages
// survived against assertions that were reading prose.
func (w *workflow) code(t *testing.T, job string) string {
	t.Helper()
	var out []string
	for _, l := range w.jobBlock(t, job) {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		// A trailing comment on an otherwise real line. Only outside
		// quotes, which is every case this file has.
		if i := strings.Index(l, " #"); i >= 0 && strings.Count(l[:i], `"`)%2 == 0 {
			l = l[:i]
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// jobBlock returns the lines belonging to one job, by indentation.
func (w *workflow) jobBlock(t *testing.T, name string) []string {
	t.Helper()
	start := -1
	for i, l := range w.lines {
		if l == "  "+name+":" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("release.yml has no job %q", name)
	}
	var out []string
	for _, l := range w.lines[start+1:] {
		if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "    ") && !strings.HasPrefix(l, "   ") {
			break
		}
		out = append(out, l)
	}
	return out
}

// The token that can write to this repository exists only in the job that
// publishes.
//
// It used to be declared workflow-wide, so the five-way build matrix
// carried repository write as well — in jobs whose entire purpose is
// `go build`. Anyone who could influence a build step had a credential
// that could push tags, move branches and overwrite releases.
func TestOnlyThePublishingJobMayWrite(t *testing.T) {
	w := load(t)

	if !regexp.MustCompile(`(?m)^permissions:\s*\{\}\s*$`).MatchString(w.raw) {
		t.Error("release.yml does not declare `permissions: {}` at the top level; " +
			"every job would inherit whatever the default is")
	}

	for _, job := range []string{"guard", "validate", "build"} {
		block := strings.Join(w.jobBlock(t, job), "\n")
		if strings.Contains(block, "contents: write") {
			t.Errorf("job %q holds contents: write. Only the publishing job may.", job)
		}
		if !strings.Contains(block, "contents: read") {
			t.Errorf("job %q declares no permissions of its own", job)
		}
	}

	if !strings.Contains(w.code(t, "release"), "contents: write") {
		t.Error("the release job cannot write, so it cannot publish")
	}
}

// checkout's default writes the job's token into .git/config as an
// http.extraheader, readable by every later step. A job that only
// produces files has no reason to carry a push credential.
//
// Bound to the step, not counted across the file. A count is satisfied by
// a COMMENT: a reviewer removed `persist-credentials: false` from the
// guard checkout, added `# note: persist-credentials: false` beside it,
// and this test passed while the job held a push credential again.
func TestCheckoutDoesNotPersistCredentials(t *testing.T) {
	w := load(t)
	steps := w.steps(t, "actions/checkout@")
	if len(steps) == 0 {
		t.Fatal("release.yml has no checkout steps")
	}
	for _, st := range steps {
		if st.with["persist-credentials"] != "false" {
			t.Errorf("the checkout in job %q does not set persist-credentials: false "+
				"(got %q); it leaves a push credential in .git/config for every "+
				"later step in that job", st.job, st.with["persist-credentials"])
		}
	}
}

// A mutable tag on a third-party action, in the job holding the publish
// token, means the next release can execute whatever that tag points at.
func TestEveryActionIsPinnedToACommit(t *testing.T) {
	w := load(t)
	pinned := regexp.MustCompile(`uses:\s*\S+@[0-9a-f]{40}\b`)
	for i, l := range w.lines {
		if !strings.Contains(l, "uses:") {
			continue
		}
		if !pinned.MatchString(l) {
			t.Errorf("release.yml:%d is not pinned to a commit: %s", i+1, strings.TrimSpace(l))
		}
	}
}

// Nothing is published that has not passed the same gate a pull request
// passes. The workflow used to build five binaries and upload them with
// no test, no vet and no gofmt: a tag published whatever compiled.
func TestNothingIsPublishedWithoutValidation(t *testing.T) {
	w := load(t)
	validate := w.code(t, "validate")
	for _, need := range []string{"gofmt -l .", "go build ./...", "go vet ./...", "go test ./... -count=1", "go test -race"} {
		if !strings.Contains(validate, need) {
			t.Errorf("the validate job does not run %q", need)
		}
	}
	build := w.code(t, "build")
	if !strings.Contains(build, "needs: [guard, validate]") {
		t.Error("the build job does not wait for both the guard and the validation, " +
			"so a tag could publish code that never ran the suite")
	}
	if !strings.Contains(w.code(t, "release"), "needs: build") {
		t.Error("the release job does not wait for the build")
	}
}

// A published release is immutable.
//
// action-gh-release defaults to overwrite_files: true, so re-pushing a
// tag rebuilt and REPLACED the assets of an already-published release
// under an unchanged version string — including their .sha256 sidecars.
// Since a binary and its sidecar come from the same release, verification
// would still pass: a checksum proves self-consistency, never provenance.
func TestAPublishedReleaseCannotBeRewritten(t *testing.T) {
	w := load(t)
	if !strings.Contains(w.raw, "overwrite_files: false") {
		t.Error("release.yml does not set overwrite_files: false; re-pushing a tag " +
			"would replace the bytes behind a version somebody has already installed")
	}
	guard := w.code(t, "guard")
	if !strings.Contains(guard, "gh release view") {
		t.Error("the guard job does not check whether the tag is already released")
	}
}

// Two runs for one tag must not race to upload. Each is individually
// SHA-correct; the one that finishes last wins, so the assets can
// permanently describe a different commit than the tag.
func TestOneReleaseRunPerTag(t *testing.T) {
	w := load(t)
	if !regexp.MustCompile(`(?m)^concurrency:`).MatchString(w.raw) {
		t.Fatal("release.yml has no concurrency group")
	}
	if !strings.Contains(w.raw, "cancel-in-progress: false") {
		t.Error("a release run must not be cancelled mid-publish, which would leave " +
			"a release with some assets and not others")
	}
}

// The concurrency group must be the TAG. A group keyed on anything
// per-run — github.run_id, say — compiles, reads like a concurrency
// guard, and restores exactly the two-runs-race it is supposed to stop.
func TestTheConcurrencyGroupIsKeyedOnTheTag(t *testing.T) {
	w := load(t)
	m := regexp.MustCompile(`(?m)^\s*group:\s*(.+)$`).FindStringSubmatch(w.raw)
	if m == nil {
		t.Fatal("release.yml declares no concurrency group")
	}
	group := strings.TrimSpace(m[1])
	if !strings.Contains(group, "github.ref") {
		t.Errorf("the concurrency group is %q, which is not keyed on the tag; "+
			"two runs for one tag could still race to upload", group)
	}
	for _, perRun := range []string{"github.run_id", "github.run_number", "github.sha", "github.run_attempt"} {
		if strings.Contains(group, perRun) {
			t.Errorf("the concurrency group includes %s, so every run gets its own "+
				"group and the guard does nothing", perRun)
		}
	}
}

// The release must be published against the tag that triggered it, and
// nothing else. Both of these inputs would silently redirect it.
func TestThePublishTargetsTheTriggeringTagAndNothingElse(t *testing.T) {
	w := load(t)
	steps := w.steps(t, "action-gh-release@")
	if len(steps) != 1 {
		t.Fatalf("expected exactly one publish step, found %d", len(steps))
	}
	st := steps[0]
	if v, ok := st.with["tag_name"]; ok {
		t.Errorf("the publish step sets tag_name: %q. Left unset it defaults to the "+
			"tag that triggered the run; set, it can point the release anywhere.", v)
	}
	if v, ok := st.with["target_commitish"]; ok {
		t.Errorf("the publish step sets target_commitish: %q, which is the whole of "+
			"publishing from a different commit than the tag.", v)
	}
	if st.with["fail_on_unmatched_files"] != "true" {
		t.Error("the publish step does not set fail_on_unmatched_files: true, so a " +
			"release with no artefacts at all would publish green")
	}
	if st.with["overwrite_files"] != "false" {
		t.Error("the publish step does not set overwrite_files: false")
	}
}

// Nothing outside the publishing job may hold a write token — including a
// job added later. Enumerating job names by hand cannot see a sixth one.
func TestNoJobOtherThanTheReleaseJobHoldsWrite(t *testing.T) {
	w := load(t)
	for _, job := range w.jobNames() {
		if job == "release" {
			continue
		}
		block := strings.Join(w.jobBlock(t, job), "\n")
		if strings.Contains(block, "contents: write") ||
			strings.Contains(block, "packages: write") ||
			strings.Contains(block, "id-token: write") {
			t.Errorf("job %q holds a write permission. Only the publishing job may.", job)
		}
	}
}

// The artefacts are downloaded into one directory and published from a
// glob over it. If they arrive nested per-artifact instead, the glob
// matches nothing that matters and the manifest is assembled from an
// empty set.
func TestTheArtefactsAreMergedIntoOneDirectory(t *testing.T) {
	w := load(t)
	steps := w.steps(t, "download-artifact@")
	if len(steps) != 1 {
		t.Fatalf("expected exactly one download step, found %d", len(steps))
	}
	if steps[0].with["merge-multiple"] != "true" {
		t.Error("the download step does not merge artefacts into one directory, so " +
			"dist/*.sha256 matches nothing and the checksum manifest is empty")
	}
}

// A pipeline whose first command fails must not report success. GitHub's
// default shell is `bash -e` with NO pipefail, so `cat *.sha256 | sort >
// SHA256SUMS` exits 0 and writes an empty manifest when there is nothing
// to concatenate.
func TestTheManifestStepFailsOnAFailedPipeline(t *testing.T) {
	w := load(t)
	rel := w.code(t, "release")
	if !strings.Contains(rel, "set -euo pipefail") {
		t.Error("the manifest step does not set pipefail; a failing `cat` would be " +
			"masked by `sort` and a zero-byte SHA256SUMS would publish green")
	}
	if !strings.Contains(rel, "shell: bash") {
		t.Error("the manifest step does not request bash explicitly, so `set -o " +
			"pipefail` may not be available")
	}
	if !strings.Contains(rel, "sha256sum -c SHA256SUMS") {
		t.Error("nothing verifies the bytes that will actually be attached to the " +
			"release; the build job checked a copy from before the artifact round trip")
	}
}

// The tag decides the version, so the tag must be a version.
func TestTheTagIsValidatedBeforeAnythingIsBuilt(t *testing.T) {
	w := load(t)
	guard := w.code(t, "guard")
	if !strings.Contains(guard, "go run ./scripts/relver") {
		t.Error("the guard job does not run scripts/relver, so the `v*` glob is the " +
			"only thing deciding what may be published")
	}
	if !strings.Contains(guard, "merge-base --is-ancestor") {
		t.Error("the guard job does not check that the tag is on the default branch")
	}
}

// §11: the relationship between source and artefact must be inspectable.
func TestTheArtefactIsCheckedAgainstTheTagAndTheCommit(t *testing.T) {
	w := load(t)
	build := w.code(t, "build")
	if !strings.Contains(build, `"cux $VERSION"*)`) {
		t.Error("the build job does not check that the artefact reports the tag's version")
	}
	if !strings.Contains(build, `case "$(./cux-linux-amd64 version --verbose)" in`) ||
		!strings.Contains(build, `*"$GITHUB_SHA"*)`) {
		t.Error("the build job does not ask the artefact which commit it was built " +
			"from and compare it to the checked-out SHA; §11's source→artefact " +
			"link would then be unverified in the one place it can be checked")
	}
	if !strings.Contains(build, "buildinfo.version=${VERSION}") {
		t.Error("the build job does not stamp the version into the binary")
	}
}

// A release build must not reuse compiled objects from an unrelated run.
// These are the bytes users execute.
func TestTheReleaseBuildDoesNotReuseASharedCache(t *testing.T) {
	w := load(t)
	steps := w.steps(t, "actions/setup-go@")
	if len(steps) == 0 {
		t.Fatal("release.yml never sets up Go")
	}
	for _, st := range steps {
		if st.with["cache"] != "false" {
			t.Errorf("setup-go in job %q does not disable the cache (got %q); "+
				"it caches by default, and a release build must not reuse "+
				"compiled objects from an unrelated run", st.job, st.with["cache"])
		}
	}
}

// One checksum manifest, assembled from the same sidecars the verifiers
// read, so it cannot disagree with them.
func TestTheChecksumManifestIsDerivedFromTheSidecars(t *testing.T) {
	w := load(t)
	rel := w.code(t, "release")
	if !strings.Contains(rel, "cat *.sha256") {
		t.Error("SHA256SUMS is not assembled from the per-asset sidecars, so it can " +
			"disagree with what the updater and the npm postinstall actually verify")
	}
	build := w.code(t, "build")
	if !strings.Contains(build, `sha256sum "$out" > "$out.sha256"`) {
		t.Error("the build job no longer writes sha256sum output; " +
			"updater.parseChecksumSidecar and npm/install.js both read field[0]")
	}
}

// The release must not be triggered by anything that can carry untrusted
// code with a write token.
func TestTheReleaseIsOnlyTriggeredByATagPush(t *testing.T) {
	w := load(t)
	for _, forbidden := range []string{"pull_request_target", "workflow_run", "issue_comment", "workflow_call"} {
		if strings.Contains(w.raw, forbidden) {
			t.Errorf("release.yml can be triggered by %s, which can run untrusted "+
				"code in a privileged context", forbidden)
		}
	}
	if !regexp.MustCompile(`(?s)on:\s*\n\s*push:\s*\n\s*tags:`).MatchString(w.raw) {
		t.Error("release.yml is not a tag-push workflow any more")
	}
}

// The smoke test can only run the native leg, so the other four artefacts
// would otherwise be published on nothing but a checksum the workflow
// computed over the bytes it just produced — self-consistency, never
// correctness.
//
// `go version -m` reads build metadata out of a cross-compiled, stripped
// binary without executing it, which covers the three things that can go
// wrong per leg: the wrong platform, a commit that is not the tag's, and a
// release built from a dirty tree.
func TestEveryArtefactIsCheckedNotJustTheOneThatCanRun(t *testing.T) {
	w := load(t)
	build := w.code(t, "build")
	if !strings.Contains(build, "go version -m") {
		t.Fatal("nothing inspects the cross-compiled artefacts; four of the five " +
			"published binaries would be published unexamined")
	}
	for _, want := range []string{
		`check GOOS "${{ matrix.goos }}"`,
		`check GOARCH "${{ matrix.goarch }}"`,
		`check vcs.revision "$GITHUB_SHA"`,
		`check vcs.modified false`,
	} {
		if !strings.Contains(build, want) {
			t.Errorf("the per-leg artefact check does not assert %s", want)
		}
	}
}

// The action creates the release and then uploads to it, so a failure in
// between leaves a LIVE release missing assets — which the guard job then
// refuses to let anyone fix by re-pushing the tag.
func TestTheReleaseIsPublishedOnlyAfterEveryAssetIsAttached(t *testing.T) {
	w := load(t)
	steps := w.steps(t, "action-gh-release@")
	if len(steps) != 1 {
		t.Fatalf("expected one publish step, found %d", len(steps))
	}
	if steps[0].with["draft"] != "true" {
		t.Error("the release is created published rather than as a draft, so a " +
			"partial upload leaves a live, incomplete release that cannot be re-cut")
	}
	rel := w.code(t, "release")
	if !strings.Contains(rel, "--draft=false") {
		t.Error("nothing publishes the draft, so a successful run would leave the " +
			"release invisible")
	}
	if !strings.Contains(rel, "gh release view") {
		t.Error("the release is never read back after publishing; an API success is " +
			"not publication")
	}
	// Order matters: publishing before the upload would defeat the point.
	if strings.Index(rel, "--draft=false") < strings.Index(rel, "action-gh-release@") {
		t.Error("the draft is published before the assets are uploaded")
	}
}
