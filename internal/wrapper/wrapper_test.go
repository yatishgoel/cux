package wrapper

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yatishgoel/cux/internal/config"
	"github.com/yatishgoel/cux/internal/history"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/usage"
)

func TestResolveTargetDoesNotRotateToWeeklyFullFallback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("CUX_CREDS_BACKEND", "file")

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}
	if err := usage.SaveCache(usage.Cache{
		"a@x.test": accountUsage(94, 67),
		"b@x.test": accountUsage(0, 100),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	_, err := resolveTarget("", history.TriggerManual, &cfg)
	if err == nil {
		t.Fatal("resolveTarget should refuse to rotate when every alternate account is exhausted")
	}
	if !strings.Contains(err.Error(), "no usable accounts") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRotateFallbackAllowsMissingUsage(t *testing.T) {
	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	cfg := config.Defaults()
	got, err := rotateFallback(state, usage.Cache{}, &cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got != "2" {
		t.Fatalf("rotateFallback = %q, want slot 2", got)
	}
}

// The preflight fires exactly when the provider says argv continues a
// session, and never on the supervisor's own reading of the tokens.
//
// Which argvs those are is Claude's grammar and is pinned with it —
// internal/providers/claude.TestNamesSession covers --resume, -r, the
// inline forms, and --model. What is pinned here is that the supervisor
// asks, and does nothing else.
func TestShouldPreflightHardLimitOnlyForResume(t *testing.T) {
	resumeArgv := []string{"--resume", "session-id"}
	plainArgv := []string{"--model", "sonnet"}

	if !shouldPreflightHardLimit(&scriptedSessions{names: true}, plainArgv) {
		t.Fatal("the seam said this argv continues a session; the preflight must run")
	}
	if shouldPreflightHardLimit(&scriptedSessions{names: false}, resumeArgv) {
		t.Fatal("the seam said this argv does not continue a session; the supervisor must not overrule it by reading --resume itself")
	}
}

func TestEvaluatePrelaunchHardLimitSwapUsesRateLimitTrigger(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CUX_CREDS_BACKEND", "file")
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(claudeDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"emailAddress":"a@x.test","accountUuid":"u1"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}
	if err := usage.SaveCache(usage.Cache{
		"a@x.test": accountUsage(100, 67),
		"b@x.test": accountUsage(0, 20),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	p, blocked := evaluatePrelaunchHardLimitSwap(&cfg)
	if blocked != "" {
		t.Fatalf("unexpected blocked message: %s", blocked)
	}
	if p == nil {
		t.Fatal("expected hard-limited active account to preflight swap")
	}
	if p.trigger != history.TriggerRateLimit {
		t.Fatalf("trigger = %q, want %q", p.trigger, history.TriggerRateLimit)
	}
	// Picks now carry the seat's slot number — unambiguous where emails
	// are not (the same email can hold personal + org seats).
	if p.explicitTarget != "2" {
		t.Fatalf("target = %q, want slot \"2\" (b@x.test)", p.explicitTarget)
	}
	if !strings.Contains(p.reason, "before launch") {
		t.Fatalf("reason should include before launch, got %q", p.reason)
	}
}

func TestEvaluatePrelaunchHardLimitSwapBlocksWhenAllAccountsFull(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CUX_CREDS_BACKEND", "file")
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(claudeDir, ".claude.json"),
		[]byte(`{"oauthAccount":{"emailAddress":"a@x.test","accountUuid":"u1","organizationUuid":"org-live"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	state := &store.State{
		ActiveSlot: 1,
		Sequence:   []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "a@x.test"},
			2: {Slot: 2, Email: "b@x.test"},
		},
	}
	if err := state.Save(); err != nil {
		t.Fatal(err)
	}
	if err := usage.SaveCache(usage.Cache{
		"a@x.test": accountUsage(100, 67),
		"b@x.test": accountUsage(100, 20),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	p, blocked := evaluatePrelaunchHardLimitSwap(&cfg)
	if p != nil {
		t.Fatalf("expected no target when all accounts are full, got %#v", p)
	}
	if !strings.Contains(blocked, "all managed accounts are exhausted") {
		t.Fatalf("blocked message should explain exhaustion, got: %s", blocked)
	}
	if !strings.Contains(blocked, "Next available account") {
		t.Fatalf("blocked message should include next available account, got: %s", blocked)
	}
}

func accountUsage(five, seven float64) usage.AccountUsage {
	w5 := usage.Window{Utilization: five}
	w7 := usage.Window{Utilization: seven}
	return usage.AccountUsage{FiveHour: &w5, SevenDay: &w7}
}

// DISPATCH-009: the supervisor refuses to run for nobody.
//
// The entire justification for Run taking a provider.Context is that a
// zero Context is what a struct literal produces — and yet no test
// exercised the branch that catches it, so the one assertion that
// mattered was missing. Both reviewers found it.
func TestRunRefusesAZeroProviderContext(t *testing.T) {
	code, err := Run(provider.Context{}, stubRuntime{t}, &scriptedSessions{}, noEvents{}, nil, io.Discard)
	if err == nil {
		t.Fatal("the supervisor ran with no provider")
	}
	if code == 0 {
		t.Errorf("exit code = %d, want non-zero", code)
	}
	if !strings.Contains(err.Error(), "no provider") {
		t.Errorf("error = %q, want it to name the missing provider", err)
	}

	// An unrecognised provider is refused too, and says which.
	_, err = Run(provider.Context{Provider: provider.ID("gemini")}, stubRuntime{t}, &scriptedSessions{}, noEvents{}, nil, io.Discard)
	if err == nil {
		t.Fatal("the supervisor ran for an unknown provider")
	}
	if !strings.Contains(err.Error(), "gemini") {
		t.Errorf("error = %q, want it to name the provider", err)
	}
}
