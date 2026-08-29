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

// What resume and fork actually do against a real 0.146 server with a
// fixture home.
//
// The brief's question is whether either needs authentication. This
// cannot be answered by reading the schema, and guessing is exactly
// what the phase forbids — so the request goes out against a real
// server with an EMPTY home and the error is recorded.
//
// A fixture home has no threads, so both must fail. What matters is
// HOW: "no such thread" means the operation is local and the identifier
// was simply wrong; anything about authentication or a login would mean
// the boundary is closer than the classification assumes.
func TestWhatResumeAndForkDoWithoutAuthentication(t *testing.T) {
	exe := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if exe == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := codexruntime.Start(ctx, codexruntime.Config{
		Exe: exe, Home: home,
		// FixtureHome: no credential exists, so these are safe to send.
		HomeKind:  codexruntime.FixtureHome,
		Transport: codexruntime.Stdio, ClientName: "cux-8e-test",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	missing := provider.SessionRef{Provider: provider.Codex, ID: "019400f0-dead-7000-8000-000000000000"}

	_, resumeErr := Resume(ctx, rt.Client(), missing)
	if resumeErr == nil {
		t.Fatal("resuming a thread that does not exist succeeded")
	}
	t.Logf("thread/resume on an absent thread, unauthenticated: %v", resumeErr)

	_, _, forkErr := Fork(ctx, rt.Client(), missing)
	if forkErr == nil {
		t.Fatal("forking a thread that does not exist succeeded")
	}
	t.Logf("thread/fork on an absent thread, unauthenticated: %v", forkErr)

	// The boundary check: neither may report an AUTH problem, because
	// that would mean the operation authenticates and the
	// classification is too permissive.
	for name, err := range map[string]error{"resume": resumeErr, "fork": forkErr} {
		low := strings.ToLower(err.Error())
		for _, bad := range []string{"unauthorized", "401", "not logged in", "login", "auth"} {
			if strings.Contains(low, bad) {
				t.Errorf("%s reports an authentication problem (%q); it may authenticate, and the classification needs revisiting", name, err)
			}
		}
	}

	// And nothing created a credential.
	if _, err := os.Stat(filepath.Join(home, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("resume/fork created an auth.json: %v", err)
	}
}

// Interrupt against a real server with no active turn.
//
// Fixture-level protocol characterization does not need a real turn,
// and the phase forbids fabricating one. What a real server says about
// interrupting a turn that is not running is still worth recording.
func TestInterruptWithNoActiveTurnAgainstARealServer(t *testing.T) {
	exe := strings.TrimSpace(os.Getenv("CUX_TEST_CODEX_BIN"))
	if exe == "" {
		t.Skip("set CUX_TEST_CODEX_BIN to the REAL Codex binary")
	}
	home := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rt, err := codexruntime.Start(ctx, codexruntime.Config{
		Exe: exe, Home: home, HomeKind: codexruntime.FixtureHome,
		Transport: codexruntime.Stdio, ClientName: "cux-8f-test",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop() //nolint:errcheck

	err = Interrupt(ctx, rt.Client(),
		provider.SessionRef{Provider: provider.Codex, ID: "019400f0-dead-7000-8000-000000000000"},
		"019400f0-dead-7000-8000-000000000001")
	if err == nil {
		t.Fatal("interrupting a turn that does not exist succeeded")
	}
	t.Logf("turn/interrupt with no active turn, unauthenticated: %v", err)
	if strings.Contains(err.Error(), "eyJ") {
		t.Errorf("the error carries token-shaped material: %v", err)
	}
}
