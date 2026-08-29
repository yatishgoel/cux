//go:build !windows

package atomicfile

import "os"

// syncDir commits the directory ENTRY the rename created.
//
// fsync on the file makes its contents durable; it says nothing about
// the name pointing at them. On a crash the two can land separately, so
// a file whose bytes are safely on disk can still be missing its
// directory entry — the rename is lost and the destination reverts to
// whatever it held before, or to nothing.
//
// That is not a theoretical ordering. It is how cux's account store,
// its usage cache, and now its ownership registry can each come back
// after a power loss holding the previous document while the caller was
// told the write succeeded. For the ownership registry it is the worst
// of the three: a lost claim is a lost record of who owns a rotating
// credential, and the next capture would see no owner and make a second
// one.
//
// Opening a directory read-only and fsyncing it is the portable POSIX
// way to do this. Errors are returned rather than ignored — a failed
// directory sync means the caller's write is not durable, and reporting
// success would be a lie about the one property this package exists
// to provide.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
