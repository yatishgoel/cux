package updater

// Resolve/Apply is the upgrade path for non-npm installs on every
// platform: no shell, no curl, and it handles the running-exe rename
// dance on Windows.
//
// The two halves are separate so `cux upgrade --check` and `cux upgrade`
// answer the same question with the same code, and so the decision to
// move version is made where a user can see it before anything is
// downloaded.
//
// For npm installs, callers continue to use
// "npm install -g @yatishgoel/cux@latest" so npm's own metadata stays
// correct.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// assetName returns the GitHub release artifact name for the current
// OS and architecture, matching the names produced by the release workflow.
func assetName() (string, error) {
	var osName string
	switch runtime.GOOS {
	case "linux":
		osName = "linux"
	case "darwin":
		osName = "darwin"
	case "windows":
		osName = "windows"
	default:
		return "", fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, runtime.GOOS, runtime.GOARCH)
	}

	var archName string
	switch runtime.GOARCH {
	case "amd64":
		archName = "amd64"
	case "arm64":
		archName = "arm64"
	default:
		return "", fmt.Errorf("%w: %s/%s", ErrUnsupportedPlatform, runtime.GOOS, runtime.GOARCH)
	}

	name := fmt.Sprintf("cux-%s-%s", osName, archName)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name, nil
}

// Direction says what applying a plan would do to the installed binary.
type Direction int

const (
	// Upgrade: the release is newer than what is running.
	Upgrade Direction = iota
	// AlreadyCurrent: the release is the running version.
	AlreadyCurrent
	// Downgrade: the release is OLDER than what is running.
	//
	// This is not hypothetical. GitHub's "latest" is the most recently
	// PUBLISHED release, not the highest version, so re-publishing an old
	// release makes it latest. Before Phase 17 the self-updater resolved
	// that endpoint and installed whatever it found, without ever
	// comparing versions — Result.HasUpdate and IsNewer sat directly
	// above it, uncalled — so one re-publish would have downgraded every
	// user who typed `cux upgrade`.
	//
	// Downgrading is worse than staying put: state is written wholesale,
	// so a field a newer cux wrote is erased by an older one's next save.
	Downgrade
)

func (d Direction) String() string {
	switch d {
	case Upgrade:
		return "upgrade"
	case AlreadyCurrent:
		return "already current"
	}
	return "downgrade"
}

// Plan is what an upgrade would do, resolved but not yet performed.
//
// It exists so `cux upgrade --check` and `cux upgrade` answer the same
// question with the same code, and so the decision to move backwards is
// made where the user can see it (§41).
type Plan struct {
	Current   string // running version, no leading "v"
	Target    string // release version, no leading "v"
	Tag       string // release tag, with the "v"
	Asset     string // artefact for this platform
	HTMLURL   string
	Direction Direction

	// explicit records that the user named this version rather than
	// asking for "the latest". Only an explicit plan may move backwards,
	// and only ResolveVersion sets it — so the permission to downgrade
	// comes from how the plan was built, not from an argument a caller
	// can pass by mistake.
	explicit bool
}

// Explicit reports whether the user named this version.
func (p Plan) Explicit() bool { return p.explicit }

// Resolve builds a plan for the newest published release.
func Resolve(ctx context.Context, current string) (Plan, error) {
	r, err := latestRelease(ctx, releaseRepo())
	if err != nil {
		return Plan{}, err
	}
	return planFor(current, r, false)
}

// ResolveVersion builds a plan for a version the user named.
//
// The resulting plan is the only kind Apply will install backwards, and
// even then the caller is expected to say so out loud first (§20).
func ResolveVersion(ctx context.Context, current, want string) (Plan, error) {
	tag := "v" + stripV(strings.TrimSpace(want))
	// Validated before it becomes a URL path segment and a `gh api`
	// argument. api.github.com does not currently collapse dot segments
	// the way the download host does, so this is not exploitable today —
	// but it is one gateway change away from being the traversal that the
	// release tag already was, and the value is user-supplied.
	if !releaseTag.MatchString(tag) {
		return Plan{}, fmt.Errorf("%w: %q is not a release version (want MAJOR.MINOR.PATCH)",
			ErrNoSuchRelease, want)
	}
	r, err := releaseByTag(ctx, releaseRepo(), tag)
	if err != nil {
		return Plan{}, err
	}
	return planFor(current, r, true)
}

func planFor(current string, r Release, explicit bool) (Plan, error) {
	asset, err := assetName()
	if err != nil {
		return Plan{}, err
	}
	if !r.HasAsset(asset) {
		return Plan{}, fmt.Errorf("%w: %s carries no %s", ErrAssetMissing, r.Tag, asset)
	}
	// The checksum is not optional, so a release missing it is a broken
	// release and saying so now beats failing at the verification gate
	// after a multi-megabyte download.
	if !r.HasAsset(asset + ".sha256") {
		return Plan{}, fmt.Errorf("%w: %s carries %s with no .sha256", ErrChecksumMissing, r.Tag, asset)
	}

	p := Plan{
		Current: stripV(current), Target: r.Version, Tag: r.Tag,
		Asset: asset, HTMLURL: r.HTMLURL, explicit: explicit,
	}
	switch {
	case IsNewer(p.Target, p.Current):
		p.Direction = Upgrade
	case p.Target == p.Current:
		p.Direction = AlreadyCurrent
	default:
		p.Direction = Downgrade
	}
	return p, nil
}

// ErrRefused is returned when a plan would move the installed binary
// somewhere the user did not ask to go.
var ErrRefused = errors.New("updater: refusing to change the installed version")

// Apply downloads the planned artefact, verifies its SHA-256, and
// atomically replaces exe.
//
// Nothing is installed unless verification positively succeeds, and the
// binary at exe is untouched until it does — so a failed, truncated or
// tampered download leaves a working cux exactly where it was.
func Apply(ctx context.Context, p Plan, exe string) error {
	switch p.Direction {
	case AlreadyCurrent:
		if !p.explicit {
			return fmt.Errorf("%w: %s is already installed", ErrRefused, p.Target)
		}
		// Named explicitly, so this is a reinstall: the one way to repair
		// a corrupted binary without moving version.
	case Downgrade:
		if !p.explicit {
			// The automatic resolver must never pick an older version
			// (§31). Reaching here means GitHub's "latest" went backwards.
			return fmt.Errorf("%w: the latest release (%s) is older than the "+
				"installed version (%s); run `cux upgrade --version %s` if that "+
				"is really what you want", ErrRefused, p.Target, p.Current, p.Target)
		}
	}

	// Stage inside a directory of our own, created beside the target.
	//
	// Beside the target so the final rename is same-filesystem, which is
	// what makes the replacement atomic. In a directory of our own, at
	// 0700, because verification and installation are two separate path
	// lookups: hash the path, then rename the path. On an install whose
	// bin directory is group- or world-writable and not sticky — a
	// hand-made /usr/local/bin, a shared /opt/*/bin — another local
	// account can replace the staged file in between, and the bytes that
	// get installed are not the bytes that were verified. A private
	// staging directory closes that window, and takes the debris problem
	// with it: one RemoveAll cleans up everything.
	exeDir := filepath.Dir(exe)
	stage, err := os.MkdirTemp(exeDir, ".cux-upgrade-*")
	if err != nil {
		return fmt.Errorf("creating staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := os.Chmod(stage, 0o700); err != nil {
		return fmt.Errorf("securing staging directory: %w", err)
	}

	tmpPath := filepath.Join(stage, p.Asset)
	sumPath := tmpPath + ".sha256"

	repo := releaseRepo()
	fmt.Fprintf(os.Stderr, "cux: downloading %s %s\n", p.Asset, p.Tag)
	if err := downloadAsset(ctx, repo, p.Tag, p.Asset, tmpPath, maxBinaryBytes); err != nil {
		return err
	}
	if err := downloadAsset(ctx, repo, p.Tag, p.Asset+".sha256", sumPath, maxSidecarBytes); err != nil {
		return fmt.Errorf("%w: %v", ErrChecksumMissing, err)
	}

	// A hard gate. Every outcome except a positive match is an error, and
	// the deferred RemoveAll discards the unverified bytes.
	if err := verifyLocalChecksum(tmpPath, sumPath); err != nil {
		return fmt.Errorf("refusing to install %s: %w", p.Target, err)
	}

	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}

	// Ask the artefact what it is, and require an answer.
	//
	// The checksum proves the bytes are the ones the release published. It
	// proves nothing about whether those bytes are a working cux for this
	// platform -- and the release workflow can only EXECUTE one of the five
	// artefacts it builds, so for the other four nothing upstream has run
	// them either.
	//
	// scripts/install.sh and the npm postinstall both do this. This path did
	// not, which made `cux upgrade` the one consumer that would rename a
	// broken cross-compile over a working binary -- taking `cux upgrade`
	// itself with it, leaving no in-band way back.
	if err := verifyArtefactIdentity(ctx, tmpPath, p.Target); err != nil {
		return fmt.Errorf("refusing to install %s: %w", p.Target, err)
	}

	if err := replaceBinary(exe, tmpPath); err != nil {
		return fmt.Errorf("replacing binary: %w", err)
	}
	fmt.Fprintf(os.Stderr, "cux %s installed at %s\n", p.Target, exe)
	return nil
}

// verifyArtefactIdentity runs the downloaded binary and requires it to
// report want.
//
// Running it is safe in a way that installing it is not: the bytes are
// already checksum-verified against the release, and `cux version` is a
// pure print. Refusing to run it and then renaming it over the binary on
// the user's PATH would be the strictly worse order.
func verifyArtefactIdentity(ctx context.Context, path, want string) error {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := exec.CommandContext(cctx, path, "version").Output()
	if err != nil {
		return fmt.Errorf("%w: the downloaded artefact could not report its version. "+
			"It matched its checksum, but it does not behave like cux -- a build for "+
			"another platform looks exactly like this", ErrUnusableRelease)
	}
	f := strings.Fields(string(out))
	if len(f) < 2 || f[0] != "cux" {
		return fmt.Errorf("%w: the downloaded artefact does not identify itself as cux",
			ErrUnusableRelease)
	}
	if got := f[1]; got != want {
		return fmt.Errorf("%w: the artefact reports version %q but the release is %q",
			ErrUnusableRelease, got, want)
	}
	return nil
}

// releaseRepo is the repository releases are read from.
func releaseRepo() string {
	if e := strings.TrimSpace(os.Getenv(envRepo)); e != "" {
		return e
	}
	return defaultRepo
}

// verifyLocalChecksum checks the file at path against a sidecar already
// on disk.
//
// The sidecar is fetched through the same transport as the artefact, so
// a private repository does not have half its verification anonymous.
// It FAILS CLOSED: a nil return means verification positively succeeded,
// and every other outcome — sidecar unreadable, empty, malformed, or
// mismatched — is an error the caller must not install through.
func verifyLocalChecksum(path, sumPath string) error {
	b, err := os.ReadFile(sumPath)
	if err != nil {
		return fmt.Errorf("reading checksum: %w", err)
	}
	if len(b) > 256 {
		b = b[:256]
	}
	want, err := parseChecksumSidecar(string(b))
	if err != nil {
		return err
	}
	got, err := fileSHA256(path)
	if err != nil {
		return fmt.Errorf("hashing download: %w", err)
	}
	if got != want {
		return fmt.Errorf("SHA-256 mismatch: expected %s, got %s", want, got)
	}
	return nil
}

// replaceBinary atomically swaps newPath into place at target.
//
// On Unix a simple rename works even when target is the running binary.
// On Windows, the running .exe is locked by name, so we rename it away
// first, then rename the new binary into its place.
func replaceBinary(target, newPath string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(newPath, target)
	}

	// Windows: rename the running exe aside (allowed while it's running),
	// then move the new binary into the vacated name.
	oldPath := target + ".old"
	_ = os.Remove(oldPath) // remove any leftover from a previous upgrade

	if err := os.Rename(target, oldPath); err != nil {
		return fmt.Errorf("renaming current binary: %w", err)
	}
	if err := os.Rename(newPath, target); err != nil {
		// Roll back, and if even that fails say where the binary went.
		// The caller's cleanup removes the staged download, so without
		// this message the user is left with a directory containing only
		// cux.exe.old and an error that never mentions it.
		if rbErr := os.Rename(oldPath, target); rbErr != nil {
			return fmt.Errorf("placing new binary: %w; the previous binary is at %s "+
				"and must be renamed back to %s by hand", err, oldPath, target)
		}
		return fmt.Errorf("placing new binary: %w", err)
	}
	// Try to remove the old binary immediately. This will fail if Windows
	// still has a file handle open, which is expected; it can be cleaned up
	// on the next upgrade or left as-is.
	_ = os.Remove(oldPath)
	return nil
}

// sha256HexLen is the length of a SHA-256 digest in lowercase hex.
const sha256HexLen = 64

// parseChecksumSidecar extracts the expected digest from a .sha256 sidecar
// body. The release workflow writes `sha256sum` output, which is
// "<64 hex chars>  <filename>", but a bare digest is also accepted.
//
// It is deliberately strict: anything that is not a well-formed SHA-256
// digest is an error, never a silently-skipped verification. An empty or
// truncated body previously indexed Fields()[0] out of range and panicked.
func parseChecksumSidecar(body string) (string, error) {
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return "", fmt.Errorf("checksum sidecar is empty")
	}
	want := strings.ToLower(fields[0])
	if len(want) != sha256HexLen {
		return "", fmt.Errorf("checksum sidecar is malformed: expected a %d-character SHA-256 digest, got %d characters",
			sha256HexLen, len(want))
	}
	if _, err := hex.DecodeString(want); err != nil {
		return "", fmt.Errorf("checksum sidecar is malformed: not hexadecimal")
	}
	return want, nil
}

// fileSHA256 returns the lowercase hex SHA-256 of the file at path.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
