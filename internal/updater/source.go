package updater

// Where a release comes from, and how cux is allowed to ask.
//
// # Two transports, one order
//
// Anonymous HTTPS first; the `gh` CLI only when the anonymous attempt
// says the repository is not there. On a public repository the anonymous
// attempt succeeds and the authenticated path is never reached — which
// is exactly what §26 asks for: making the repository public simply
// stops requiring a credential, with no release-identity concept to
// change and no code path to delete.
//
// # cux never holds a GitHub token
//
// The precedent is internal/remote/gh.go, and the reason is the same:
// authentication already works through `gh`, keyring-backed, with the
// token never passing through cux. Adding token management here would
// add the one thing this project most wants to avoid — another
// credential to hold.
//
// `gh auth token` prints a token to stdout. Nothing in cux calls it,
// and a guard makes that structural rather than conventional.
//
// # No response bodies in errors
//
// #101 is the precedent and §33 restates it. gh writes GitHub's own JSON
// error body to stderr — `{"message":"Not Found",...}` — so stderr is
// captured for classification and never returned to a caller. classifyGH
// maps a failure onto the vocabulary below and carries nothing else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The failure vocabulary (§33). Every one is a distinct thing a user can
// act on, and none of them carries what the remote said.
var (
	// ErrNoRelease means the repository is reachable and has published
	// nothing. Distinct from ErrNotFound on purpose: an anonymous client
	// cannot tell "no releases" from "not visible to you", and an
	// authenticated one can.
	ErrNoRelease = errors.New("updater: the repository has published no releases")

	// ErrNoSuchRelease means the repository publishes releases but not
	// the one that was asked for. Distinct from ErrNoRelease so
	// `cux upgrade --version 9.9.9` does not report that the project has
	// never released anything.
	ErrNoSuchRelease = errors.New("updater: no such release")

	// ErrNotFound means the repository could not be reached at all —
	// either it does not exist or the caller cannot see it.
	ErrNotFound = errors.New("updater: repository not found")

	// ErrNotAuthenticated means the repository is private and no usable
	// GitHub credential was available.
	ErrNotAuthenticated = errors.New("updater: not authenticated to GitHub")

	// ErrAssetMissing means the release exists but carries no artefact
	// for this platform.
	ErrAssetMissing = errors.New("updater: the release has no artefact for this platform")

	// ErrChecksumMissing means the artefact is there and its .sha256
	// sidecar is not. Never downgraded to "install anyway".
	ErrChecksumMissing = errors.New("updater: the release artefact has no checksum")

	ErrRateLimit = errors.New("updater: rate limited by GitHub")
	ErrNetwork   = errors.New("updater: could not reach GitHub")

	// ErrUnsupportedPlatform means cux publishes nothing for this
	// GOOS/GOARCH.
	ErrUnsupportedPlatform = errors.New("updater: no cux release is built for this platform")

	// ErrUnusableRelease means the release exists but cux will not act on
	// it — its tag is not a shape this project publishes. A tag reaches
	// a URL, a filesystem path and the terminal, so anything unexpected
	// is refused rather than sanitised.
	ErrUnusableRelease = errors.New("updater: the release cannot be used")

	// ErrPermission means the credential works but cannot see this
	// repository — the likeliest failure while cux is private, and one
	// that "not found" describes uselessly.
	ErrPermission = errors.New("updater: this GitHub account cannot see that repository")
)

// releaseTag is the only shape a tag may have before cux will act on it:
// the project's own release policy, anchored.
//
// This is a security boundary, not tidiness. A release's tag_name is
// remote-authored text, and it used to be interpolated straight into the
// artefact URL — where github.com collapses dot segments. Verified live:
//
//	GET github.com/yatishgoel/cux/releases/download/v1/../../../../../golang/go
//	  -> HTTP 200, serving golang/go
//
// So a release tagged `v0.5.0/../../../../../attacker/mirror/releases/download/v1`
// resolved normally — the asset names come from the same JSON, so the
// presence checks passed — and then fetched BOTH the binary and its
// .sha256 from the attacker's repository. Verification succeeded, because
// the attacker supplied both halves: a checksum sidecar proves
// self-consistency, never provenance. chmod, rename, arbitrary code.
//
// Validating here also removes the second problem with the same string:
// a tag is printed to the terminal by `cux upgrade --check` and embedded
// in errors, so an unvalidated one could carry ANSI escapes that erase
// and rewrite cux's own output.
var releaseTag = regexp.MustCompile(`^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)

// Release is a published release, reduced to what an updater needs.
type Release struct {
	Tag     string // as published, with the leading "v"
	Version string // Tag without the leading "v"
	HTMLURL string
	Assets  []string
}

// HasAsset reports whether the release carries an artefact by that name.
func (r Release) HasAsset(name string) bool {
	for _, a := range r.Assets {
		if a == name {
			return true
		}
	}
	return false
}

// ghBin is the CLI used for authenticated access. A var so tests can
// point it at a stub; never at anything cux ships.
var ghBin = "gh"

// The GitHub endpoints, as vars so a test can serve them locally. There
// is no configuration knob for these: CUX_RELEASE_REPO chooses a
// repository, not a host.
var (
	apiBase      = "https://api.github.com"
	downloadBase = "https://github.com"
)

// ghTimeout bounds one gh invocation. Downloads get their own, larger
// budget — a checksum sidecar is a few hundred bytes and a binary is
// megabytes, and one timeout cannot be right for both.
const (
	ghTimeout       = 30 * time.Second
	downloadTimeout = 10 * time.Minute
)

// runGH executes gh and returns stdout.
//
// stderr is captured for classification and NEVER returned: it is where
// GitHub's response body lands.
func runGH(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, ghBin, args...)
	// A release read never needs a terminal, and inheriting stdin lets a
	// misconfigured gh sit waiting for input inside `cux upgrade`.
	cmd.Stdin = nil
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("%w: gh timed out", ErrNetwork)
		}
		// gh could not be executed at all. Both shapes matter: exec.Error
		// when the name was resolved through PATH, and a bare
		// fs.ErrNotExist when it was an absolute path. Missing them means
		// "no GitHub CLI installed" surfaces as an unclassified exec
		// failure, which tells a user with a private repository nothing
		// about what to do.
		var ee *exec.Error
		if errors.As(err, &ee) || errors.Is(err, fs.ErrNotExist) {
			return nil, errGHMissing
		}
		return nil, classifyGH(stderr.String(), err)
	}
	return out, nil
}

// errGHMissing means the GitHub CLI could not be executed.
//
// Kept separate from its advice, because the advice depends on why we
// reached for gh at all: "install the CLI or make the repository public"
// is right for a private repository and actively misleading for a
// mistyped CUX_RELEASE_REPO, which is what a single shared message
// produced.
var errGHMissing = fmt.Errorf("%w: the GitHub CLI is not installed", ErrNotAuthenticated)

// classifyGH maps a gh failure onto the error vocabulary. It reads
// stderr and returns none of it.
func classifyGH(stderr string, err error) error {
	s := strings.ToLower(stderr)
	switch {
	case strings.Contains(s, "not logged") || strings.Contains(s, "gh auth login") ||
		strings.Contains(s, "authentication"):
		return fmt.Errorf("%w: run `gh auth login`", ErrNotAuthenticated)
	case strings.Contains(s, "rate limit") || strings.Contains(s, "secondary rate"):
		return fmt.Errorf("%w: wait and try again", ErrRateLimit)
	case strings.Contains(s, "release not found"):
		return ErrNoRelease
	case strings.Contains(s, "403") || strings.Contains(s, "forbidden") ||
		strings.Contains(s, "resource not accessible") ||
		strings.Contains(s, "saml") || strings.Contains(s, "sso"):
		// SAML/SSO enforcement lands here, and used to fall through to a
		// bare "gh exited 1" that told the user nothing.
		return fmt.Errorf("%w: authorise your token for the organisation "+
			"(`gh auth login` again, or approve SSO)", ErrPermission)
	case strings.Contains(s, "404") || strings.Contains(s, "not found"):
		// Authenticated and still not found is almost always "this
		// account cannot see that repository" rather than "no such
		// repository" — the likeliest failure while cux is private, and
		// the one a bare "not found" describes uselessly.
		return ErrPermission
	case strings.Contains(s, "dial tcp") || strings.Contains(s, "no such host") ||
		strings.Contains(s, "connection") || strings.Contains(s, "timeout"):
		return ErrNetwork
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Errorf("updater: gh exited %d", ee.ExitCode())
	}
	return fmt.Errorf("updater: gh could not run: %v", err)
}

// latestRelease resolves the newest published release of repo.
//
// Anonymous first. The authenticated retry happens only for the two
// answers that a private repository gives an anonymous client — not
// found, or forbidden — so a public repository never invokes gh.
func latestRelease(ctx context.Context, repo string) (Release, error) {
	r, err := latestReleaseAnonymous(ctx, repo)
	if err == nil {
		return r, nil
	}
	if !shouldRetryAuthenticated(err) {
		return Release{}, err
	}
	ghErr := adviseGH(ctx, repo, err)
	r, err2 := latestReleaseGH(ctx, repo)
	if err2 != nil && errors.Is(err2, errGHMissing) {
		return Release{}, ghErr
	}
	return r, err2
}

type releaseJSON struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

// release converts the wire shape into a Release, refusing anything whose
// tag cux would not itself publish.
func (j releaseJSON) release() (Release, error) {
	if !releaseTag.MatchString(j.TagName) {
		// Deliberately does not echo the tag: this is the one place a
		// hostile value arrives, and quoting it into an error would put
		// remote-authored text on the terminal, which is what the
		// validation exists to prevent.
		return Release{}, fmt.Errorf("%w: the release tag is not a plain vMAJOR.MINOR.PATCH",
			ErrUnusableRelease)
	}
	r := Release{Tag: j.TagName, Version: stripV(j.TagName), HTMLURL: j.HTMLURL}
	for _, a := range j.Assets {
		// Asset names are used as URL segments and as filenames. Anything
		// with a separator in it is not an artefact name.
		if a.Name == "" || strings.ContainsAny(a.Name, "/\\") || strings.Contains(a.Name, "..") {
			continue
		}
		r.Assets = append(r.Assets, a.Name)
	}
	// The browser link is displayed, so it must be a plain GitHub URL and
	// nothing exotic.
	if !strings.HasPrefix(r.HTMLURL, "https://github.com/") || strings.ContainsAny(r.HTMLURL, " \t\r\n\x1b") {
		r.HTMLURL = ""
	}
	return r, nil
}

func latestReleaseAnonymous(ctx context.Context, repo string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo), nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := (&http.Client{Timeout: httpTimeout}).Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("%w", ErrNetwork)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		// A 404 here has two meanings and the endpoint cannot tell them
		// apart: the repository has published nothing, or it is private
		// and invisible to an anonymous caller. Asking about the
		// repository itself separates them — a public repository with no
		// releases answers 200, and needs no credential to say so.
		//
		// Without this, a public repository that has simply not released
		// yet would be told to install the GitHub CLI.
		if visibleAnonymously(ctx, repo) {
			return Release{}, ErrNoRelease
		}
		return Release{}, ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return Release{}, classifyThrottle(resp)
	default:
		// The status, never the body.
		return Release{}, fmt.Errorf("updater: GitHub returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Release{}, fmt.Errorf("%w", ErrNetwork)
	}
	var j releaseJSON
	if err := json.Unmarshal(body, &j); err != nil {
		return Release{}, fmt.Errorf("updater: GitHub returned a release this cux cannot read")
	}
	if j.TagName == "" {
		return Release{}, ErrNoRelease
	}
	return j.release()
}

// classifyThrottle separates "GitHub is throttling this IP" from "this
// caller is not allowed".
//
// The header is a count and must be parsed as one. A substring test for
// "0" — which is what this used to be — matches "40", "10" and "1000", so
// an ordinary 403 became ErrRateLimit. That mattered because
// ErrRateLimit was excluded from the authenticated fallback: an anonymous
// budget is 60/hour per IP and each failed resolution spends two
// requests, so on a shared address cux would report "rate limited, wait
// and try again" and never try the gh transport that has a 5000/hour
// budget and would have worked. Waiting is the one thing that does not
// fix it.
func classifyThrottle(resp *http.Response) error {
	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimit
	}
	if n, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))); err == nil && n == 0 {
		return ErrRateLimit
	}
	return ErrNotAuthenticated
}

func latestReleaseGH(ctx context.Context, repo string) (Release, error) {
	// `gh api .../releases` rather than `.../releases/latest`: on a
	// repository that has published nothing, latest is a 404 that reads
	// identically to "repository not found", while the collection
	// endpoint answers with an empty list. That difference is the whole
	// reason the authenticated path exists.
	out, err := runGH(ctx, ghTimeout, "api",
		"-H", "Accept: application/vnd.github+json",
		fmt.Sprintf("repos/%s/releases?per_page=100", repo))
	if err != nil {
		return Release{}, err
	}
	var all []struct {
		releaseJSON
		Draft      bool `json:"draft"`
		Prerelease bool `json:"prerelease"`
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return Release{}, fmt.Errorf("updater: GitHub returned a release list this cux cannot read")
	}
	// The list is newest-first. A draft is not published and a prerelease
	// is not what a stable user asked for (§34), so neither is "latest".
	for _, r := range all {
		if r.Draft || r.Prerelease {
			continue
		}
		return r.release()
	}
	return Release{}, ErrNoRelease
}

// downloadAsset writes one release artefact to dest.
//
// Same two transports in the same order. dest is created fresh; a failed
// download leaves nothing usable behind, which is what lets the caller
// treat "file exists" as "download completed".
// Size caps. A cux binary is single-digit megabytes and a checksum
// sidecar is under a hundred bytes; one bound cannot be right for both.
//
// The sidecar cap is the one that was lost in the rewrite: the retired
// HTTP path read it through an io.LimitReader, and the replacement read
// the whole file and then sliced the first 256 bytes. A server offering a
// 256 MB ".sha256" wrote 256 MB into the install directory and allocated
// 279 MB before the parser rejected it. It failed closed, but it did not
// need to happen at all.
const (
	maxBinaryBytes  = 256 << 20 // 256 MiB, far above any real cux binary
	maxSidecarBytes = 4 << 10   // 4 KiB, far above a 100-byte sidecar
)

func downloadAsset(ctx context.Context, repo, tag, asset, dest string, max int64) error {
	err := downloadAssetAnonymous(ctx, repo, tag, asset, dest, max)
	if err == nil {
		return nil
	}
	if !shouldRetryAuthenticated(err) {
		return err
	}
	return downloadAssetGH(ctx, repo, tag, asset, dest, max)
}

func downloadAssetAnonymous(ctx context.Context, repo, tag, asset, dest string, max int64) error {
	url := fmt.Sprintf("%s/%s/releases/download/%s/%s", downloadBase, repo, tag, asset)
	cctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	// No package-level default client: an unbounded Get is how a stalled
	// server wedges an upgrade forever, and the sidecar fetch already
	// carries a comment saying so.
	resp, err := (&http.Client{Timeout: downloadTimeout}).Do(req)
	if err != nil {
		return fmt.Errorf("%w", ErrNetwork)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrNotAuthenticated
	default:
		return fmt.Errorf("updater: downloading %s: HTTP %d", asset, resp.StatusCode)
	}
	return writeTo(dest, resp.Body, max)
}

func writeTo(dest string, src io.Reader, max int64) error {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// One byte past the cap, so a body that is exactly at the limit is
	// accepted and one that exceeds it is detectable rather than silently
	// truncated into something that then fails the checksum for the wrong
	// reason.
	n, err := io.Copy(f, io.LimitReader(src, max+1))
	if err == nil && n > max {
		err = fmt.Errorf("the artefact is larger than %d bytes", max)
	}
	if err != nil {
		f.Close()
		_ = os.Remove(dest) // a truncated artefact must not be mistaken for one
		return fmt.Errorf("writing download: %w", err)
	}
	return f.Close()
}

func downloadAssetGH(ctx context.Context, repo, tag, asset, dest string, max int64) error {
	// gh writes into a directory using the asset's own name, so download
	// into a scratch directory and move the one file we asked for.
	dir, err := os.MkdirTemp(filepath.Dir(dest), ".cux-fetch-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	if _, err := runGH(ctx, downloadTimeout, "release", "download", tag,
		"--repo", repo, "--pattern", asset, "--dir", dir); err != nil {
		return err
	}
	got := filepath.Join(dir, asset)
	fi, err := os.Stat(got)
	if err != nil {
		// Belt and braces. gh does exit non-zero when nothing matches --
		// an earlier comment here claimed otherwise and was simply wrong,
		// measured against a real release -- so this is normally
		// unreachable. It stays because "the command succeeded and the
		// file is not there" must never be read as success.
		return fmt.Errorf("%w: %s", ErrAssetMissing, asset)
	}
	if fi.Size() > max {
		_ = os.Remove(got)
		return fmt.Errorf("%w: %s is larger than %d bytes", ErrUnusableRelease, asset, max)
	}
	// Same filesystem by construction: dir was created beside dest.
	return os.Rename(got, dest)
}

// visibleAnonymously reports whether the repository can be seen without a
// credential. Used only to disambiguate a 404 from the releases endpoint,
// so its own failure modes all mean "cannot tell", which is false.
func visibleAnonymously(ctx context.Context, repo string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		apiBase+"/repos/"+repo, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := (&http.Client{Timeout: httpTimeout}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	return resp.StatusCode == http.StatusOK
}

// adviseGH builds the message for "gh is not installed", using what the
// anonymous attempt already learned about the repository.
func adviseGH(ctx context.Context, repo string, anonErr error) error {
	if errors.Is(anonErr, ErrRateLimit) {
		return fmt.Errorf("%w: GitHub is rate-limiting anonymous requests from this "+
			"network. Install the GitHub CLI (https://cli.github.com) and run "+
			"`gh auth login` to use your own, much larger, quota", ErrNotAuthenticated)
	}
	if !visibleAnonymously(ctx, repo) {
		return fmt.Errorf("%w: %s is not publicly visible. Install the GitHub CLI "+
			"(https://cli.github.com) and run `gh auth login`, or make the "+
			"repository public", ErrNotAuthenticated, repo)
	}
	return fmt.Errorf("%w: could not read releases for %s", ErrNotFound, repo)
}

// shouldRetryAuthenticated says whether an anonymous failure is worth
// retrying with a credential.
//
// Rate limiting belongs here: the anonymous budget is per-IP and small,
// the authenticated one is per-account and large, so being throttled
// anonymously is exactly when the credential helps most.
func shouldRetryAuthenticated(err error) bool {
	return errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrNotAuthenticated) ||
		errors.Is(err, ErrRateLimit)
}

// releaseByTag resolves one named release. Same two transports, same
// order, same reason.
func releaseByTag(ctx context.Context, repo, tag string) (Release, error) {
	r, err := releaseByTagAnonymous(ctx, repo, tag)
	if err == nil {
		return r, nil
	}
	if !shouldRetryAuthenticated(err) {
		return Release{}, err
	}
	out, ghErr := runGH(ctx, ghTimeout, "api",
		"-H", "Accept: application/vnd.github+json",
		fmt.Sprintf("repos/%s/releases/tags/%s", repo, tag))
	if ghErr != nil {
		if errors.Is(ghErr, ErrNotFound) {
			// The repository was reachable; this tag was not.
			return Release{}, fmt.Errorf("%w: %s", ErrNoSuchRelease, tag)
		}
		return Release{}, ghErr
	}
	var j releaseJSON
	if err := json.Unmarshal(out, &j); err != nil {
		return Release{}, fmt.Errorf("updater: GitHub returned a release this cux cannot read")
	}
	return j.release()
}

func releaseByTagAnonymous(ctx context.Context, repo, tag string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, repo, tag), nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := (&http.Client{Timeout: httpTimeout}).Do(req)
	if err != nil {
		return Release{}, fmt.Errorf("%w", ErrNetwork)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		if visibleAnonymously(ctx, repo) {
			return Release{}, fmt.Errorf("%w: %s", ErrNoSuchRelease, tag)
		}
		return Release{}, ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return Release{}, ErrNotAuthenticated
	default:
		return Release{}, fmt.Errorf("updater: GitHub returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Release{}, fmt.Errorf("%w", ErrNetwork)
	}
	var j releaseJSON
	if err := json.Unmarshal(body, &j); err != nil {
		return Release{}, fmt.Errorf("updater: GitHub returned a release this cux cannot read")
	}
	if j.TagName == "" {
		return Release{}, fmt.Errorf("%w: %s", ErrNoSuchRelease, tag)
	}
	return j.release()
}
