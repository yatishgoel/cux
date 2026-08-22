package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
	"github.com/yatishgoel/cux/internal/status"
	"github.com/yatishgoel/cux/internal/store"
	"github.com/yatishgoel/cux/internal/usage"
)

// isolate points every provider at an empty world, so these tests behave
// identically on a developer machine with Claude and Codex installed and
// on CI with neither.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(codex.EnvBin, "")
	t.Setenv(codex.EnvHome, filepath.Join(home, "no-codex"))
	t.Setenv("PATH", filepath.Join(home, "nothing"))
	return home
}

// The end state #92 describes: both providers in one structure, each
// carrying its own answer about what cux can do with it.
func TestBothProvidersAppearInOneSnapshot(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)

	got := providerStatus(context.Background())

	if len(got.Providers) != 2 {
		t.Fatalf("got %d providers, want Claude and Codex", len(got.Providers))
	}
	claude, ok := got.Provider(provider.Claude)
	if !ok {
		t.Fatal("Claude is missing from the snapshot")
	}
	codexSt, ok := got.Provider(provider.Codex)
	if !ok {
		t.Fatal("Codex is missing from the snapshot")
	}

	// The contrast a reader is meant to be able to make.
	if claude.RuntimeControl != status.ControlFull {
		t.Errorf("Claude runtime control = %v, want full", claude.RuntimeControl)
	}
	if codexSt.RuntimeControl != status.ControlNone {
		t.Errorf("Codex runtime control = %v, want none", codexSt.RuntimeControl)
	}
	if strings.TrimSpace(codexSt.ControlNote) == "" {
		t.Error("Codex reports no runtime control and gives no reason")
	}
}

// A machine with neither provider still produces a complete, honest
// report rather than an error.
func TestNeitherProviderPresentIsStillAReport(t *testing.T) {
	isolate(t)

	got := providerStatus(context.Background())

	if len(got.Providers) != 2 {
		t.Fatalf("got %d providers, want both reported as empty", len(got.Providers))
	}
	for _, p := range got.Providers {
		if p.Login == status.Present {
			t.Errorf("%s reports a login on a machine with none", p.Provider)
		}
	}
}

// Every account in the snapshot is provider-qualified. A bare id or a
// bare email is what lets two providers collide.
func TestEveryAccountInTheSnapshotIsProviderQualified(t *testing.T) {
	home := isolate(t)
	seedClaudeAccounts(t)
	// Both providers. The first version seeded only Claude, so the test
	// named after "provider-qualified throughout" never saw a Codex
	// account — mislabelling them all as Claude left it green.
	seedCodexLogin(t, home)

	got := providerStatus(context.Background())

	var seen int
	for _, p := range got.Providers {
		for _, a := range p.Accounts {
			seen++
			if !a.Ref.Provider.Known() {
				t.Errorf("%s account %+v carries no provider", p.Provider, a.Ref)
			}
			if a.Ref.Provider != p.Provider {
				t.Errorf("account filed under %s carries provider %s", p.Provider, a.Ref.Provider)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no accounts were reported, so this asserts nothing")
	}
}

// The whole rendered structure, at every depth. A status report is the
// thing most likely to be pasted into an issue.
func TestNoSecretSurvivesTheAssembledSnapshot(t *testing.T) {
	home := isolate(t)
	seedClaudeAccounts(t)
	seedCodexLogin(t, home)

	got := providerStatus(context.Background())

	rendered := []string{fmt.Sprint(got), fmt.Sprintf("%v %+v %#v", got, got, got)}
	if b, err := json.Marshal(got); err == nil {
		rendered = append(rendered, string(b))
	}
	rendered = append(rendered, got.Keys()...)

	for _, s := range rendered {
		if strings.Contains(s, statusSecret) {
			t.Fatalf("credential material reached the rendered snapshot (%d bytes)", len(s))
		}
	}
}

// One provider failing must not cost the other. Claude's state is made
// unreadable; Codex must still report.
func TestAnUnreadableClaudeStateDoesNotEraseCodex(t *testing.T) {
	home := isolate(t)
	seedCodexLogin(t, home)
	// A state file that is not JSON at all.
	statePath := filepath.Join(home, ".cux", "state.json")
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := providerStatus(context.Background())

	codexSt, ok := got.Provider(provider.Codex)
	if !ok {
		t.Fatal("Codex vanished because Claude's state was unreadable")
	}
	if codexSt.Login != status.Present {
		t.Errorf("Codex login = %v, want Present — Claude's failure changed Codex's answer", codexSt.Login)
	}
	if len(codexSt.Diagnostics) != 0 {
		t.Errorf("Claude's failure was attributed to Codex: %v", codexSt.Diagnostics)
	}
}

// And the other direction.
func TestAnUnreadableCodexDoesNotEraseClaude(t *testing.T) {
	home := isolate(t)
	seedClaudeAccounts(t)
	codexHome := filepath.Join(home, "codex-broken")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"),
		[]byte("{broken "+statusSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, codexHome)

	got := providerStatus(context.Background())

	claude, ok := got.Provider(provider.Claude)
	if !ok {
		t.Fatal("Claude vanished because Codex was unreadable")
	}
	if len(claude.Accounts) == 0 {
		t.Error("Claude lost its accounts because Codex was unreadable")
	}
	if len(claude.Diagnostics) != 0 {
		t.Errorf("Codex's failure was attributed to Claude: %v", claude.Diagnostics)
	}

	codexSt, _ := got.Provider(provider.Codex)
	if len(codexSt.Diagnostics) == 0 {
		t.Error("the unreadable provider reported no diagnostic")
	}
	for _, d := range codexSt.Diagnostics {
		if strings.Contains(d.Summary, statusSecret) {
			t.Error("credential material reached a diagnostic")
		}
	}
}

// The same person, logged into both. Their two accounts must remain two.
func TestTheSameEmailUnderBothProvidersStaysTwoAccounts(t *testing.T) {
	home := isolate(t)
	seedClaudeAccountsWithEmail(t, "shared@example.test")
	seedCodexLoginWithEmail(t, home, "shared@example.test")

	got := providerStatus(context.Background())

	keys := got.Keys()
	if len(keys) < 2 {
		t.Fatalf("got %d keys, want one per account", len(keys))
	}
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] {
			t.Fatalf("two accounts share the key %q", k)
		}
		seen[k] = true
	}
}

// A Codex login on a machine with no Codex binary is still worth
// reporting, and the two facts must not be conflated.
func TestALoginWithNoBinaryIsReportedAsBoth(t *testing.T) {
	home := isolate(t)
	seedCodexLogin(t, home)

	got := providerStatus(context.Background())
	codexSt, _ := got.Provider(provider.Codex)

	if codexSt.Installed != status.Absent {
		t.Errorf("Installed = %v, want Absent", codexSt.Installed)
	}
	if codexSt.Login != status.Present {
		t.Errorf("Login = %v, want Present — a login exists even with no binary", codexSt.Login)
	}
}

func TestClaudeAccountsCarryTheirUsageWithRolesIntact(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)
	seedClaudeUsage(t)

	got := providerStatus(context.Background())
	claude, _ := got.Provider(provider.Claude)

	var withUsage int
	for _, a := range claude.Accounts {
		if a.Usage == nil {
			continue
		}
		withUsage++
		var decisive int
		for _, w := range a.Usage.Windows {
			if w.Role == provider.WindowDecisive {
				decisive++
			}
		}
		if decisive == 0 {
			t.Errorf("account %s carries %d windows and none is decisive — roles were dropped",
				a.Ref.AccountID, len(a.Usage.Windows))
		}
	}
	if withUsage == 0 {
		t.Fatal("no account carried usage, so this asserts nothing")
	}
}

// Two runs must render the same. Map iteration order would not.
func TestTheSnapshotOrderIsStable(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)

	first := renderOrder(t, providerStatus(context.Background()))
	for i := 0; i < 5; i++ {
		if got := renderOrder(t, providerStatus(context.Background())); got != first {
			t.Fatalf("run %d ordered differently:\n %s\n %s", i, first, got)
		}
	}
}

func renderOrder(t *testing.T, s status.Snapshot) string {
	t.Helper()
	var b strings.Builder
	for _, p := range s.Providers {
		fmt.Fprintf(&b, "%s:", p.Provider)
		for _, a := range p.Accounts {
			fmt.Fprintf(&b, "%s,", a.Ref.AccountID)
		}
		b.WriteString(";")
	}
	return b.String()
}

const statusSecret = "SENTINEL-STATUS-SECRET-MUST-NOT-APPEAR-4c8a"

func seedClaudeAccounts(t *testing.T) { seedClaudeAccountsWithEmail(t, "person@example.test") }

func seedClaudeAccountsWithEmail(t *testing.T, email string) {
	t.Helper()
	// Six, not two. Go randomises map iteration, but over two elements a
	// handful of runs can coincide often enough that an unsorted render
	// looks stable — the ordering test then passes with the sort
	// removed, which review of my own sabotage matrix showed.
	accounts := map[int]store.Account{}
	for slot := 1; slot <= 6; slot++ {
		addr := fmt.Sprintf("person%d@example.test", slot)
		if slot == 1 {
			addr = email
		}
		accounts[slot] = store.Account{
			Slot: slot, Email: addr,
			UUID:    fmt.Sprintf("claude-uuid-%d", slot),
			OrgUUID: "org-1",
			// The Claude half of the redaction sweep carried no sentinel
			// at all, so it asserted nothing. An alias is the only free-
			// text field a Claude account has.
			Alias: fmt.Sprintf("a%d", slot),
		}
	}
	st := &store.State{
		Version:    1,
		ActiveSlot: 1,
		Sequence:   []int{1, 2, 3, 4, 5, 6},
		Accounts:   accounts,
	}
	if err := st.Save(); err != nil {
		t.Fatalf("seeding Claude state: %v", err)
	}
}

func seedCodexLogin(t *testing.T, home string) {
	seedCodexLoginWithEmail(t, home, "person@example.test")
}

func seedCodexLoginWithEmail(t *testing.T, home, email string) {
	t.Helper()
	codexHome := filepath.Join(home, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, codexHome)

	claims := map[string]any{
		"email": email,
		"exp":   time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			// Deliberately uuid-shaped and identical to Claude's, so the
			// collision test is testing something.
			"chatgpt_user_id":    "claude-uuid-1",
			"chatgpt_account_id": "org-1",
		},
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." + statusSecret

	doc, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"id_token":      token,
			"access_token":  "access-" + statusSecret,
			"refresh_token": "refresh-" + statusSecret,
			"account_id":    "org-1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
}

func seedClaudeUsage(t *testing.T) {
	t.Helper()
	c := usage.Cache{}
	c["claude-uuid-1|org-1"] = usage.AccountUsage{
		PolledAt: time.Now().UTC(),
		FiveHour: &usage.Window{Utilization: 30},
		SevenDay: &usage.Window{Utilization: 10},
	}
	if err := usage.SaveCache(c); err != nil {
		t.Fatalf("seeding usage cache: %v", err)
	}
}

// A corrupt usage cache must not read as "never polled". Silence there
// is indistinguishable from a fresh install.
func TestACorruptUsageCacheIsReportedNotSwallowed(t *testing.T) {
	home := isolate(t)
	seedClaudeAccounts(t)
	_ = home
	// Written through the same helper production uses, so the fixture
	// cannot drift from where the cache actually lives.
	if err := usage.SaveCache(usage.Cache{"seed": {}}); err != nil {
		t.Fatal(err)
	}
	corruptUsageCache(t)

	got := providerStatus(context.Background())
	claude, _ := got.Provider(provider.Claude)

	if len(claude.Accounts) == 0 {
		t.Fatal("a corrupt cache cost Claude its accounts")
	}
	if len(claude.Diagnostics) == 0 {
		t.Fatal("a corrupt usage cache was indistinguishable from a fresh install")
	}
	var named bool
	for _, d := range claude.Diagnostics {
		if strings.Contains(d.Summary, "usage cache") {
			named = true
		}
	}
	if !named {
		t.Errorf("diagnostics = %v, want one naming the cache", claude.Diagnostics)
	}
}

// Two accounts sharing an email in different organizations are two
// seats. A single legacy cache entry keyed on the bare email must not be
// reported as both of their current usage — the collision requirement
// failing at the data level while the keys stay correctly distinct.
func TestOneLegacyCacheEntryIsNotReportedAsTwoAccountsUsage(t *testing.T) {
	home := isolate(t)
	st := &store.State{
		Version: 1, ActiveSlot: 1, Sequence: []int{1, 2},
		Accounts: map[int]store.Account{
			1: {Slot: 1, Email: "me@example.test", OrgUUID: "org-A"},
			2: {Slot: 2, Email: "me@example.test", OrgUUID: "org-B"},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Keyed on the bare email, as pre-seat-keyed entries were.
	c := usage.Cache{"me@example.test": usage.AccountUsage{
		PolledAt: time.Now().UTC(),
		FiveHour: &usage.Window{Utilization: 97},
	}}
	if err := usage.SaveCache(c); err != nil {
		t.Fatal(err)
	}
	_ = home

	got := providerStatus(context.Background())
	claude, _ := got.Provider(provider.Claude)

	var withUsage []string
	for _, a := range claude.Accounts {
		if a.Usage != nil {
			withUsage = append(withUsage, a.Ref.WorkspaceID)
		}
	}
	if len(withUsage) > 1 {
		t.Errorf("one legacy reading was attributed to %d accounts (%v)", len(withUsage), withUsage)
	}
}

// The active account is named, not left for a reader to work out.
func TestTheActiveClaudeAccountIsMarked(t *testing.T) {
	isolate(t)
	seedClaudeAccounts(t)

	got := providerStatus(context.Background())
	claude, _ := got.Provider(provider.Claude)

	var active []string
	for _, a := range claude.Accounts {
		if a.Active {
			active = append(active, a.Ref.AccountID)
		}
	}
	if len(active) != 1 {
		t.Fatalf("%d accounts marked active, want exactly 1", len(active))
	}
	if active[0] != "claude-uuid-1" {
		t.Errorf("active = %q, want the account in ActiveSlot", active[0])
	}
}

// Codex has no active account, and every account being false is how the
// snapshot says so.
func TestCodexMarksNoAccountActive(t *testing.T) {
	home := isolate(t)
	seedCodexLogin(t, home)

	got := providerStatus(context.Background())
	codexSt, _ := got.Provider(provider.Codex)

	for _, a := range codexSt.Accounts {
		if a.Active {
			t.Errorf("Codex marked %s active; cux does not manage a Codex active account", a.Ref.AccountID)
		}
	}
}

// corruptUsageCache overwrites the cache wherever it lives.
func corruptUsageCache(t *testing.T) {
	t.Helper()
	// SaveCache has just created it, so a walk finds exactly one.
	var found string
	root, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if filepath.Base(path) == "usage-cache.json" {
			found = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == "" {
		t.Fatal("no usage cache was written, so this test would assert nothing")
	}
	if err := os.WriteFile(found, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
}
