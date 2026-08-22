package updater

// SelfUpdate downloads the latest release binary for the current OS/arch
// from GitHub, verifies its SHA-256 checksum, and atomically replaces exe.
//
// This is the upgrade path for non-npm installs on every platform:
//   - No shell (sh / bash / PowerShell) required
//   - No curl / wget dependency
//   - Works on Windows — handles the running-exe rename dance
//
// For npm installs, callers should continue to use
// "npm install -g @yatishgoel/cux@latest" so npm's own metadata stays correct.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
		return "", fmt.Errorf("unsupported OS: %s", runtime.GOOS)
	}

	var archName string
	switch runtime.GOARCH {
	case "amd64":
		archName = "amd64"
	case "arm64":
		archName = "arm64"
	default:
		return "", fmt.Errorf("unsupported architecture: %s", runtime.GOARCH)
	}

	name := fmt.Sprintf("cux-%s-%s", osName, archName)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name, nil
}

// SelfUpdate fetches the latest release tag, downloads the matching binary
// for the running platform, verifies its SHA-256, and replaces exe.
//
// Progress messages are written to stderr so they don't pollute stdout.
func SelfUpdate(exe string) error {
	// Resolve the latest release.
	r, err := fetchLatest("") // current version unused here
	if err != nil {
		return fmt.Errorf("resolving latest release: %w", err)
	}
	if r.Latest == "" {
		return fmt.Errorf("could not resolve latest release tag")
	}
	tag := "v" + r.Latest // fetchLatest strips the leading "v"

	asset, err := assetName()
	if err != nil {
		return err
	}

	repo := defaultRepo
	if e := strings.TrimSpace(os.Getenv(envRepo)); e != "" {
		repo = e
	}
	baseURL := fmt.Sprintf("https://github.com/%s/releases/download/%s", repo, tag)
	binURL := baseURL + "/" + asset
	sumURL := binURL + ".sha256"

	fmt.Fprintf(os.Stderr, "cux: downloading %s from %s\n", asset, binURL)

	// Download to a temp file adjacent to the target so the final rename
	// stays on the same filesystem (required for atomic replace on Linux).
	exeDir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(exeDir, ".cux-upgrade-*")
	if err != nil {
		// Fallback to system temp dir (rename may cross filesystems, which
		// is fine on Linux; on Windows we handle below anyway).
		tmp, err = os.CreateTemp("", ".cux-upgrade-*")
		if err != nil {
			return fmt.Errorf("creating temp file: %w", err)
		}
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }() // no-op after successful rename

	if err := downloadTo(binURL, tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("flushing download: %w", err)
	}

	// Verify SHA-256 before doing anything with the download. This is a
	// hard gate: an update is never installed unless verification
	// positively succeeds. The deferred os.Remove above discards the
	// unverified file.
	if err := verifyChecksum(tmpPath, sumURL); err != nil {
		return fmt.Errorf("refusing to install %s: %w", r.Latest, err)
	}

	// Make executable before replacing.
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("chmod: %w", err)
	}

	if err := replaceBinary(exe, tmpPath); err != nil {
		return fmt.Errorf("replacing binary: %w", err)
	}

	fmt.Fprintf(os.Stderr, "cux %s installed at %s\n", r.Latest, exe)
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
		// Best-effort rollback.
		_ = os.Rename(oldPath, target)
		return fmt.Errorf("placing new binary: %w", err)
	}
	// Try to remove the old binary immediately. This will fail if Windows
	// still has a file handle open, which is expected; it can be cleaned up
	// on the next upgrade or left as-is.
	_ = os.Remove(oldPath)
	return nil
}

// downloadTo streams url into dst, returning an error on HTTP failures.
func downloadTo(url string, dst *os.File) error {
	resp, err := http.Get(url) //nolint:noctx
	if err != nil {
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: HTTP %d", url, resp.StatusCode)
	}
	if _, err := io.Copy(dst, resp.Body); err != nil {
		return fmt.Errorf("writing download: %w", err)
	}
	return nil
}

// sha256HexLen is the length of a SHA-256 digest in lowercase hex.
const sha256HexLen = 64

// sumClient fetches the checksum sidecar. Bounded so a stalled server
// cannot wedge an upgrade at the verification gate.
var sumClient = &http.Client{Timeout: httpTimeout}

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

// verifyChecksum fetches the .sha256 sidecar from sumURL and checks it
// against the file at path.
//
// It FAILS CLOSED. A nil return means verification positively succeeded;
// every other outcome — sidecar missing, unreachable, unreadable, empty,
// malformed, or mismatched — is an error, and the caller must not install.
//
// This used to return nil when the sidecar was absent or unreadable, and
// its caller downgraded even a genuine mismatch to a warning and installed
// anyway. Since cux replaces its own executable, that made a tampered or
// truncated release asset arbitrary code execution.
func verifyChecksum(path, sumURL string) error {
	// The sidecar fetch is now a mandatory gate, so it must not be able to
	// hang cux upgrade indefinitely. downloadTo deliberately keeps the
	// default client: the binary is megabytes and this timeout is tuned
	// for a few hundred bytes of sidecar.
	resp, err := sumClient.Get(sumURL) //nolint:noctx
	if err != nil {
		return fmt.Errorf("fetching checksum: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetching checksum: HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return fmt.Errorf("reading checksum: %w", err)
	}
	want, err := parseChecksumSidecar(string(body))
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
