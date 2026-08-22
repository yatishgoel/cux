package registry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
)

func isolate(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Cleanup(func() { SetProvider(provider.Unknown) })
}

func readSelf(t *testing.T) Entry {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(paths.RuntimeDir(), "sessions", strconv.Itoa(os.Getpid())+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var e Entry
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// DISPATCH-006: a session entry records which provider it belongs to.
//
// A session id is only meaningful alongside its provider: two providers
// mint ids independently and nothing stops the strings colliding, so
// "session abc" is not an answer to "which session" until it says whose.
//
// This test exists because the first version of this row cited a test in
// another package about another type, which never touched the registry —
// so deleting the stamp entirely left the whole suite green. Both
// independent reviewers found it.
func TestSessionEntryRecordsItsProvider(t *testing.T) {
	isolate(t)

	SetProvider(provider.Claude)
	UpdateSelf(func(e *Entry) { e.State = StateRunning })

	got := readSelf(t)
	if got.Provider != provider.Claude {
		t.Fatalf("Provider = %q, want claude — a session entry with no provider cannot be attributed", got.Provider)
	}
	if got.State != StateRunning {
		t.Errorf("State = %q; the mutation was lost", got.State)
	}
}

// DISPATCH-007: the provider survives every later write.
//
// UpdateSelf rebuilds a fresh Entry whenever its read fails, so a stamp
// applied at one call site and carried by read-modify-write is lost
// permanently on the first transient read error — and every later
// heartbeat then writes it empty. The provider does not change during a
// process's life, so it is applied on each write rather than carried.
func TestProviderSurvivesLaterHeartbeatsAndALostEntry(t *testing.T) {
	isolate(t)
	SetProvider(provider.Claude)
	UpdateSelf(func(e *Entry) { e.State = StateRunning })

	// A heartbeat that mutates nothing — the shape the wrapper uses most.
	UpdateSelf(func(e *Entry) {})
	if got := readSelf(t).Provider; got != provider.Claude {
		t.Fatalf("Provider = %q after a no-op heartbeat", got)
	}

	// The entry disappearing mid-session is exactly the case that used to
	// drop it: the next write starts from a fresh Entry.
	if err := os.Remove(filepath.Join(paths.RuntimeDir(), "sessions", strconv.Itoa(os.Getpid())+".json")); err != nil {
		t.Fatal(err)
	}
	UpdateSelf(func(e *Entry) { e.State = StateSwapping })
	got := readSelf(t)
	if got.Provider != provider.Claude {
		t.Fatalf("Provider = %q after the entry was rebuilt from scratch", got.Provider)
	}
	if got.State != StateSwapping {
		t.Errorf("State = %q", got.State)
	}
}

// DISPATCH-008: an entry written before this field existed reads as no
// provider, not as Claude.
//
// The correct interpretation of an empty stored provider IS Claude —
// every entry predating the field was written by a cux that could only
// run Claude — but that is a decision for whoever reads it, made
// explicitly, in the same way `store.Account.Ref` makes it. Decoding
// must not make it silently.
func TestLegacyEntryHasNoProviderRatherThanClaude(t *testing.T) {
	isolate(t)

	var e Entry
	if err := json.Unmarshal([]byte(`{"pid":1,"cwd":"/tmp","state":"running"}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.Provider != provider.Unknown {
		t.Fatalf("Provider = %q for an entry with no provider field", e.Provider)
	}
	if e.Provider == provider.Claude {
		t.Fatal("an entry with no provider decoded as Claude")
	}
	if e.Provider.Known() {
		t.Error("an absent provider reports itself known")
	}
}
