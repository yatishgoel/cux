package codexproto

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type inventory struct {
	CodexVersion        string   `json:"codexVersion"`
	ClientRequests      []string `json:"clientRequests"`
	ServerRequests      []string `json:"serverRequests"`
	ClientNotifications []string `json:"clientNotifications"`
	ServerNotifications []string `json:"serverNotifications"`
}

func load(t *testing.T) inventory {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		p := filepath.Join(dir, "testdata", "codex-protocol", "methods-0.146.0.json")
		if b, err := os.ReadFile(p); err == nil {
			var inv inventory
			if err := json.Unmarshal(b, &inv); err != nil {
				t.Fatal(err)
			}
			return inv
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("the pinned protocol inventory is missing")
	return inventory{}
}

func has(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// Every method cux names must exist in the protocol the binary
// describes.
//
// Codex emits its whole protocol offline, so a method name cux invented
// or mistyped is catchable without a network, a credential or a running
// server — and without it, the first evidence would be a live RPC
// failing against a user's account.
func TestEveryMethodCuxNamesExistsInTheProtocol(t *testing.T) {
	inv := load(t)
	if len(inv.ClientRequests) < 50 {
		t.Fatalf("the pinned inventory holds %d client requests, which is too few to be the real one", len(inv.ClientRequests))
	}

	for _, m := range []string{
		Initialize, ThreadList, ThreadLoaded, ThreadRead, ThreadResume,
		ThreadFork, ThreadUnsub, TurnInterrupt, TurnSteer,
		AccountRead, AccountRateRead, ModelList,
	} {
		if !has(inv.ClientRequests, m) {
			t.Errorf("cux names client request %q, which the protocol does not have", m)
		}
	}
	if !has(inv.ClientNotifications, Initialized) {
		t.Errorf("cux names client notification %q, which the protocol does not have", Initialized)
	}
	for _, m := range []string{
		NotifyThreadStarted, NotifyThreadClosed, NotifyThreadStatus,
		NotifyTurnStarted, NotifyTurnCompleted, NotifyError,
		NotifyRemoteControl, NotifyRateLimitsUpdate,
	} {
		if !has(inv.ServerNotifications, m) {
			t.Errorf("cux names server notification %q, which the protocol does not have", m)
		}
	}
}

// The auth-refresh request is a SERVER-to-client request, and cux's
// whole custody position depends on that direction.
//
// If it were a client request, refusing to implement it would protect
// nothing — cux would simply not call it. Because the SERVER asks, the
// only defence is declining to answer, and this pins the fact that
// makes that defence meaningful.
func TestTheAuthRefreshRequestComesFromTheServer(t *testing.T) {
	inv := load(t)
	if !has(inv.ServerRequests, AuthTokensRefresh) {
		t.Fatalf("%q is not a server request in the pinned protocol; cux's refusal gate is built on the wrong direction", AuthTokensRefresh)
	}
	if has(inv.ClientRequests, AuthTokensRefresh) {
		t.Errorf("%q is also a client request; the custody story needs rechecking", AuthTokensRefresh)
	}
}

// turn/steer is in the protocol even though the `steer` FEATURE FLAG
// reports removed in 0.146.0.
//
// CODEXCAP-004 was corrected during Phase 6 review to stop identifying
// the flag with the RPC, and this is the evidence for that: a feature
// flag is not a capability. Whether the RPC works at runtime is a
// separate question this does not answer.
func TestSteerIsInTheProtocolDespiteItsFeatureFlag(t *testing.T) {
	inv := load(t)
	if !has(inv.ClientRequests, TurnSteer) {
		t.Errorf("turn/steer is absent from the protocol; the Phase 6 note about the flag needs revisiting")
	}
}
