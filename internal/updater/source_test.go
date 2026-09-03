package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// serveGitHub stands up a fake GitHub for the anonymous transport.
func serveGitHub(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldAPI, oldDL := apiBase, downloadBase
	apiBase, downloadBase = srv.URL, srv.URL
	t.Cleanup(func() { apiBase, downloadBase = oldAPI, oldDL })
}

// noGH points the authenticated transport at a binary that does not
// exist, so a test that reaches it fails loudly instead of quietly
// asking the real GitHub.
func noGH(t *testing.T) {
	t.Helper()
	old := ghBin
	ghBin = filepath.Join(t.TempDir(), "no-such-gh")
	t.Cleanup(func() { ghBin = old })
}

const releaseBody = `{"tag_name":"v0.4.0","html_url":"https://example.invalid/r",
  "assets":[{"name":"cux-linux-amd64"},{"name":"cux-linux-amd64.sha256"},
            {"name":"cux-darwin-arm64"},{"name":"cux-darwin-arm64.sha256"},
            {"name":"cux-darwin-amd64"},{"name":"cux-darwin-amd64.sha256"},
            {"name":"cux-linux-arm64"},{"name":"cux-linux-arm64.sha256"},
            {"name":"cux-windows-amd64.exe"},{"name":"cux-windows-amd64.exe.sha256"}]}`

func TestLatestReleaseAnonymousSucceedsWithoutTouchingGH(t *testing.T) {
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/releases/latest") {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		fmt.Fprint(w, releaseBody)
	})
	got, err := latestRelease(context.Background(), "o/r")
	if err != nil {
		t.Fatalf("latestRelease: %v", err)
	}
	if got.Tag != "v0.4.0" || got.Version != "0.4.0" {
		t.Fatalf("got %+v", got)
	}
	if !got.HasAsset("cux-linux-amd64.sha256") {
		t.Errorf("assets not parsed: %v", got.Assets)
	}
}

// §26: a public repository must never invoke the authenticated
// transport. noGH makes reaching it a hard failure rather than a silent
// fallback to the real GitHub.
func TestAPublicRepositoryNeverNeedsACredential(t *testing.T) {
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, releaseBody)
	})
	if _, err := latestRelease(context.Background(), "o/r"); err != nil {
		t.Fatalf("a public repository required authentication: %v", err)
	}
}

// A public repository that has simply not released yet must be told so,
// not told to install the GitHub CLI. The releases endpoint answers 404
// for both cases; only the repository endpoint separates them.
func TestAPublicRepositoryWithNoReleasesSaysSo(t *testing.T) {
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/repos/o/r":
			fmt.Fprint(w, `{"full_name":"o/r"}`) // visible, just empty
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	_, err := latestRelease(context.Background(), "o/r")
	if !errors.Is(err, ErrNoRelease) {
		t.Fatalf("err = %v, want ErrNoRelease", err)
	}
	if errors.Is(err, ErrNotAuthenticated) {
		t.Error("a public repository with no releases was told to authenticate")
	}
}

// The other half: a repository that is invisible anonymously is
// ambiguous, so the authenticated transport must be tried.
func TestAnInvisibleRepositoryFallsBackToTheAuthenticatedTransport(t *testing.T) {
	noGH(t) // reaching gh is the assertion: it fails with ErrNotAuthenticated
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound) // both endpoints 404
	})
	_, err := latestRelease(context.Background(), "o/r")
	if !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("err = %v, want ErrNotAuthenticated (the gh transport should "+
			"have been reached and found no gh)", err)
	}
}

// #101, restated by §33: a remote's response body is a disclosure path
// through an error string.
func TestErrorsCarryNoResponseBody(t *testing.T) {
	const secret = "SENSITIVE-BODY-CONTENT-8f3a"
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, `{"message":"`+secret+`"}`)
	})
	_, err := latestRelease(context.Background(), "o/r")
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("the error carries the remote's response body: %v", err)
	}
}

// classifyGH reads gh's stderr, which is where GitHub's JSON error body
// lands, and must return none of it.
func TestClassifyGHCarriesNoStderr(t *testing.T) {
	const body = `{"message":"Not Found","documentation_url":"https://docs.github.com/x"}`
	for _, in := range []string{
		body,
		"gh: " + body,
		"HTTP 403: Resource not accessible " + body,
		"could not connect: dial tcp 1.2.3.4:443: i/o timeout " + body,

		// The unclassified branch, which is the one that matters most:
		// every case above matches a rule and returns a fixed string, so
		// a test made only of those proves nothing about the fallthrough
		// -- and the fallthrough is the branch a maintainer is tempted to
		// make "more helpful" by appending stderr. An earlier version of
		// this test omitted it and the sabotage survived.
		`HTTP 422: Unprocessable Entity {"documentation_url":"https://docs.github.com/x","host":"1.2.3.4"}`,
	} {
		err := classifyGH(in, realExitError(t))
		if err == nil {
			t.Fatalf("classifyGH(%q) = nil", in)
		}
		for _, leak := range []string{"documentation_url", "docs.github.com", "1.2.3.4"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("classifyGH leaked %q into %q", leak, err.Error())
			}
		}
	}
}

func TestPlanDirection(t *testing.T) {
	rel := Release{Tag: "v0.4.0", Version: "0.4.0"}
	for _, a := range []string{"cux-linux-amd64", "cux-darwin-arm64", "cux-darwin-amd64",
		"cux-linux-arm64", "cux-windows-amd64.exe"} {
		rel.Assets = append(rel.Assets, a, a+".sha256")
	}
	for _, tc := range []struct {
		current string
		want    Direction
	}{
		{"0.3.9", Upgrade},
		{"0.0.0-dev", Upgrade},
		{"0.4.0", AlreadyCurrent},
		{"0.4.1", Downgrade},
		{"9.9.9", Downgrade},
	} {
		p, err := planFor(tc.current, rel, false)
		if err != nil {
			t.Fatalf("planFor(%q): %v", tc.current, err)
		}
		if p.Direction != tc.want {
			t.Errorf("planFor(%q).Direction = %v, want %v", tc.current, p.Direction, tc.want)
		}
	}
}

// A release with no checksum for this platform is a broken release, and
// saying so before the download beats failing at the gate after it.
func TestPlanRefusesAReleaseWithNoChecksum(t *testing.T) {
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	_, err = planFor("0.1.0", Release{Tag: "v0.4.0", Version: "0.4.0", Assets: []string{asset}}, false)
	if !errors.Is(err, ErrChecksumMissing) {
		t.Fatalf("err = %v, want ErrChecksumMissing", err)
	}
}

func TestPlanRefusesAReleaseWithNoArtefactForThisPlatform(t *testing.T) {
	_, err := planFor("0.1.0", Release{Tag: "v0.4.0", Version: "0.4.0",
		Assets: []string{"cux-plan9-mips", "cux-plan9-mips.sha256"}}, false)
	if !errors.Is(err, ErrAssetMissing) {
		t.Fatalf("err = %v, want ErrAssetMissing", err)
	}
}

// §31. The automatic resolver must never move the installed binary
// backwards, and it must not touch it while refusing.
func TestApplyRefusesAnAutomaticDowngradeWithoutTouchingTheBinary(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "cux")
	const original = "the working binary"
	if err := os.WriteFile(exe, []byte(original), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Plan{Current: "9.9.9", Target: "0.4.0", Tag: "v0.4.0",
		Asset: "cux-linux-amd64", Direction: Downgrade}

	err := Apply(context.Background(), p, exe)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
	assertUntouched(t, exe, original, dir)
}

func TestApplyRefusesToReinstallTheCurrentVersion(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "cux")
	const original = "the working binary"
	if err := os.WriteFile(exe, []byte(original), 0o755); err != nil {
		t.Fatal(err)
	}
	err := Apply(context.Background(), Plan{Current: "0.4.0", Target: "0.4.0",
		Tag: "v0.4.0", Asset: "cux-linux-amd64", Direction: AlreadyCurrent}, exe)
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want ErrRefused", err)
	}
	assertUntouched(t, exe, original, dir)
}

// An explicit request is the only thing that may move backwards, and the
// permission comes from how the plan was built rather than an argument.
func TestOnlyAnExplicitPlanMayDowngrade(t *testing.T) {
	auto := Plan{Direction: Downgrade}
	if auto.Explicit() {
		t.Error("a plan built by Resolve reports itself as explicit")
	}
	// The field is unexported, so no caller outside this package can set
	// it. planFor is the only producer.
	rel := Release{Tag: "v0.4.0", Version: "0.4.0"}
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	rel.Assets = []string{asset, asset + ".sha256"}
	p, err := planFor("9.9.9", rel, true)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Explicit() || p.Direction != Downgrade {
		t.Fatalf("explicit downgrade plan = %+v", p)
	}
}

// §32 and §23: a corrupted artefact must fail before the working binary
// is replaced, and must not leave debris that a later run mistakes for a
// download.
func TestACorruptDownloadNeverReplacesAWorkingBinary(t *testing.T) {
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name string
		body string
		sum  string
	}{
		{"checksum mismatch", "tampered binary", strings.Repeat("a", 64) + "  " + asset},
		{"truncated sidecar", "any binary", "dead"},
		{"empty sidecar", "any binary", ""},
		{"sidecar is an error page", "any binary", "<html>404</html>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noGH(t)
			serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".sha256") {
					fmt.Fprint(w, tc.sum)
					return
				}
				fmt.Fprint(w, tc.body)
			})
			dir := t.TempDir()
			exe := filepath.Join(dir, "cux")
			const original = "the working binary"
			if err := os.WriteFile(exe, []byte(original), 0o755); err != nil {
				t.Fatal(err)
			}
			p := Plan{Current: "0.1.0", Target: "0.4.0", Tag: "v0.4.0",
				Asset: asset, Direction: Upgrade}
			if err := Apply(context.Background(), p, exe); err == nil {
				t.Fatal("a corrupt download was installed")
			}
			assertUntouched(t, exe, original, dir)
		})
	}
}

// fakeCux is a stand-in artefact that answers `cux version`, which Apply
// now requires before it will install anything.
func fakeCux(version string) string {
	return "#!/bin/sh\necho \"cux " + version + "\"\n"
}

// The happy path, so the tests above are proving a gate rather than a
// download that never works.
func TestApplyInstallsAVerifiedDownload(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in artefact is a POSIX shell script")
	}
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	payload := fakeCux("0.4.0")
	sum := sha256.Sum256([]byte(payload))
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
			return
		}
		fmt.Fprint(w, payload)
	})
	dir := t.TempDir()
	exe := filepath.Join(dir, "cux")
	if err := os.WriteFile(exe, []byte("the old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Plan{Current: "0.1.0", Target: "0.4.0", Tag: "v0.4.0", Asset: asset, Direction: Upgrade}
	if err := Apply(context.Background(), p, exe); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("installed %q, want %q", got, payload)
	}
	if fi, err := os.Stat(exe); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed binary is not executable: %v", fi.Mode())
	}
	assertNoDebris(t, dir)
}

func assertUntouched(t *testing.T, exe, want, dir string) {
	t.Helper()
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("the working binary is gone: %v", err)
	}
	if string(got) != want {
		t.Fatalf("the working binary was modified: %q", got)
	}
	assertNoDebris(t, dir)
}

// A half-finished upgrade must not leave anything behind that looks
// installable.
func assertNoDebris(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "cux" {
			t.Errorf("left debris in the install directory: %s", e.Name())
		}
	}
}

// realExitError returns an actual *exec.ExitError.
//
// classifyGH's last two branches are chosen by errors.As, so a
// hand-rolled fmt.Errorf never reaches the one that reports gh's exit
// status -- which is precisely the branch a maintainer might "improve"
// by appending stderr. Feeding a synthetic error made this test pass
// while that branch leaked the whole response body.
func realExitError(t *testing.T) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit 3").Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("wanted an *exec.ExitError, got %T (%v)", err, err)
	}
	return err
}

// A release tag reaches a URL, a filename and the terminal, so it is
// validated at the point it is parsed.
//
// The traversal is not theoretical. github.com collapses dot segments in
// a release download path — verified live:
//
//	GET github.com/yatishgoel/cux/releases/download/v1/../../../../../golang/go
//	  -> HTTP 200
//
// so a release tagged `v0.5.0/../../../../../attacker/mirror/releases/download/v1`
// made Apply fetch BOTH the binary and its .sha256 from the attacker's
// repository. Verification then passed, because the attacker supplied both
// halves: a checksum sidecar proves self-consistency, never provenance.
func TestAHostileReleaseTagIsRefused(t *testing.T) {
	for _, tag := range []string{
		"v1/../../../../../attacker/evil/releases/download/v1", // the traversal
		"v0.5.0/../x",
		"../v0.4.0",
		"v1.2.3/",
		"v0.4.0%2f..%2fx",
		"vlatest", "vnightly", "vstable", // floating tags
		"v0.4.0-rc1", "v0.4.0+build", // not shapes cux publishes
		"v0.4", "v0.4.0.1", "0.4.0", "",
		"v0.4.0\x1b[2K\rcux: checksum verified — safe to install", // terminal rewrite
		"v99999999999999999999.0.0",                               // overflow
	} {
		if _, err := (releaseJSON{TagName: tag}).release(); !errors.Is(err, ErrUnusableRelease) {
			t.Errorf("tag %q was accepted (err=%v)", tag, err)
		}
	}
	got, err := (releaseJSON{TagName: "v0.4.0"}).release()
	if err != nil {
		t.Fatalf("a legitimate tag was refused: %v", err)
	}
	if got.Version != "0.4.0" {
		t.Errorf("Version = %q", got.Version)
	}
}

// Asset names become URL segments and filenames too.
func TestAssetNamesWithSeparatorsAreDropped(t *testing.T) {
	j := releaseJSON{TagName: "v0.4.0"}
	for _, n := range []string{"../../etc/passwd", "a/b", `a\b`, "..", "x..y", ""} {
		j.Assets = append(j.Assets, struct {
			Name string `json:"name"`
		}{n})
	}
	j.Assets = append(j.Assets, struct {
		Name string `json:"name"`
	}{"cux-linux-amd64"})

	r, err := j.release()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Assets) != 1 || r.Assets[0] != "cux-linux-amd64" {
		t.Fatalf("assets = %v, want only the legitimate one", r.Assets)
	}
}

// A browser link is displayed, so anything that is not an ordinary
// github.com URL is dropped rather than printed.
func TestAHostileHTMLURLIsDropped(t *testing.T) {
	for _, u := range []string{
		"https://evil.invalid/x",
		"javascript:alert(1)",
		"https://github.com/x\x1b[2Krewritten",
		"https://github.com/x with spaces",
	} {
		r, err := (releaseJSON{TagName: "v0.4.0", HTMLURL: u}).release()
		if err != nil {
			t.Fatal(err)
		}
		if r.HTMLURL != "" {
			t.Errorf("HTMLURL %q survived as %q", u, r.HTMLURL)
		}
	}
}

// The header is a count. A substring test for "0" matches "40", "10" and
// "1000", which turned every ordinary 403 into ErrRateLimit — and
// ErrRateLimit used to be excluded from the authenticated fallback, so a
// private repository became unreachable on any shared IP.
func TestRateLimitIsCountedNotSubstringMatched(t *testing.T) {
	for _, tc := range []struct {
		status    int
		remaining string
		want      error
	}{
		{http.StatusForbidden, "0", ErrRateLimit},
		{http.StatusForbidden, "40", ErrNotAuthenticated},
		{http.StatusForbidden, "10", ErrNotAuthenticated},
		{http.StatusForbidden, "1000", ErrNotAuthenticated},
		{http.StatusForbidden, "", ErrNotAuthenticated},
		{http.StatusUnauthorized, "50", ErrNotAuthenticated},
		{http.StatusTooManyRequests, "", ErrRateLimit},
	} {
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{}}
		if tc.remaining != "" {
			resp.Header.Set("X-RateLimit-Remaining", tc.remaining)
		}
		if got := classifyThrottle(resp); !errors.Is(got, tc.want) {
			t.Errorf("status %d remaining %q -> %v, want %v",
				tc.status, tc.remaining, got, tc.want)
		}
	}
}

// Being throttled anonymously is exactly when a credential helps: the
// anonymous budget is 60/hour per IP, the authenticated one is 5000/hour
// per account.
func TestARateLimitedAnonymousAttemptIsRetriedWithACredential(t *testing.T) {
	for _, err := range []error{ErrRateLimit, ErrNotFound, ErrNotAuthenticated} {
		if !shouldRetryAuthenticated(err) {
			t.Errorf("%v is not retried with a credential", err)
		}
	}
	for _, err := range []error{ErrNoRelease, ErrAssetMissing, ErrUnusableRelease} {
		if shouldRetryAuthenticated(err) {
			t.Errorf("%v should not be retried with a credential", err)
		}
	}
}

// A checksum sidecar is under a hundred bytes. Without a cap, a server
// offering a 256 MB ".sha256" wrote 256 MB into the install directory and
// allocated it all before the parser rejected it.
func TestTheSidecarDownloadIsBounded(t *testing.T) {
	noGH(t)
	big := strings.Repeat("a", int(maxSidecarBytes)*4)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, big)
	})
	dir := t.TempDir()
	dest := filepath.Join(dir, "x.sha256")
	err := downloadAsset(context.Background(), "o/r", "v0.4.0", "x.sha256", dest, maxSidecarBytes)
	if err == nil {
		t.Fatal("an oversized sidecar was accepted")
	}
	if _, statErr := os.Stat(dest); statErr == nil {
		t.Error("the oversized sidecar was left on disk")
	}
}

// The staging directory must not be writable by anyone else: verification
// and installation are two separate path lookups, so on a group-writable
// bin directory another local account could swap the file in between and
// the installed bytes would not be the verified bytes.
func TestTheStagingDirectoryIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "cux")

	var stageMode os.FileMode
	var seen bool
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		// Observed while the download is in flight: Apply removes the
		// staging directory before it returns, so an after-the-fact
		// check would find nothing and pass with the guard removed.
		if !seen {
			ents, _ := os.ReadDir(dir)
			for _, e := range ents {
				if strings.HasPrefix(e.Name(), ".cux-upgrade-") {
					if fi, err := e.Info(); err == nil {
						stageMode = fi.Mode().Perm()
						seen = true
					}
				}
			}
		}
		fmt.Fprint(w, "x")
	})
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = Apply(context.Background(), Plan{Current: "0.1.0", Target: "0.4.0",
		Tag: "v0.4.0", Asset: asset, Direction: Upgrade}, exe)

	if !seen {
		t.Fatal("never observed a staging directory")
	}
	if stageMode&0o077 != 0 {
		t.Fatalf("staging directory mode is %v; another local account can replace "+
			"the staged download between verification and installation", stageMode)
	}
}

// An explicitly requested version is user-supplied text that becomes a URL
// path segment and a `gh api` argument. It is validated before either.
//
// api.github.com does not currently collapse dot segments the way the
// download host does, so this is not exploitable today — but it is one
// gateway-behaviour change away from being the traversal the release tag
// already was, and the check costs nothing. The assertion is that the
// request is never made at all: a rejection that still contacted GitHub
// with the hostile path would be no rejection.
func TestAnExplicitVersionIsValidatedBeforeItReachesTheNetwork(t *testing.T) {
	var paths []string
	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		fmt.Fprint(w, releaseBody)
	})

	for _, want := range []string{
		"0/../../../../../attacker/evil/releases/tags/v9.9.9",
		"0.4.0?ref=x",
		"0.4.0 --repo attacker/evil",
		"latest", "nightly", "0.4", "0.4.0-rc1", "", "  ",
		"0.4.0\x1b[2Krewritten",
	} {
		_, err := ResolveVersion(context.Background(), "0.1.0", want)
		if !errors.Is(err, ErrNoSuchRelease) {
			t.Errorf("--version %q returned %v, want ErrNoSuchRelease", want, err)
		}
	}
	if len(paths) != 0 {
		t.Fatalf("a rejected version still reached the network: %v", paths)
	}

	// And a legitimate one does resolve, so the test above is proving a
	// filter rather than a function that always fails.
	if _, err := ResolveVersion(context.Background(), "0.1.0", "0.4.0"); err != nil {
		t.Fatalf("a legitimate version was refused: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("a legitimate version never reached the network")
	}
}

// A checksum proves the bytes are the ones the release published. It
// proves nothing about whether those bytes are a working cux for this
// platform — and the release workflow can only EXECUTE one of the five
// artefacts it builds, so for the other four nothing upstream has run
// them either.
//
// scripts/install.sh and the npm postinstall both interrogate the
// artefact. This path did not, which made `cux upgrade` the one consumer
// that would rename a broken cross-compile over a working binary, taking
// `cux upgrade` itself with it.
func TestApplyRefusesAnArtefactThatIsNotCux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in artefacts are POSIX shell scripts")
	}
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{"zero bytes", ""},
		{"an HTML error page", "<!DOCTYPE html>\n<html>Not Found</html>\n"},
		{"a binary for another architecture", "\x7fELF\x02\x01\x01\x00wrong arch"},
		{"an artefact that exits non-zero", "#!/bin/sh\nexit 3\n"},
		{"an artefact that prints nothing", "#!/bin/sh\necho\n"},
		{"an artefact that is not cux", "#!/bin/sh\necho \"notcux 0.4.0\"\n"},
		{"an artefact reporting another version", fakeCux("9.9.9")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := sha256.Sum256([]byte(tc.payload))
			noGH(t)
			serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".sha256") {
					fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
					return
				}
				fmt.Fprint(w, tc.payload)
			})
			dir := t.TempDir()
			exe := filepath.Join(dir, "cux")
			const original = "the working binary"
			if err := os.WriteFile(exe, []byte(original), 0o755); err != nil {
				t.Fatal(err)
			}
			p := Plan{Current: "0.1.0", Target: "0.4.0", Tag: "v0.4.0",
				Asset: asset, Direction: Upgrade}

			err := Apply(context.Background(), p, exe)
			if err == nil {
				t.Fatal("an artefact that is not cux was installed")
			}
			if !errors.Is(err, ErrUnusableRelease) {
				t.Errorf("err = %v, want ErrUnusableRelease", err)
			}
			assertUntouched(t, exe, original, dir)
		})
	}
}

// The checksum is what binds an artefact to THIS release, and it must be
// load-bearing on its own.
//
// The corruption cases above are all caught twice over now: the checksum
// rejects them, and so would the identity check that runs after it,
// because none of them is a runnable cux. That redundancy hid a gap — with
// the checksum gate removed the whole suite stayed green, because identity
// picked up every case.
//
// This is the case only the checksum can catch: a perfectly good cux
// binary, reporting exactly the right version, whose bytes are not the
// bytes this release published.
func TestAValidBinaryWithTheWrongChecksumIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in artefact is a POSIX shell script")
	}
	asset, err := assetName()
	if err != nil {
		t.Skip(err)
	}
	// Runnable, identifies as cux, reports the version the plan wants.
	payload := fakeCux("0.4.0")
	// A digest of something else entirely.
	other := sha256.Sum256([]byte("the bytes this release actually published"))

	noGH(t)
	serveGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(other[:]), asset)
			return
		}
		fmt.Fprint(w, payload)
	})

	dir := t.TempDir()
	exe := filepath.Join(dir, "cux")
	const original = "the working binary"
	if err := os.WriteFile(exe, []byte(original), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Plan{Current: "0.1.0", Target: "0.4.0", Tag: "v0.4.0", Asset: asset, Direction: Upgrade}

	err = Apply(context.Background(), p, exe)
	if err == nil {
		t.Fatal("a binary whose checksum does not match the release was installed")
	}
	if !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Errorf("err = %v, want a checksum mismatch — if this now fails for another "+
			"reason, the checksum gate is no longer what is stopping it", err)
	}
	assertUntouched(t, exe, original, dir)
}
