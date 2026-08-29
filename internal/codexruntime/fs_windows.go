//go:build windows

package codexruntime

import "os"

// tightenDir is a no-op on Windows.
//
// There are no POSIX mode bits to set: access is governed by an ACL the
// directory inherits, which this package does not manage. Stated rather
// than silently skipped, so a reader of the Unix side knows this
// platform does not get the same guarantee.
func tightenDir(string) error { return nil }

// fileIdentity has no device/inode pair on Windows.
//
// Returning ok=false means removeOwnSocket declines to remove anything,
// which is the safe direction: cux cannot prove a file is the one it
// created, so it leaves it. Windows does not use the unix transport
// anyway.
func fileIdentity(os.FileInfo) (dev, ino uint64, ok bool) { return 0, 0, false }
