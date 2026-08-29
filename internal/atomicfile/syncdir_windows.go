//go:build windows

package atomicfile

// syncDir is a no-op on Windows.
//
// Windows has no directory handle you can flush the way POSIX fsync(2)
// flushes one: CreateFile on a directory needs
// FILE_FLAG_BACKUP_SEMANTICS, and FlushFileBuffers on the result is not
// documented to commit the containing directory's metadata. MoveFileEx
// with MOVEFILE_WRITE_THROUGH is the closest equivalent and is a
// property of the rename call, not a separate step.
//
// Stated rather than silently skipped, because a reader of the POSIX
// side is entitled to know this platform does not get the same
// guarantee.
func syncDir(string) error { return nil }
