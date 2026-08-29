package codexthreads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexruntime"
	"github.com/yatishgoel/cux/internal/provider"
)

// thread/list answers through a persistent connection.
//
// Phase 8A recorded it as hanging. It was not: the ad-hoc shell probe
// fed requests from a file, so stdin reached EOF and the app-server
// exited before answering. Through cux's own client -- which holds the
// pipe open -- it answers immediately, and the earlier note was a
// property of the harness rather than of Codex.
//
// LEVEL 1: real binary, fixture home, no authentication, no model turn.
func TestThreadListAnswersThroughAPersistentConnection(t *testing.T) {
	exe := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if exe == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary (not the PATH shim)")
	}
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := codexruntime.Start(ctx, codexruntime.Config{
		Exe: exe, Home: home, HomeKind: codexruntime.FixtureHome,
		Transport: codexruntime.Stdio, ClientName: "cux-8d-test",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	page, err := ListWithLoaded(ctx, rt.Client(), ListOptions{})
	if err != nil {
		t.Fatalf("thread/list against the real binary: %v", err)
	}
	// A fresh home has no threads. The assertion is that the call
	// ANSWERED -- an empty list is the correct answer and the thing 8A
	// could not obtain.
	if page.Threads == nil {
		t.Error("the listing returned a nil slice rather than an empty one")
	}
	for _, th := range page.Threads {
		if th.Ref.Provider == "" || th.Ref.ID == "" {
			t.Errorf("a real thread came back unqualified: %+v", th.Ref)
		}
	}

	// And no credential was created by any of it.
	if _, err := os.Stat(filepath.Join(home, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("listing threads created an auth.json: %v", err)
	}
}

// Reading a thread that does not exist is an error, not an empty
// Thread.
func TestReadingAnAbsentThreadIsAnError(t *testing.T) {
	exe := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if exe == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := codexruntime.Start(ctx, codexruntime.Config{
		Exe: exe, Home: home, HomeKind: codexruntime.FixtureHome,
		Transport: codexruntime.Stdio, ClientName: "cux-8d-test",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	_, err = Read(ctx, rt.Client(), provider.SessionRef{Provider: provider.Codex, ID: "019400f0-dead-7000-8000-000000000000"})
	if err == nil {
		t.Fatal("reading a thread that does not exist succeeded")
	}
	// The error must not carry a credential or a token-shaped string.
	if strings.Contains(err.Error(), "eyJ") {
		t.Errorf("the error carries token-shaped material: %v", err)
	}
}
