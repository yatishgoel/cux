// Package installer holds no code. It exists so scripts/install.sh has
// tests, because until Phase 17 it had none — and it was the one install
// path in the project with no checksum gate at all, while the Go updater
// and the npm postinstall each fail closed and each carry a comment
// explaining that replacing your own executable makes a tampered artefact
// arbitrary code execution.
//
// The script is run for real, against a local server serving real
// artefacts with real digests. Nothing here reads the script and asserts
// about its text.
package installer

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The literal base URLs in the shipped script, and how many times each
// must appear.
//
// The script has no URL override, deliberately: an installer that can be
// pointed at another host by an environment variable is an installer that
// can be pointed at an attacker's host. So the test rewrites the shipped
// bytes instead — and asserts the substitution count, so that a script
// which stopped using these URLs fails here rather than silently testing
// a rewrite that changed nothing.
//
// The two hosts are served by two SEPARATE servers. Pointing both at one
// server is what the first version did, and it meant the API host and the
// download host were interchangeable: swapping them in the script left the
// counts unchanged and every test passing, while production 404s.
const (
	apiHost      = "https://api.github.com"
	downloadHost = "https://github.com"
)

var rewrites = map[string]int{
	apiHost:      3,
	downloadHost: 1,
}

// harness prepares an install.sh pointed at srv and an isolated HOME.
type harness struct {
	script string // the rewritten script
	home   string
	bindir string
	asset  string
	t      *testing.T

	// api and dl are served separately so the two hosts cannot be
	// confused for one another.
	api map[string][]byte
	dl  map[string][]byte
	// apiStatus forces a status code for a path, so throttling and other
	// non-404 failures can be expressed.
	apiStatus map[string]int
	hits      []string
	misses    []string

	release string
	ghDir   string // prepended to PATH when a gh stub is installed
	apiURL  string
	dlURL   string

	// observe runs on every request, so a test can look at the install
	// directory while the installer is mid-flight.
	observe func()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	home := t.TempDir()
	h := &harness{
		t:         t,
		api:       map[string][]byte{},
		dl:        map[string][]byte{},
		apiStatus: map[string]int{},
		// Under HOME, as production is: otherwise the "installation
		// created no state" assertion is trivially true, because the
		// binary lands somewhere HOME cannot see.
		home:    home,
		bindir:  filepath.Join(home, ".local", "bin"),
		release: "v0.4.0",
	}
	h.asset = "cux-" + runtime.GOOS + "-" + runtime.GOARCH

	serve := func(table map[string][]byte, which string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.hits = append(h.hits, which+r.URL.Path)
			if h.observe != nil {
				h.observe()
			}
			if code, ok := h.apiStatus[r.URL.Path]; ok && which == "api" {
				w.WriteHeader(code)
				return
			}
			if body, ok := table[r.URL.Path]; ok {
				_, _ = w.Write(body)
				return
			}
			h.misses = append(h.misses, which+r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	apiSrv := serve(h.api, "api")
	dlSrv := serve(h.dl, "dl")
	h.apiURL, h.dlURL = apiSrv.URL, dlSrv.URL

	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatalf("reading install.sh: %v", err)
	}
	s := string(raw)
	// Longest first: "https://api.github.com" contains no "https://github.com",
	// but replacing in the wrong order would still be a trap worth avoiding.
	for _, host := range []string{apiHost, downloadHost} {
		want := rewrites[host]
		if got := strings.Count(s, host); got != want {
			t.Fatalf("install.sh contains %q %d times, expected %d — the test's "+
				"rewrite no longer matches the script it is meant to exercise",
				host, got, want)
		}
	}
	s = strings.ReplaceAll(s, apiHost, apiSrv.URL)
	s = strings.ReplaceAll(s, downloadHost, dlSrv.URL)
	h.script = filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(h.script, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}

	// The repository is visible, and publishes one release.
	h.api["/repos/o/r"] = []byte(`{"full_name":"o/r"}`)
	h.setRelease("v0.4.0", "0.4.0")
	return h
}

// setRelease publishes a release whose binary reports reportedVersion.
func (h *harness) setRelease(tag, reportedVersion string) {
	h.t.Helper()
	h.release = tag
	h.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"` + tag + `"}`)
	h.api["/repos/o/r/releases/tags/"+tag] = []byte(`{"tag_name":"` + tag + `"}`)
	bin := fakeCux(reportedVersion)
	h.serveAsset(tag, bin, sha256Hex(bin))
}

// serveAsset publishes the binary and a sidecar carrying digest.
func (h *harness) serveAsset(tag string, bin []byte, digest string) {
	base := "/o/r/releases/download/" + tag + "/"
	h.dl[base+h.asset] = bin
	h.dl[base+h.asset+".sha256"] = []byte(digest + "  " + h.asset + "\n")
}

func (h *harness) run(env ...string) (string, error) {
	h.t.Helper()
	cmd := exec.Command("sh", h.script)
	cmd.Env = append(os.Environ(),
		"HOME="+h.home,
		"CUX_NO_BANNER=1",
		"CUX_REPO=o/r",
		"CUX_INSTALL_DIR="+h.bindir,
	)
	if h.ghDir != "" {
		cmd.Env = append(cmd.Env, "PATH="+h.ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (h *harness) installed() string {
	h.t.Helper()
	out, err := exec.Command(filepath.Join(h.bindir, "cux"), "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// fakeCux is a tiny shell script standing in for the real binary. The
// installer only ever asks it `cux version`.
func fakeCux(version string) []byte {
	return []byte("#!/bin/sh\necho \"cux " + version + "\"\n")
}

// Artefact shapes that verify against their checksum but are not cux.
// The first harness only ever served runnable shell scripts, which is why
// its "every corruption fails before the working binary is replaced"
// contract did not hold: a corruption that cannot RUN was never tried.
var (
	emptyArtefact     = []byte("")
	htmlErrorPage     = []byte("<!DOCTYPE html>\n<html><body>Not Found</body></html>\n")
	wrongArchBinary   = []byte("\x7fELF\x02\x01\x01\x00wrong architecture")
	exitsWithoutSay   = []byte("#!/bin/sh\nexit 3\n")
	saysNothingUseful = []byte("#!/bin/sh\necho\n")
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// §29. A fresh machine: no cux, empty HOME, empty install dir.
func TestFreshInstall(t *testing.T) {
	h := newHarness(t)
	out, err := h.run()
	if err != nil {
		t.Fatalf("install failed: %v\n%s", err, out)
	}
	if got := h.installed(); got != "cux 0.4.0" {
		t.Fatalf("installed binary reports %q\n%s", got, out)
	}
	fi, err := os.Stat(filepath.Join(h.bindir, "cux"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("installed binary is not executable: %v", fi.Mode())
	}
	if !strings.Contains(out, "0.4.0") {
		t.Errorf("the installer never printed the installed version:\n%s", out)
	}

	// §29: installation creates no credentials and no cux state.
	var created []string
	_ = filepath.Walk(h.home, func(p string, _ os.FileInfo, _ error) error {
		if p != h.home {
			created = append(created, p)
		}
		return nil
	})
	// The binary and the directories leading to it are expected. Anything
	// else means installation created state, which it must not (§29).
	want := map[string]bool{
		filepath.Join(h.home, ".local"):               true,
		filepath.Join(h.home, ".local", "bin"):        true,
		filepath.Join(h.home, ".local", "bin", "cux"): true,
	}
	for _, p := range created {
		if !want[p] {
			t.Errorf("installation created unexpected state under HOME: %s", p)
		}
	}
	assertNoStaging(t, h.bindir)
}

// §32. Every corruption must fail before the working binary is replaced.
func TestACorruptDownloadNeverReplacesAWorkingInstall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*harness)
		want   string
	}{
		{"checksum mismatch", func(h *harness) {
			h.serveAsset("v0.5.0", fakeCux("0.5.0"), strings.Repeat("a", 64))
		}, "SHA-256 mismatch"},

		{"tampered binary, original digest", func(h *harness) {
			good := fakeCux("0.5.0")
			h.serveAsset("v0.5.0", fakeCux("9.9.9-evil"), sha256Hex(good))
		}, "SHA-256 mismatch"},

		{"sidecar is an error page", func(h *harness) {
			h.serveAsset("v0.5.0", fakeCux("0.5.0"), "")
			h.dl["/o/r/releases/download/v0.5.0/"+h.asset+".sha256"] = []byte("<html>404</html>")
		}, "malformed"},

		{"sidecar is truncated", func(h *harness) {
			h.serveAsset("v0.5.0", fakeCux("0.5.0"), "dead")
		}, "malformed"},

		// The format check below would refuse this anyway — an absent
		// sidecar yields an empty digest, which is not 64 hex characters.
		// What this case pins is that the user is told the checksum is
		// missing rather than that it is malformed (§33): the two have
		// different fixes, and "malformed" sends someone looking at a
		// file that was never published.
		{"no sidecar at all", func(h *harness) {
			bin := fakeCux("0.5.0")
			h.dl["/o/r/releases/download/v0.5.0/"+h.asset] = bin
			// deliberately no .sha256
		}, "The checksum is not optional"},

		{"artefact disagrees with the tag", func(h *harness) {
			bin := fakeCux("9.9.9")
			h.serveAsset("v0.5.0", bin, sha256Hex(bin))
		}, "disagrees with the release"},

		// Everything below verifies perfectly against its own checksum and
		// is simply not cux. These are the cases the first version of this
		// suite could not express, because its fake artefact was always a
		// runnable shell script — and they are the ones that were being
		// installed, with a blank "Installed:" line and exit 0.
		//
		// The release workflow executes only one of the five artefacts it
		// publishes, so for the other four this check is the last one there
		// is.
		{"zero-byte artefact", func(h *harness) {
			h.serveAsset("v0.5.0", emptyArtefact, sha256Hex(emptyArtefact))
		}, "could not report its version"},

		{"an HTML error page saved as the binary", func(h *harness) {
			h.serveAsset("v0.5.0", htmlErrorPage, sha256Hex(htmlErrorPage))
		}, "could not report its version"},

		{"a binary for another architecture", func(h *harness) {
			h.serveAsset("v0.5.0", wrongArchBinary, sha256Hex(wrongArchBinary))
		}, "could not report its version"},

		{"an artefact that exits non-zero", func(h *harness) {
			h.serveAsset("v0.5.0", exitsWithoutSay, sha256Hex(exitsWithoutSay))
		}, "could not report its version"},

		{"an artefact that prints nothing", func(h *harness) {
			h.serveAsset("v0.5.0", saysNothingUseful, sha256Hex(saysNothingUseful))
		}, "could not report its version"},

		// A hostile tag. github.com collapses dot segments in a release
		// download path, so an unvalidated tag redirects both the binary
		// and its sidecar to another repository — where verification then
		// passes, because the same place supplied both halves.
		{"a tag that traverses to another repository", func(h *harness) {
			evil := "v0.5.0/../../../../../elsewhere/mirror/releases/download/v9.9.9"
			h.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"` + evil + `"}`)
			bin := fakeCux("0.5.0")
			base := "/elsewhere/mirror/releases/download/v9.9.9/"
			h.dl[base+h.asset] = bin
			h.dl[base+h.asset+".sha256"] = []byte(sha256Hex(bin) + "  " + h.asset + "\n")
		}, "not a plain vMAJOR.MINOR.PATCH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if out, err := h.run(); err != nil {
				t.Fatalf("baseline install failed: %v\n%s", err, out)
			}
			before := digestOfFile(t, filepath.Join(h.bindir, "cux"))

			// A newer release, broken in this particular way.
			h.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"v0.5.0"}`)
			h.release = "v0.5.0"
			tc.mutate(h)

			out, err := h.run()
			if err == nil {
				t.Fatalf("a broken release installed successfully:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("error does not name the problem (want %q):\n%s", tc.want, out)
			}
			if got := digestOfFile(t, filepath.Join(h.bindir, "cux")); got != before {
				t.Fatal("the working binary was replaced by a download that failed verification")
			}
			if got := h.installed(); got != "cux 0.4.0" {
				t.Fatalf("the working install now reports %q", got)
			}
			assertNoStaging(t, h.bindir)
		})
	}
}

// §19. An existing install at the same version is left alone.
func TestReinstallingTheSameVersionIsANoop(t *testing.T) {
	h := newHarness(t)
	if out, err := h.run(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	before := digestOfFile(t, filepath.Join(h.bindir, "cux"))

	out, err := h.run()
	if err != nil {
		t.Fatalf("second run failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "already installed") {
		t.Errorf("the installer did not notice an existing install:\n%s", out)
	}
	if got := digestOfFile(t, filepath.Join(h.bindir, "cux")); got != before {
		t.Error("an unchanged version was rewritten anyway")
	}
}

// §20. Never move backwards on its own.
func TestTheInstallerRefusesAnAutomaticDowngrade(t *testing.T) {
	h := newHarness(t)
	h.setRelease("v0.9.0", "0.9.0")
	if out, err := h.run(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if got := h.installed(); got != "cux 0.9.0" {
		t.Fatalf("installed %q", got)
	}

	// The published release goes backwards, which is what re-publishing an
	// older release does to GitHub's idea of "latest".
	h.setRelease("v0.4.0", "0.4.0")
	out, err := h.run()
	if err == nil {
		t.Fatalf("the installer downgraded on its own:\n%s", out)
	}
	if !strings.Contains(out, "older than the installed") {
		t.Errorf("error does not explain the refusal:\n%s", out)
	}
	if got := h.installed(); got != "cux 0.9.0" {
		t.Fatalf("the installed version changed to %q", got)
	}

	// Named explicitly, it is allowed.
	if out, err := h.run("CUX_VERSION=0.4.0"); err != nil {
		t.Fatalf("an explicit downgrade was refused: %v\n%s", err, out)
	}
	if got := h.installed(); got != "cux 0.4.0" {
		t.Fatalf("explicit downgrade did not take: %q", got)
	}
}

// An upgrade is the ordinary case and must work.
func TestUpgrade(t *testing.T) {
	h := newHarness(t)
	if out, err := h.run(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	h.setRelease("v0.5.0", "0.5.0")
	out, err := h.run()
	if err != nil {
		t.Fatalf("upgrade failed: %v\n%s", err, out)
	}
	if got := h.installed(); got != "cux 0.5.0" {
		t.Fatalf("after upgrade: %q\n%s", got, out)
	}
	if !strings.Contains(out, "replacing 0.4.0 with 0.5.0") {
		t.Errorf("the installer did not say what it was replacing:\n%s", out)
	}
}

// The staging directory must be created INSIDE the install directory, so
// the final move is same-filesystem and therefore atomic. mktemp in /tmp
// and `mv` across filesystems degrades to copy-then-unlink, which can
// leave a truncated binary where a working one was.
//
// Observed while the download is in flight: the script removes the
// staging directory on exit, so an after-the-fact check finds nothing and
// passes with the guard removed. And it cannot be tested by seeing
// whether `mv` worked, because in a test /tmp and the install directory
// are usually the same filesystem — the difference only appears on a
// machine where they are not, which is exactly the machine no test runs
// on.
func TestStagingHappensInsideTheInstallDirectory(t *testing.T) {
	h := newHarness(t)
	var sawStaging bool
	h.observe = func() {
		ents, _ := os.ReadDir(h.bindir)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".cux-install") && e.IsDir() {
				sawStaging = true
			}
		}
	}
	if out, err := h.run(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !sawStaging {
		t.Fatal("no staging directory was created inside the install directory; " +
			"the final move can cross a filesystem boundary and stop being atomic")
	}
	assertNoStaging(t, h.bindir)
}

// A repository with no release must not produce a half-finished install.
func TestNoReleaseInstallsNothing(t *testing.T) {
	h := newHarness(t)
	delete(h.api, "/repos/o/r/releases/latest")
	out, err := h.run()
	if err == nil {
		t.Fatalf("succeeded with no release:\n%s", out)
	}
	if _, statErr := os.Stat(filepath.Join(h.bindir, "cux")); statErr == nil {
		t.Error("something was installed anyway")
	}
	assertNoStaging(t, h.bindir)
}

func digestOfFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return sha256Hex(b)
}

// A failed install must leave nothing that a later run, or a curious
// user, could mistake for a binary.
func assertNoStaging(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".cux-install") {
			t.Errorf("staging directory left behind: %s", e.Name())
		}
	}
}

// withGH installs a stub `gh` on PATH that answers from the same fake
// servers, and makes the repository invisible anonymously so the script
// is forced down the authenticated transport.
//
// Without this the gh branches are dead in every test: /repos/o/r is
// always served, so anon_ok is always 1 and a regression in the
// authenticated path — the only path that works while cux is private —
// would ship silently.
func (h *harness) withGH(access bool) {
	h.t.Helper()
	apiURL, dlURL := h.apiURL, h.dlURL

	// Invisible without a credential, which is what forces the script down
	// the authenticated transport.
	delete(h.api, "/repos/o/r")

	// The credential's view lives under /auth, so "the account can see it"
	// and "anyone can see it" are separately expressible — which is the
	// whole distinction the private-repository design turns on.
	if access {
		for k, v := range map[string][]byte{
			"/repos/o/r": []byte(`{"full_name":"o/r"}`),
		} {
			h.api["/auth"+k] = v
		}
		for k, v := range h.api {
			if strings.HasPrefix(k, "/repos/o/r/releases") {
				h.api["/auth"+k] = v
			}
		}
	}

	dir := h.t.TempDir()
	stub := `#!/bin/sh
API="` + apiURL + `/auth"
DL="` + dlURL + `"
case "$1 $2" in
  "api user")  echo "stub-account"; exit 0 ;;
esac
case "$1" in
  api)
    path="$2"
    case "$path" in
      "repos/o/r") curl -fsS "$API/repos/o/r" >/dev/null 2>&1 || exit 1; echo '{"full_name":"o/r"}'; exit 0 ;;
      "repos/o/r/releases?per_page=100")
        # An account without access gets 404 on every path under the
        # repository, not just the repository itself.
        curl -fsS "$API/repos/o/r" >/dev/null 2>&1 || exit 1
        tag=$(curl -fsS "$API/repos/o/r/releases/latest" 2>/dev/null \
              | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p')
        [ -n "$tag" ] || { echo "null"; exit 0; }
        echo "$tag"; exit 0 ;;
      repos/o/r/releases/tags/*)
        curl -fsS "$API/repos/o/r" >/dev/null 2>&1 || exit 1
        curl -fsS "$API/${path#repos/}" >/dev/null 2>&1 || exit 1
        exit 0 ;;
    esac
    exit 1 ;;
  release)
    curl -fsS "$API/repos/o/r" >/dev/null 2>&1 || exit 1
    # gh release download <tag> --repo R --pattern P --dir D
    tag="$3"; pattern=""; dir=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --pattern) pattern="$2" ;;
        --dir) dir="$2" ;;
      esac
      shift
    done
    curl -fsS -o "$dir/$pattern" "$DL/o/r/releases/download/$tag/$pattern" || exit 1
    exit 0 ;;
esac
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.ghDir = dir
}

// The authenticated transport is the only one that works while the
// repository is private, so it is the one that must be tested.
func TestTheAuthenticatedTransportInstalls(t *testing.T) {
	h := newHarness(t)
	h.withGH(true)

	out, err := h.run()
	if err != nil {
		t.Fatalf("authenticated install failed: %v\n%s", err, out)
	}
	if got := h.installed(); got != "cux 0.4.0" {
		t.Fatalf("installed %q\n%s", got, out)
	}
	assertNoStaging(t, h.bindir)
}

// A private repository the account cannot see must say so, and say what
// to do about it — not "run gh auth login", which is already done.
//
// This is not a hypothetical failure mode: it happened during Phase 17.
// The active gh account changed to one without access, and every remote
// operation started reporting "not found".
func TestAnAccountWithoutAccessIsToldToSwitchAccounts(t *testing.T) {
	h := newHarness(t)
	h.withGH(false)
	// The stub answers `api user`, so gh is logged in — but the
	// credential's view does not include the repository.
	out, err := h.run()
	if err == nil {
		t.Fatalf("install succeeded without access:\n%s", out)
	}
	if !strings.Contains(out, "cannot see") || !strings.Contains(out, "gh auth switch") {
		t.Errorf("the error does not name the fix (switching accounts):\n%s", out)
	}
}

// A repository that is reachable and simply has no releases is a
// different thing from one that cannot be reached, and used to share an
// error message with it.
func TestNoReleasesIsDistinctFromNoAccess(t *testing.T) {
	h := newHarness(t)
	delete(h.api, "/repos/o/r/releases/latest")
	out, err := h.run()
	if err == nil {
		t.Fatalf("succeeded with no release:\n%s", out)
	}
	if !strings.Contains(out, "published no releases") {
		t.Errorf("a reachable repository with no releases was misdiagnosed:\n%s", out)
	}
	if strings.Contains(out, "gh auth login") {
		t.Errorf("told the user to authenticate when authentication is not the problem:\n%s", out)
	}
}

// An anonymous rate limit is not a private repository, and telling the
// user it is sends them to fix the wrong thing. Anonymous api.github.com
// is 60 requests/hour per IP, which is ordinary on office NAT, a
// university network, or shared CI.
func TestARateLimitIsNotReportedAsAPrivateRepository(t *testing.T) {
	h := newHarness(t)
	h.apiStatus["/repos/o/r"] = http.StatusForbidden

	// A PATH with the ordinary tools but no gh, so the script cannot fall
	// through to a credential and must describe the throttle itself.
	out, err := h.run("PATH=" + pathWithoutGH(t))
	if err == nil {
		t.Fatalf("succeeded while rate-limited:\n%s", out)
	}
	if !strings.Contains(out, "rate-limit") {
		t.Errorf("a rate limit was not named as one:\n%s", out)
	}
	if strings.Contains(out, "not publicly visible") {
		t.Errorf("a rate limit was reported as a private repository:\n%s", out)
	}
}

// The sidecar shape check must test hex, not just length: `?` in a shell
// case pattern matches any character, so a 64-character run of garbage
// used to be reported as a checksum mismatch — which sends the reader to
// inspect the binary rather than the sidecar.
func TestASidecarThatIsTheRightLengthButNotHexIsCalledMalformed(t *testing.T) {
	h := newHarness(t)
	h.serveAsset("v0.4.0", fakeCux("0.4.0"), strings.Repeat("z", 64))

	out, err := h.run()
	if err == nil {
		t.Fatalf("a non-hex sidecar was accepted:\n%s", out)
	}
	if !strings.Contains(out, "not hexadecimal") {
		t.Errorf("a non-hex sidecar was not called malformed:\n%s", out)
	}
	if strings.Contains(out, "mismatch") {
		t.Errorf("a malformed sidecar was reported as a mismatch:\n%s", out)
	}
}

// pathWithoutGH builds a PATH containing exactly the tools install.sh
// needs and nothing else.
//
// Naming a few system directories is not enough: on a GitHub runner gh
// lives in /usr/bin alongside curl, so "PATH=/usr/bin:/bin" still finds
// it, the script falls through to the credential transport, and a test
// that meant to exercise the no-gh branch quietly exercises a different
// one. It passed locally, where gh is in /opt/homebrew/bin, and failed in
// CI.
func pathWithoutGH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{
		"sh", "uname", "curl", "mktemp", "awk", "sort", "sed", "tr",
		"head", "tail", "cat", "chmod", "mv", "rm", "mkdir", "dirname",
	} {
		src, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not available: %v", tool, err)
		}
		if err := os.Symlink(src, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// The whole point, asserted rather than assumed.
	if _, err := exec.LookPath("gh"); err == nil {
		if _, err := os.Stat(filepath.Join(dir, "gh")); err == nil {
			t.Fatal("the minimal PATH contains gh")
		}
	}
	return dir
}
