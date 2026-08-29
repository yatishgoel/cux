package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/codexcapture"
	"github.com/yatishgoel/cux/internal/codexslots"
)

// fingerprint hashes a whole tree: every file's CONTENT, plus each
// entry's mode and each directory's own modification time.
//
// The directory mtimes matter as much as the contents. The kernel bumps
// a directory's mtime when an entry is created OR unlinked, so a
// create-then-delete that leaves no trace in any file still shows here —
// which is precisely the shape of a capture that wrote into the native
// home and tidied up after itself.
//
// Content hashes, not sizes: a rotated refresh token is the same length
// as the one it replaced, so a size-and-mtime comparison would call the
// worst possible mutation unchanged.
func fingerprint(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			lines = append(lines, fmt.Sprintf("d %s mode=%o mtime=%d", rel, fi.Mode().Perm(), fi.ModTime().UnixNano()))
			return nil
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			target, _ := os.Readlink(p)
			lines = append(lines, fmt.Sprintf("l %s -> %s", rel, target))
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		lines = append(lines, fmt.Sprintf("f %s mode=%o sha=%s", rel, fi.Mode().Perm(), hex.EncodeToString(sum[:])))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// The native Codex home is never cux's to write.
//
// #117 asks for this proven by HASHING rather than by reading the code,
// and the distinction is the point: reading proves that the calls I
// know about do not write, and hashing proves that nothing does —
// including a call I did not think to look at, and including a write
// that was undone before it was noticed.
//
// The whole Phase 7 lifecycle runs between the two fingerprints:
// capture, list, alias, remove, and a second capture afterwards to show
// the removal did not leave the native home in a state the next capture
// then repairs.
func TestNoPhase7OperationTouchesTheNativeCodexHome(t *testing.T) {
	isolate(t)
	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	before := fingerprint(t, native)

	res, err := codexcapture.Capture(t.Context(), codexcapture.Options{Alias: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := codexslots.List(); err != nil {
		t.Fatal(err)
	}
	if err := codexslots.SetAlias(res.Slot.Slot, "renamed"); err != nil {
		t.Fatal(err)
	}
	if err := codexslots.SetAlias(res.Slot.Slot, ""); err != nil {
		t.Fatal(err)
	}
	// A refused capture too: the failure paths are where a rollback
	// deletes the wrong thing.
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err == nil {
		t.Fatal("a duplicate capture succeeded")
	}
	if _, err := codexslots.Remove(res.Slot.Slot, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatalf("re-capturing after a removal: %v", err)
	}

	if after := fingerprint(t, native); after != before {
		t.Errorf("the native Codex home changed:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
}

// And the credential itself, byte for byte, stated separately.
//
// The tree fingerprint above would catch this too. It is asserted on
// its own because it is the single fact the whole phase rests on, and a
// failure message naming auth.json is worth more than one naming a
// diff.
func TestTheNativeAuthFileIsByteIdenticalAfterACapture(t *testing.T) {
	isolate(t)
	native := nativeLogin(t, "user-abc", "ws-1", "person@example.test")
	path := filepath.Join(native, "auth.json")

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantMode, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the native login is gone after a capture: %v", err)
	}
	if string(got) != string(want) {
		t.Error("the native login's contents changed")
	}
	gotMode, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if gotMode.Mode() != wantMode.Mode() {
		t.Errorf("the native login's mode changed from %o to %o", wantMode.Mode(), gotMode.Mode())
	}
	if !gotMode.ModTime().Equal(wantMode.ModTime()) {
		t.Error("the native login was rewritten with identical contents")
	}
}
