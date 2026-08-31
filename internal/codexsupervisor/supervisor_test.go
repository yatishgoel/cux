package codexsupervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
)

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
	t.Setenv(ownership.EnvDomain, filepath.Join(home, "ownership"))
	return home
}

func addSlot(t *testing.T, n int, c codexstore.Custody) codexstore.Slot {
	t.Helper()
	sl := codexstore.Slot{
		Slot: n, AccountID: "acct-1", WorkspaceID: "ws-1",
		Email: "person@example.test", Home: "01-person",
		AddedAt: time.Now().UTC(), Custody: c,
	}
	if err := codexstore.Mutate(func(s *codexstore.Store) error { return s.Add(sl) }); err != nil {
		t.Fatal(err)
	}
	// The home has to exist: Codex's own find_codex_home requires it,
	// and the supervisor checks before starting anything so the failure
	// is cux's with cux's message.
	home, err := sl.HomePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return sl
}

func heldCustody() codexstore.Custody {
	return codexstore.Custody{
		Captured: true, IdentityVerified: true,
		Origin: codexstore.OriginCopiedNative, Authority: codexstore.AuthorityNativeHome,
		VerifiedAt: time.Now().UTC(),
	}
}

func activeCustody() codexstore.Custody {
	return codexstore.Custody{
		Captured: true, IdentityVerified: true,
		Origin: codexstore.OriginLoggedInSlot, Authority: codexstore.AuthorityCodexInSlot,
		VerifiedAt: time.Now().UTC(),
	}
}

// A supervisor refuses a HELD slot.
//
// A held slot holds a COPY of a native credential and the native
// ~/.codex owns it. Running an authenticated runtime against it is the
// Phase 9 hazard reached from a new direction, and the refusal happens
// before anything is started.
func TestASupervisorRefusesAHeldSlot(t *testing.T) {
	isolate(t)
	addSlot(t, 1, heldCustody())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Start(ctx, Options{Slot: 1, Exe: "/nonexistent"})
	if !errors.Is(err, ErrSlotNotActive) {
		t.Fatalf("Start on a held slot = %v, want ErrSlotNotActive", err)
	}
	// The message says what to do about it rather than only what went
	// wrong: a refusal a user cannot act on is a refusal they will work
	// around.
	if got := err.Error(); got == "" {
		t.Error("no reason given")
	}
}

// A supervisor names no default slot.
func TestASupervisorHasNoDefaultSlot(t *testing.T) {
	isolate(t)
	addSlot(t, 1, activeCustody())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, n := range []int{0, -1} {
		if _, err := Start(ctx, Options{Slot: n, Exe: "/nonexistent"}); !errors.Is(err, ErrSlotNotActive) {
			t.Errorf("Start(slot %d) = %v", n, err)
		}
	}
	// And a slot that is not in the store.
	if _, err := Start(ctx, Options{Slot: 9, Exe: "/nonexistent"}); !errors.Is(err, ErrSlotNotActive) {
		t.Errorf("Start(slot 9) = %v", err)
	}
}

// A supervisor refuses a slot another cux root claims.
//
// Two cux installations running a runtime for one account is two
// writers of one rotating credential -- the catastrophe Phase 7.5 was
// built to prevent, reached from a direction that did not exist then
// because there were no runtimes.
func TestASupervisorRefusesASlotAnotherRootOwns(t *testing.T) {
	isolate(t)
	sl := addSlot(t, 1, activeCustody())

	// A claim from somewhere else entirely.
	foreign := ownership.ClaimFor(sl.Ref(), "/somebody/elses/cux", 1)
	if err := ownership.Reserve(foreign, nil); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Start(ctx, Options{Slot: 1, Exe: "/nonexistent"})
	if !errors.Is(err, ErrNotOwned) {
		t.Fatalf("Start on a foreign-owned slot = %v, want ErrNotOwned", err)
	}
}

// An active slot owned by this root gets past the checks.
//
// The paired half: "it refuses" alone would be true of a Start that
// never works. It fails on the BINARY here, which is the next thing
// after the checks this test is about.
func TestAnActiveSlotOwnedHereGetsPastTheChecks(t *testing.T) {
	isolate(t)
	addSlot(t, 1, activeCustody())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Start(ctx, Options{Slot: 1, Exe: "/nonexistent-binary"})
	if errors.Is(err, ErrSlotNotActive) || errors.Is(err, ErrNotOwned) {
		t.Fatalf("an active, owned slot was refused by the slot checks: %v", err)
	}
	if err == nil {
		t.Fatal("Start succeeded with a nonexistent binary")
	}
}
