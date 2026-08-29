package codex

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// slotHome builds a complete Codex home for one account, with its own
// directory, its own identity and its own access token.
//
// Every field that could cross between accounts is different: the home
// path, the user id, the workspace id, the email and the bearer. A
// fixture that shared any of them would make a crossing test pass by
// coincidence.
func slotHome(t *testing.T, name, account, workspace, email, token string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	idToken := jwt(t, claims(map[string]any{
		"email": email,
		"auth": map[string]any{
			"chatgpt_user_id":    account,
			"chatgpt_account_id": workspace,
		},
	}))
	doc, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"access_token":  token,
			"refresh_token": "refresh-" + sentinel,
			"id_token":      idToken,
			"account_id":    workspace,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "auth.json"), string(doc))
	return dir
}

type slot struct {
	home, account, workspace, email, token string
}

// twoSlots is the multi-account world: two managed homes that share
// nothing.
func twoSlots(t *testing.T) (slot, slot) {
	t.Helper()
	// No ambient CODEX_HOME. If a resolver is ignored and the source
	// falls back to the machine's login, these tests must fail rather
	// than quietly read something else.
	t.Setenv(EnvHome, filepath.Join(t.TempDir(), "no-native-home"))

	a := slot{account: "user-aaa", workspace: "aaaaaaaa-1111-1111-1111-aaaaaaaaaaaa",
		email: "a@example.test", token: "access-token-for-A"}
	b := slot{account: "user-bbb", workspace: "bbbbbbbb-2222-2222-2222-bbbbbbbbbbbb",
		email: "b@example.test", token: "access-token-for-B"}
	a.home = slotHome(t, "01-a", a.account, a.workspace, a.email, a.token)
	b.home = slotHome(t, "02-b", b.account, b.workspace, b.email, b.token)
	return a, b
}

func (s slot) ref() provider.AccountRef {
	return provider.AccountRef{
		Provider: provider.Codex, AccountID: s.account,
		WorkspaceID: s.workspace, Email: s.email,
	}
}

// resolver maps accounts to homes the way cmd/cux's codexHomeFor does,
// without needing the store.
func resolver(slots ...slot) func(provider.AccountRef) (string, error) {
	return func(ref provider.AccountRef) (string, error) {
		for _, s := range slots {
			if s.account == ref.AccountID {
				return s.home, nil
			}
		}
		return "", errors.New("no such managed slot")
	}
}

// seen records what the endpoint was actually asked, per request, so a
// test can prove one account's credential never carried another's
// question.
type seen struct {
	auth      string
	workspace string
}

func recordingServer(t *testing.T, body string, status func(auth string) int) *[]seen {
	t.Helper()
	var got []seen
	usageServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, seen{
			auth:      r.Header.Get("Authorization"),
			workspace: r.Header.Get("Chatgpt-Account-Id"),
		})
		code := http.StatusOK
		if status != nil {
			code = status(r.Header.Get("Authorization"))
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
	return &got
}

// Two managed slots, each read from its own home with its own token.
func TestTwoManagedSlotsAreReadFromTheirOwnHomes(t *testing.T) {
	a, b := twoSlots(t)
	got := recordingServer(t, camelBody, nil)
	src := NewUsageSourceIn(resolver(a, b))

	for _, s := range []slot{a, b} {
		snap, err := src.Poll(provider.UsageRequest{Account: s.ref()})
		if err != nil {
			t.Fatalf("polling %s: %v", s.email, err)
		}
		if snap.Account.AccountID != s.account {
			t.Errorf("reading for %s came back as %s", s.account, snap.Account.AccountID)
		}
		if snap.Account.WorkspaceID != s.workspace {
			t.Errorf("%s got workspace %s", s.account, snap.Account.WorkspaceID)
		}
	}

	if len(*got) != 2 {
		t.Fatalf("the endpoint saw %d requests, want 2", len(*got))
	}
	// The credential and the workspace header both belong to the slot
	// they were asked for, and neither crossed.
	for i, s := range []slot{a, b} {
		if !strings.Contains((*got)[i].auth, s.token) {
			t.Errorf("request %d carried %q, want %s's token", i, (*got)[i].auth, s.email)
		}
		if (*got)[i].workspace != s.workspace {
			t.Errorf("request %d carried workspace %q, want %s's", i, (*got)[i].workspace, s.email)
		}
	}
	if (*got)[0].auth == (*got)[1].auth {
		t.Error("both requests carried the same credential")
	}
}

// The test that must FAIL if the wiring crosses.
//
// #116 asks for a test that deliberately swaps A's and B's tokens and
// therefore fails. Swapping the resolver's answers is that swap: it is
// exactly what a stale or misconfigured mapping does. The point is that
// the poll must be REFUSED rather than succeed with the wrong reading —
// a crossed poll that returned data would file B's usage under A's
// cache key, with no error anywhere.
//
// The identity is read from the credential actually loaded, so it
// cannot agree with the requested account by construction.
func TestASwappedResolverIsRefusedRatherThanCrossed(t *testing.T) {
	a, b := twoSlots(t)
	got := recordingServer(t, camelBody, nil)

	crossed := func(ref provider.AccountRef) (string, error) {
		switch ref.AccountID {
		case a.account:
			return b.home, nil // deliberately wrong
		case b.account:
			return a.home, nil
		}
		return "", errors.New("no such managed slot")
	}
	src := NewUsageSourceIn(crossed)

	for _, s := range []slot{a, b} {
		snap, err := src.Poll(provider.UsageRequest{Account: s.ref()})
		if !errors.Is(err, ErrWrongAccount) {
			t.Fatalf("polling %s through a crossed resolver = %v, want ErrWrongAccount", s.email, err)
		}
		if snap.Account.AccountID != "" {
			t.Errorf("a refused poll still returned an identity: %+v", snap.Account)
		}
	}
	// And nothing was asked of the endpoint at all: the refusal happens
	// before a credential is spent on a request.
	if len(*got) != 0 {
		t.Errorf("a crossed poll reached the network %d times", len(*got))
	}
}

// A 401 for one slot must not touch the other's reading.
func TestAnUnauthorizedSlotLeavesTheOtherIntact(t *testing.T) {
	a, b := twoSlots(t)
	recordingServer(t, camelBody, func(auth string) int {
		if strings.Contains(auth, a.token) {
			return http.StatusUnauthorized
		}
		return http.StatusOK
	})
	src := NewUsageSourceIn(resolver(a, b))

	snapA, errA := src.Poll(provider.UsageRequest{Account: a.ref()})
	if !errors.Is(errA, ErrUsageAuthRejected) {
		t.Fatalf("A = %v, want ErrUsageAuthRejected", errA)
	}
	if !snapA.TokenExpired {
		t.Error("a rejected token was not marked expired")
	}
	if len(snapA.Windows) != 0 {
		t.Errorf("a rejected poll produced %d windows; absent is not zero", len(snapA.Windows))
	}
	if snapA.Account.AccountID != a.account {
		t.Errorf("the 401 was filed under %s, not %s", snapA.Account.AccountID, a.account)
	}

	snapB, errB := src.Poll(provider.UsageRequest{Account: b.ref()})
	if errB != nil {
		t.Fatalf("B was affected by A's 401: %v", errB)
	}
	if snapB.TokenExpired {
		t.Error("B was marked expired because A was")
	}
	if len(snapB.Windows) == 0 {
		t.Error("B got no windows")
	}
	if snapB.Account.AccountID != b.account {
		t.Errorf("B's reading came back as %s", snapB.Account.AccountID)
	}
}

// A managed slot whose home holds nothing usable is refused, and the
// refusal names no credential.
func TestASlotWithNoUsableTokenIsRefused(t *testing.T) {
	a, _ := twoSlots(t)
	empty := filepath.Join(t.TempDir(), "03-empty")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	src := NewUsageSourceIn(func(provider.AccountRef) (string, error) { return empty, nil })

	_, err := src.Poll(provider.UsageRequest{Account: a.ref()})
	if err == nil {
		t.Fatal("a home with no login produced a reading")
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "eyJ") {
		t.Errorf("the refusal leaked credential material: %v", err)
	}
}

// A resolver that refuses is obeyed, not second-guessed.
//
// The ambient CODEX_HOME here holds a PERFECTLY GOOD login for the very
// account being asked about, so a source that quietly fell back to it
// would succeed and return a real reading — and the identity check
// would not object, because the identity matches. Only refusing to
// substitute catches it.
//
// Whether an unmanaged account may be answered from the native home is
// policy, and policy belongs to the consumer: cmd/cux's codexHomeFor
// makes exactly that fallback deliberately, so Phase 6's read-only
// reporting keeps working. The adapter's job is to obey the answer it
// is given.
func TestAResolverThatRefusesIsObeyedNotSecondGuessed(t *testing.T) {
	a, b := twoSlots(t)

	// The ambient home IS b's login, and it is valid.
	t.Setenv(EnvHome, b.home)
	recordingServer(t, camelBody, nil)

	src := NewUsageSourceIn(resolver(a)) // b is not managed

	if _, err := src.Poll(provider.UsageRequest{Account: b.ref()}); err == nil {
		t.Fatal("a refused resolution was answered from the ambient home anyway")
	}
}

// Codex windows decide nothing. Registering a usage source does not
// make Codex participate in a swap.
func TestCodexWindowsAreNeverDecisive(t *testing.T) {
	a, _ := twoSlots(t)
	recordingServer(t, camelBody, nil)
	src := NewUsageSourceIn(resolver(a))

	snap, err := src.Poll(provider.UsageRequest{Account: a.ref()})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) == 0 {
		t.Fatal("no windows, so this asserts nothing")
	}
	for _, w := range snap.Windows {
		if w.Role != provider.WindowIgnored {
			t.Errorf("window %q has role %v; Codex usage decides nothing until Phase 10", w.ID, w.Role)
		}
	}
}
