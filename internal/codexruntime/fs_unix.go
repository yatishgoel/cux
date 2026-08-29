//go:build !windows

package codexruntime

import (
	"fmt"
	"os"
	"syscall"
)

// tightenDir sets a directory to 0700 without following a symlink.
//
// Open-then-fchmod rather than os.Chmod, so the thing tightened is
// provably the thing that was checked: os.Chmod follows links, and a
// link planted between the check and the chmod would re-permission a
// directory cux does not own.
func tightenDir(p string) error {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("codexruntime: cannot open %s without following a link: %w", p, err)
	}
	defer f.Close() //nolint:errcheck
	if err := f.Chmod(0o700); err != nil {
		return fmt.Errorf("codexruntime: cannot secure %s: %w", p, err)
	}
	return nil
}

// fileIdentity returns the device and inode that identify a file.
func fileIdentity(fi os.FileInfo) (dev, ino uint64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true
}
