//go:build !windows

package atomicfile

// isSharingViolation reports whether err is a Windows sharing violation.
//
// Always false off Windows: POSIX rename cannot be blocked by a reader
// holding the destination open, so there is nothing to retry.
func isSharingViolation(error) bool { return false }
