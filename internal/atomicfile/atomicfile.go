// Package atomicfile writes files in a way that survives crashes and
// concurrent readers. The contract: a reader either sees the old content
// or the new content, never a partial write.
//
// Approach: write to a temp file in the same directory, fsync it,
// rename over the destination, then fsync the directory. Same-directory
// rename is atomic on every filesystem cux targets. fsync before rename
// means a power loss after the rename leaves the new content fully on
// disk, not zero-length; fsync of the directory afterwards means the
// NAME survives too, which the file's own fsync does not promise (#123).
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// syncDirFn is syncDir behind a seam.
//
// fsync leaves no observable trace, so a test cannot tell a call that
// happened from one that did not — which means the fix for #123 would
// be deletable with the suite still green. The seam is the only way to
// assert that the directory sync is actually reached, and with which
// directory.
var syncDirFn = syncDir

// Write writes data to path with the given mode, atomically.
//
// The temp file is created in the same directory as the destination so
// the rename stays on the same filesystem. If the destination directory
// does not exist, Write returns an error rather than creating it — the
// caller is expected to set up directories explicitly with the right
// permissions.
func Write(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("atomicfile: parent dir not ready: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".cux-tmp-*")
	if err != nil {
		return fmt.Errorf("atomicfile: create temp: %w", err)
	}
	tmpName := tmp.Name()

	// Best-effort cleanup. After a successful rename, removing tmpName
	// is a no-op (it no longer exists under that name); after a failure
	// it's the right thing to do.
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("atomicfile: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("atomicfile: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("atomicfile: close: %w", err)
	}
	// Set perms before rename so the file is never visible at the
	// destination with the temp file's default mode.
	if err := os.Chmod(tmpName, mode); err != nil {
		cleanup()
		return fmt.Errorf("atomicfile: chmod: %w", err)
	}
	if err := renameWithRetry(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("atomicfile: rename: %w", err)
	}
	// And the directory entry the rename created. Without this the
	// contents are durable and the NAME is not, so a crash can leave the
	// destination holding the previous document while the caller was
	// told the write succeeded (#123). No cleanup here: the rename
	// already happened, so removing the temp name would do nothing and
	// the new content is in place either way.
	if err := syncDirFn(dir); err != nil {
		return fmt.Errorf("atomicfile: sync dir: %w", err)
	}
	return nil
}

// renameRetries and renameBackoff bound the Windows sharing-violation
// retry below.
const (
	renameRetries = 4
	renameBackoff = 15 * time.Millisecond
)

// renameWithRetry replaces dst with src, retrying briefly on Windows.
//
// On Unix the rename is atomic and a concurrent reader cannot block it,
// so this is a single call. On Windows os.ReadFile opens without
// FILE_SHARE_DELETE, so a reader holding the destination open makes
// MoveFileEx fail with a sharing violation. Readers here are short —
// history.Tail runs at every turn boundary — so a few tens of
// milliseconds of backoff clears it.
//
// The Go toolchain ships cmd/internal/robustio for exactly this; that
// package is not importable, so this is the same idea at the one call
// site that needs it.
func renameWithRetry(src, dst string) error {
	var err error
	for attempt := 0; attempt < renameRetries; attempt++ {
		if err = os.Rename(src, dst); err == nil || !isSharingViolation(err) {
			return err
		}
		time.Sleep(time.Duration(attempt+1) * renameBackoff)
	}
	return err
}
