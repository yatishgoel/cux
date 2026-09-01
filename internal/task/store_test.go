package task

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// §12 inherits Phase 13's durability rules, including the one that
// matters most: a store cux cannot read is REPORTED, never replaced.
//
// The stakes are higher here than for memory. A task store holds who
// owns what, and silently starting over would present every claimed
// task as free -- so a corrupt file would not lose information, it
// would hand live work to whoever asked next.
func TestACorruptTaskStoreIsReportedAndLeftAlone(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	created := mustCreate(t, s, "the only record of who owns this")
	if _, err := s.Claim(created.ID, created.Version, owner(provider.Claude, "c1")); err != nil {
		t.Fatal(err)
	}

	truncated := []byte(`{"version":1,"tasks":[{"id":"t-01`)
	if err := os.WriteFile(s.file, truncated, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a truncated task store did not report corruption: %v", err)
	}
	after, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatalf("the corrupt file is gone: %v", err)
	}
	if string(after) != string(truncated) {
		t.Errorf("the corrupt file was modified:\n  was: %s\n  now: %s", truncated, after)
	}
	// And a write must refuse too, or "left alone" lasts until the next
	// claim -- which would then present every owned task as free.
	if _, err := s.Create(Task{Title: "something new"}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a write onto a corrupt task store did not refuse: %v", err)
	}
}

func TestATaskStoreFromANewerCuxIsRefused(t *testing.T) {
	isolate(t)
	s := openStore(t, projA)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	future := []byte(`{"version":99,"tasks":[]}`)
	if err := os.WriteFile(s.file, future, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Read()
	if !errors.Is(err, ErrVersion) {
		t.Fatalf("a version-99 task store was accepted: %v", err)
	}
	if !strings.Contains(err.Error(), "99") {
		t.Errorf("the error does not say what version it found: %v", err)
	}
	if _, err := s.Create(Task{Title: "x"}); !errors.Is(err, ErrVersion) {
		t.Errorf("a write onto a future store did not refuse: %v", err)
	}
	after, _ := os.ReadFile(s.file)
	if string(after) != string(future) {
		t.Errorf("the future store was overwritten:\n%s", after)
	}
}

// The two contradictions a stored task must never hold.
//
// Both are refused by check, which every mutation runs. Tested through
// mutate rather than through the public operations, because the public
// ones refuse earlier -- and that earlier refusal is the layer that
// masks this one. A store file edited by hand, or a future operation
// that forgets, meets check and nothing else.
func TestAStoredTaskCannotContradictItself(t *testing.T) {
	isolate(t)

	t.Run("blocked with no reason", func(t *testing.T) {
		s := openStore(t, projA)
		created := mustCreate(t, s, "task")
		held, _ := s.Claim(created.ID, created.Version, owner(provider.Claude, "c1"))
		_, err := s.mutate(created.ID, held.Version, func(_ *Doc, tk *Task) error {
			tk.State = StateBlocked
			tk.Blocker = BlockNone
			return nil
		})
		if err == nil {
			t.Error("a task was stored as blocked with no typed reason; orchestration " +
				"branches on the blocker, so this state is one nothing can act on")
		}
	})

	t.Run("owned state with no owner", func(t *testing.T) {
		s := openStore(t, projA)
		created := mustCreate(t, s, "task")
		held, _ := s.Claim(created.ID, created.Version, owner(provider.Claude, "c1"))
		_, err := s.mutate(created.ID, held.Version, func(_ *Doc, tk *Task) error {
			tk.Owner = Owner{}
			tk.State = StateRunning
			return nil
		})
		if err == nil {
			t.Error("a task was stored as running with nobody owning it. A second " +
				"session reading that finds a task in progress and free at the same " +
				"time, which is the collision this package exists to prevent.")
		}
	})
}
