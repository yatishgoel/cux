package atomicfile

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The rename's directory entry is committed, not just the file's bytes.
//
// #123: fsync on the file makes the contents durable and says nothing
// about the name pointing at them, so a crash can leave the destination
// holding the previous document while the caller was told the write
// succeeded. For the ownership registry that is a lost record of who
// owns a rotating credential, and the next capture would see no owner
// and make a second one.
//
// Asserted through a seam because fsync leaves no observable trace: a
// call that happened and one that did not look identical from outside,
// so without this the fix is deletable with the suite still green.
func TestTheDirectoryEntryIsSyncedAfterTheRename(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state.json")

	var synced []string
	old := syncDirFn
	syncDirFn = func(d string) error {
		synced = append(synced, d)
		return old(d)
	}
	t.Cleanup(func() { syncDirFn = old })

	if err := Write(target, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 {
		t.Fatalf("the destination directory was synced %d times, want once", len(synced))
	}
	if synced[0] != dir {
		t.Errorf("synced %q, want the destination's own directory %q", synced[0], dir)
	}
}

// A failed directory sync is reported, not swallowed.
//
// Returning nil there would be a lie about the one property this
// package exists to provide: the caller would be told the write is
// durable when its name is not.
func TestAFailedDirectorySyncFailsTheWrite(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state.json")

	old := syncDirFn
	syncDirFn = func(string) error { return os.ErrPermission }
	t.Cleanup(func() { syncDirFn = old })

	if err := Write(target, []byte("x"), 0o600); err == nil {
		t.Fatal("a failed directory sync was reported as a successful write")
	}
}

// The contract the package doc states: a reader sees the old content or
// the new content, never a partial write, and the mode is right at the
// destination rather than set afterwards.
func TestAWriteReplacesTheWholeFileAtTheRightMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "state.json")

	if err := os.WriteFile(target, []byte("the old, much longer content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(target, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new" {
		t.Errorf("content = %q, want the new content with no remnant of the old", got)
	}
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600", fi.Mode().Perm())
	}

	// And no temp file is left behind under any name.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries, want only the destination", len(entries))
	}
}

// A missing destination directory is an error rather than something
// this package creates: the caller sets up directories with the modes
// they need, and a credential home created at a default mode here is
// exactly the kind of thing nobody would notice.
func TestWriteRefusesAMissingDirectory(t *testing.T) {
	if err := Write(filepath.Join(t.TempDir(), "nope", "f"), []byte("x"), 0o600); err == nil {
		t.Fatal("a write into a missing directory succeeded")
	}
}
