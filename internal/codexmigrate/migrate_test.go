package codexmigrate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tid = "01a05643-f6e6-7201-bdb4-1eec5317876f"

func rolloutName(id string) string {
	return "rollout-2026-08-31T10-51-29-" + id + ".jsonl"
}

// srcHome builds a home holding one thread plus everything that must
// never leave it.
func srcHome(t *testing.T) (home, rollout string) {
	t.Helper()
	home = t.TempDir()
	day := filepath.Join(home, "sessions", "2026", "08", "31")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout = filepath.Join(day, rolloutName(tid))
	if err := os.WriteFile(rollout, []byte(`{"type":"session_meta"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The things a directory copy would take along.
	for name, body := range map[string]string{
		"auth.json":         `{"tokens":{"refresh_token":"THE-SECRET"}}`,
		".credentials.json": `{"secret":true}`,
		"config.toml":       "model = \"gpt\"\n",
		"state_5.sqlite":    "SQLite format 3\x00",
		"installation_id":   "abc",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, rollout
}

// AUTH NEVER MOVES. This is the hard architecture rule.
//
// Two homes holding one credential is two writers of one rotating
// refresh token -- the catastrophe every phase since 7.5 has been built
// against. A directory copy would "work" and would do exactly that.
func TestAuthStateCanNeverBeMigrated(t *testing.T) {
	for _, name := range []string{
		"auth.json", ".credentials.json", "config.toml", "accounts.json",
		"state_5.sqlite", "state_5.sqlite-wal", "goals_1.sqlite", "logs_2.sqlite",
		"installation_id", "id_rsa.pem", "session.key", "bearer.token",
	} {
		if err := Permitted("/some/home/" + name); err == nil {
			t.Errorf("%s was permitted to migrate", name)
		} else if !errors.Is(err, ErrRefusedContent) && !errors.Is(err, ErrNotAThread) {
			t.Errorf("%s refused for the wrong reason: %v", name, err)
		}
	}
	// And a credential wearing a rollout's name is still refused --
	// checked by NAME, so the deny-list wins over the allow-list.
	if err := Permitted("/home/sessions/2026/08/31/auth.json"); !errors.Is(err, ErrRefusedContent) {
		t.Errorf("auth.json inside a sessions tree = %v", err)
	}
}

// Only a rollout may migrate.
func TestOnlyARolloutMayMigrate(t *testing.T) {
	if err := Permitted("/h/sessions/2026/08/31/" + rolloutName(tid)); err != nil {
		t.Errorf("a rollout was refused: %v", err)
	}
	for _, name := range []string{"notes.txt", "rollout-x.json", "prefix-rollout-y.jsonl", "history.jsonl"} {
		if err := Permitted("/h/" + name); !errors.Is(err, ErrNotAThread) && !errors.Is(err, ErrRefusedContent) {
			t.Errorf("%s = %v, want a refusal", name, err)
		}
	}
}

// A migration moves exactly one file, and the destination gets nothing
// else.
func TestAMigrationMovesExactlyOneFile(t *testing.T) {
	home, rollout := srcHome(t)
	dest := t.TempDir()

	plan, err := PlanThread(tid, rollout, dest)
	if err != nil {
		t.Fatalf("PlanThread: %v", err)
	}
	if err := Apply(plan); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// The rollout arrived, in the layout the destination's scanner
	// expects.
	want := filepath.Join(dest, "sessions", "2026", "08", "31", rolloutName(tid))
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("the rollout did not arrive at %s: %v", want, err)
	}

	// And NOTHING else did. Walked, so a file nobody thought of is
	// caught too.
	var extra []string
	_ = filepath.Walk(dest, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if p != want {
			extra = append(extra, p)
		}
		return nil
	})
	if len(extra) > 0 {
		t.Errorf("the migration also created %v", extra)
	}
	// The source is untouched: copy, never move, so a destination that
	// turns out not to work has stranded nobody.
	if _, err := os.Stat(rollout); err != nil {
		t.Errorf("the source rollout was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "auth.json")); err != nil {
		t.Errorf("the source auth.json was disturbed: %v", err)
	}
}

// No secret reaches the destination, checked by content.
//
// The name checks above are the mechanism; this is the property. If a
// future migration grew a second file, this fails.
func TestNoSecretReachesTheDestination(t *testing.T) {
	_, rollout := srcHome(t)
	dest := t.TempDir()

	plan, err := PlanThread(tid, rollout, dest)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(plan); err != nil {
		t.Fatal(err)
	}
	_ = filepath.Walk(dest, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		b, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}
		if strings.Contains(string(b), "THE-SECRET") {
			t.Errorf("%s carries credential material", p)
		}
		return nil
	})
}

// The plan refuses a rollout that is not the thread asked for.
func TestAPlanRefusesTheWrongThread(t *testing.T) {
	_, rollout := srcHome(t)
	if _, err := PlanThread("01a00000-0000-0000-0000-000000000000", rollout, t.TempDir()); !errors.Is(err, ErrNotAThread) {
		t.Errorf("a rollout for another thread was planned: %v", err)
	}
}

// A symlink is refused: it would have the copy read whatever it points
// at, which is how auth.json leaves a home under a rollout's name.
func TestASymlinkedRolloutIsRefused(t *testing.T) {
	home, _ := srcHome(t)
	day := filepath.Join(home, "sessions", "2026", "08", "31")
	link := filepath.Join(day, rolloutName("01a00000-1111-2222-3333-444444444444"))
	if err := os.Symlink(filepath.Join(home, "auth.json"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := PlanThread("01a00000-1111-2222-3333-444444444444", link, t.TempDir())
	if !errors.Is(err, ErrRefusedContent) {
		t.Errorf("a symlinked rollout was planned: %v", err)
	}
}

// An existing destination thread is never overwritten.
func TestAnExistingDestinationThreadIsNotOverwritten(t *testing.T) {
	_, rollout := srcHome(t)
	dest := t.TempDir()
	plan, err := PlanThread(tid, rollout, dest)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(plan); err != nil {
		t.Fatal(err)
	}
	// Second time: refused rather than replacing a conversation nobody
	// asked about.
	if err := Apply(plan); err == nil {
		t.Error("a second migration overwrote the destination thread")
	}
}

// A failed copy leaves no half file for the destination to index.
func TestAFailedCopyLeavesNoPartialThread(t *testing.T) {
	_, rollout := srcHome(t)
	dest := t.TempDir()
	plan, err := PlanThread(tid, rollout, dest)
	if err != nil {
		t.Fatal(err)
	}
	// Make the source unreadable after planning.
	if err := os.Remove(rollout); err != nil {
		t.Fatal(err)
	}
	if err := Apply(plan); err == nil {
		t.Fatal("Apply succeeded with no source")
	}
	var found []string
	_ = filepath.Walk(dest, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			found = append(found, filepath.Base(p))
		}
		return nil
	})
	for _, f := range found {
		if !strings.HasPrefix(f, ".migrating-") {
			t.Errorf("a failed migration left %s", f)
		} else {
			t.Errorf("a temporary file survived: %s", f)
		}
	}
}
