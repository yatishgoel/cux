package atomicfile

import (
	"errors"
	"syscall"
)

// Windows error codes for a file that another handle has open without
// FILE_SHARE_DELETE. os.ReadFile opens with FILE_SHARE_READ|WRITE only,
// so a concurrent reader can make a replace-rename fail this way.
const (
	errorSharingViolation syscall.Errno = 32
	errorAccessDenied     syscall.Errno = 5
)

// isSharingViolation reports whether err is a transient Windows sharing
// conflict worth retrying.
func isSharingViolation(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	return errno == errorSharingViolation || errno == errorAccessDenied
}
