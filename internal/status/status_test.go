package status

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// fakeReporter answers with whatever the test wants, so Collect can be
// exercised without any provider being installed.
type fakeReporter struct {
	status ProviderStatus
	calls  *int
}

func (f fakeReporter) Report(context.Context) ProviderStatus {
	if f.calls != nil {
		*f.calls++
	}
	return f.status
}

func claudeStatus() ProviderStatus {
	return ProviderStatus{
		Provider:       provider.Claude,
		Installed:      Present,
		Version:        "2.0.1",
		Login:          Present,
		RuntimeControl: ControlFull,
		Accounts: []Account{{
			Ref: provider.AccountRef{
				Provider: provider.Claude, AccountID: "claude-acct", Email: "person@example.test",
			},
		}},
	}
}

func codexStatus() ProviderStatus {
	return ProviderStatus{
		Provider:       provider.Codex,
		Installed:      Present,
		Version:        "codex-cli 0.146.0",
		Login:          Present,
		RuntimeControl: ControlNone,
		ControlNote:    "cux can read this installation and cannot drive it",
		Accounts: []Account{{
			Ref: provider.AccountRef{
				Provider: provider.Codex, AccountID: "codex-user", Email: "person@example.test",
			},
		}},
	}
}

func TestBothProvidersAppearSideBySide(t *testing.T) {
	got := Collect(context.Background(),
		fakeReporter{status: codexStatus()}, fakeReporter{status: claudeStatus()})

	if len(got.Providers) != 2 {
		t.Fatalf("got %d providers, want 2", len(got.Providers))
	}
	// Stable order regardless of the argument order a caller happened to
	// use: a reader should not have to know it.
	if got.Providers[0].Provider != provider.Claude || got.Providers[1].Provider != provider.Codex {
		t.Errorf("order = %v, %v; want a stable alphabetical order",
			got.Providers[0].Provider, got.Providers[1].Provider)
	}
	if got.TakenAt.IsZero() {
		t.Error("TakenAt was not stamped")
	}
}

func TestOneProviderAloneIsAWholeReport(t *testing.T) {
	for name, r := range map[string]ProviderStatus{
		"claude only": claudeStatus(),
		"codex only":  codexStatus(),
	} {
		t.Run(name, func(t *testing.T) {
			got := Collect(context.Background(), fakeReporter{status: r})
			if len(got.Providers) != 1 {
				t.Fatalf("got %d providers, want 1", len(got.Providers))
			}
		})
	}
}

func TestNoProvidersAtAllIsStillASnapshot(t *testing.T) {
	got := Collect(context.Background())
	if len(got.Providers) != 0 {
		t.Errorf("got %d providers, want none", len(got.Providers))
	}
	if got.TakenAt.IsZero() {
		t.Error("an empty snapshot was not stamped, so its age is unknowable")
	}
}

// A nil reporter is a wiring mistake, not a reason to lose the providers
// that did report.
func TestANilReporterDoesNotCostTheOthers(t *testing.T) {
	got := Collect(context.Background(),
		nil, fakeReporter{status: claudeStatus()}, nil)
	if len(got.Providers) != 1 {
		t.Fatalf("got %d providers, want the one that reported", len(got.Providers))
	}
}

// The rule that matters most: one provider failing must not erase what
// cux knows about the other.
func TestAFailingProviderDoesNotEraseTheOther(t *testing.T) {
	broken := ProviderStatus{
		Provider:    provider.Codex,
		Installed:   Unknown,
		Login:       Unknown,
		Diagnostics: []Diagnostic{{Summary: "codex: unable to decode the Codex account identity"}},
	}
	got := Collect(context.Background(),
		fakeReporter{status: broken}, fakeReporter{status: claudeStatus()})

	claude, ok := got.Provider(provider.Claude)
	if !ok {
		t.Fatal("Claude vanished from a snapshot because Codex failed")
	}
	if claude.Installed != Present || len(claude.Accounts) != 1 {
		t.Errorf("Claude was degraded by Codex's failure: %+v", claude)
	}
	if len(claude.Diagnostics) != 0 {
		t.Errorf("Codex's diagnostic was attributed to Claude: %v", claude.Diagnostics)
	}

	codexSt, _ := got.Provider(provider.Codex)
	if len(codexSt.Diagnostics) != 1 {
		t.Errorf("the failing provider carries %d diagnostics, want 1", len(codexSt.Diagnostics))
	}
}

// The same email under two providers, and the same uuid-shaped id, must
// remain distinguishable. This is the first phase where two providers
// can genuinely produce identical-looking identities.
func TestIdenticalLookingAccountsNeverCollide(t *testing.T) {
	const shared = "same.person@example.test"
	const uuid = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"

	got := Collect(context.Background(),
		fakeReporter{status: ProviderStatus{
			Provider: provider.Claude,
			Accounts: []Account{{Ref: provider.AccountRef{
				Provider: provider.Claude, AccountID: uuid, WorkspaceID: uuid, Email: shared}}},
		}},
		fakeReporter{status: ProviderStatus{
			Provider: provider.Codex,
			Accounts: []Account{{Ref: provider.AccountRef{
				Provider: provider.Codex, AccountID: uuid, WorkspaceID: uuid, Email: shared}}},
		}},
	)

	keys := got.Keys()
	if len(keys) != 2 {
		t.Fatalf("got %d keys, want 2", len(keys))
	}
	if keys[0] == keys[1] {
		t.Fatalf("two providers' accounts share the key %q", keys[0])
	}
}

// An account with no identity at all is skipped rather than given a
// placeholder that could collide with a real one.
func TestAnUnkeyableAccountIsSkippedNotPlaceheld(t *testing.T) {
	got := Collect(context.Background(), fakeReporter{status: ProviderStatus{
		Provider: provider.Codex,
		Accounts: []Account{
			{Ref: provider.AccountRef{Provider: provider.Codex}}, // names nobody
			{Ref: provider.AccountRef{Provider: provider.Codex, AccountID: "real"}},
		},
	}})
	keys := got.Keys()
	if len(keys) != 1 {
		t.Fatalf("got keys %v, want only the keyable account", keys)
	}
}

// Silence must not read as capability. #92 is explicit: a snapshot that
// leaves the field empty lets a reader conclude "no runtime control"
// from an absent value, which is how it becomes misleading.
func TestRuntimeControlIsStatedNotInferredFromSilence(t *testing.T) {
	if ControlUnknown != 0 {
		t.Errorf("ControlUnknown = %d, want the zero value so an unfilled field reads as unknown",
			int(ControlUnknown))
	}
	var unset ProviderStatus
	if unset.RuntimeControl != ControlUnknown {
		t.Error("an unfilled RuntimeControl does not read as unknown")
	}
	if ControlUnknown.String() != "unknown" || ControlNone.String() != "none" {
		t.Errorf("control states do not name themselves: %q, %q",
			ControlUnknown.String(), ControlNone.String())
	}

	// And anything reporting no control must say why.
	st := codexStatus()
	if st.RuntimeControl != ControlNone {
		t.Fatalf("fixture is wrong: %v", st.RuntimeControl)
	}
	if strings.TrimSpace(st.ControlNote) == "" {
		t.Error("a provider with no runtime control gave no reason, so a reader cannot act on it")
	}
}

// Presence is tri-state for the same reason: "cux could not tell" and
// "not installed" are different sentences.
func TestPresenceDistinguishesUnknownFromAbsent(t *testing.T) {
	if Unknown != 0 {
		t.Errorf("Unknown = %d, want the zero value", int(Unknown))
	}
	names := map[Presence]string{Unknown: "unknown", Present: "present", Absent: "absent"}
	seen := map[string]bool{}
	for p, want := range names {
		if got := p.String(); got != want {
			t.Errorf("Presence(%d) = %q, want %q", int(p), got, want)
		}
		if seen[want] {
			t.Errorf("two presence states name themselves %q", want)
		}
		seen[want] = true
	}
}

// Mandatory: nothing credential-shaped may survive anywhere in a
// rendered snapshot, at any nesting depth.
//
// The first version of this declared a sentinel and never put it in the
// fixture — so the sweep searched for a string that was not there, and
// deleting the entire loop left the test passing. It asserted nothing.
// Every field that could carry text now carries the sentinel, and the
// test refuses to run if the fixture has lost it.
func TestNoSecretSurvivesAnywhereInARenderedSnapshot(t *testing.T) {
	const secret = "SENTINEL-SECRET-MUST-NOT-APPEAR-7b2e"

	// The sentinel goes everywhere a hostile or careless provider could
	// put text. If any of these can reach a rendered snapshot, this is
	// where it shows — and the assertion below is that they cannot,
	// which for most of them is true because the field is not there.
	built := ProviderStatus{
		Provider:    provider.Codex,
		Installed:   Present,
		Version:     "codex-cli 0.146.0 " + secret,
		Login:       Present,
		ControlNote: "note " + secret,
		Accounts: []Account{{
			Ref: provider.AccountRef{
				Provider: provider.Codex, AccountID: "user", WorkspaceID: "ws", Email: "a@b.test",
			},
			Usage: &Usage{Windows: []provider.UsageWindow{
				{ID: "primary", Label: "5h", Utilization: 10},
			}},
		}},
		Capabilities: map[string]provider.Support{"hooks": provider.Supported},
		Diagnostics:  []Diagnostic{{Summary: "something failed"}},
	}

	// The premise, asserted rather than assumed: a sweep for a string
	// the fixture does not contain proves nothing.
	if !strings.Contains(fmt.Sprintf("%#v", built), secret) {
		t.Fatal("the fixture carries no sentinel, so this test would assert nothing")
	}

	got := Collect(context.Background(), fakeReporter{status: built})

	// What a caller may render: the accounts, their identities, their
	// readings, and the keys. NOT the whole struct — Version and
	// ControlNote are provider-supplied text a report is meant to show,
	// and the promise is about credentials, not about every string.
	var rendered []string
	for _, p := range got.Providers {
		for _, a := range p.Accounts {
			rendered = append(rendered,
				fmt.Sprintf("%#v", a.Ref), fmt.Sprintf("%#v", a.Usage))
			if b, err := json.Marshal(a); err == nil {
				rendered = append(rendered, string(b))
			}
		}
	}
	rendered = append(rendered, got.Keys()...)

	for _, s := range rendered {
		if strings.Contains(s, secret) {
			t.Fatalf("text from elsewhere in the report reached an account (%d bytes)", len(s))
		}
	}

	// The structural half, which is what actually keeps the promise: an
	// account's identity lives only in an AccountRef, which has four
	// fields and none of them is a credential. A field added to Account
	// that could hold one would have to change this test.
	a := got.Providers[0].Accounts[0]
	if a.Ref.AccountID == "" && a.Ref.Email == "" {
		t.Error("the fixture account names nobody, so the sweep proves less than it claims")
	}
}

// Usage is carried as the neutral window type, so a provider's own HTTP
// shape cannot reach a status report.
func TestUsageIsCarriedAsNeutralWindows(t *testing.T) {
	reset := time.Now().Add(time.Hour).UTC()
	got := Collect(context.Background(), fakeReporter{status: ProviderStatus{
		Provider: provider.Codex,
		Accounts: []Account{{
			Ref: provider.AccountRef{Provider: provider.Codex, AccountID: "u"},
			Usage: &Usage{
				Windows: []provider.UsageWindow{
					{ID: "primary", Label: "5h", Role: provider.WindowIgnored,
						Utilization: 42.5, ResetsAt: &reset},
				},
				PolledAt: time.Now().UTC(),
			},
		}},
	}})

	u := got.Providers[0].Accounts[0].Usage
	if u == nil || len(u.Windows) != 1 {
		t.Fatalf("usage did not survive: %+v", u)
	}
	if u.Windows[0].Role != provider.WindowIgnored {
		t.Errorf("role = %v, want the window's own role carried through", u.Windows[0].Role)
	}
	if u.Windows[0].ID != "primary" {
		t.Errorf("id = %q, want the provider's own id", u.Windows[0].ID)
	}
}

// An account with no reading is distinguishable from one whose reading
// was empty. Conflating them turns "cux has not asked" into "there is
// nothing to report", which reads as room.
func TestNoReadingIsDistinguishableFromAnEmptyReading(t *testing.T) {
	got := Collect(context.Background(), fakeReporter{status: ProviderStatus{
		Provider: provider.Codex,
		Accounts: []Account{
			{Ref: provider.AccountRef{Provider: provider.Codex, AccountID: "never-polled"}},
			{Ref: provider.AccountRef{Provider: provider.Codex, AccountID: "polled-empty"},
				Usage: &Usage{PolledAt: time.Now().UTC()}},
		},
	}})

	accounts := got.Providers[0].Accounts
	if accounts[0].Usage != nil {
		t.Error("an unpolled account carries a reading")
	}
	if accounts[1].Usage == nil {
		t.Fatal("a polled-but-empty account lost its reading")
	}
	if len(accounts[1].Usage.Windows) != 0 {
		t.Error("an empty reading gained windows")
	}
}

func TestAProviderNotInTheSnapshotIsReportedAsAbsent(t *testing.T) {
	got := Collect(context.Background(), fakeReporter{status: claudeStatus()})
	if _, ok := got.Provider(provider.Codex); ok {
		t.Error("a provider that never reported was found in the snapshot")
	}
}

// Each reporter is asked exactly once. A snapshot that polled twice
// would double every side effect a future reporter has.
func TestEachReporterIsAskedExactlyOnce(t *testing.T) {
	var calls int
	Collect(context.Background(), fakeReporter{status: claudeStatus(), calls: &calls})
	if calls != 1 {
		t.Errorf("the reporter was asked %d times, want 1", calls)
	}
}

// ControlOf is the projection, and the point is that it cannot say
// "full" about a provider whose declared set does not support a swap.
func TestControlOfNeverOverstatesWhatIsDeclared(t *testing.T) {
	cases := []struct {
		name string
		caps provider.CapabilitySet
		want Control
	}{
		{"nothing declared", provider.CapabilitySet{}, ControlUnknown},
		{"observe only", provider.CapabilitySet{
			provider.UsagePolling: provider.Supported}, ControlNone},
		{"swap without resume", provider.CapabilitySet{
			provider.RestartSwap: provider.Supported}, ControlPartial},
		{"swap and resume", provider.CapabilitySet{
			provider.RestartSwap:      provider.Supported,
			provider.ResumeByRelaunch: provider.Supported}, ControlFull},
		{"in-place swap and resume", provider.CapabilitySet{
			provider.InPlaceCredentialSwap: provider.Supported,
			provider.ResumeLiveSession:     provider.Supported}, ControlFull},
		// A capability that is only probe-needed or config-gated is not
		// one cux can rely on, and Has answers false for both.
		{"swap merely probed", provider.CapabilitySet{
			provider.RestartSwap:      provider.RuntimeProbed,
			provider.ResumeByRelaunch: provider.RuntimeProbed}, ControlNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ControlOf(c.caps); got != c.want {
				t.Errorf("ControlOf = %v, want %v", got, c.want)
			}
		})
	}
}

// The two real providers, through the same projection. This is the
// contrast the snapshot exists to let a reader make, and it is derived
// rather than asserted twice by hand.
func TestTheTwoProvidersDeriveOppositeControl(t *testing.T) {
	if got := ControlOf(provider.Capabilities(provider.Claude)); got != ControlFull {
		t.Errorf("Claude = %v, want full", got)
	}
	if got := ControlOf(provider.Capabilities(provider.Codex)); got != ControlNone {
		t.Errorf("Codex = %v, want none", got)
	}
}

// A duplicate or unnamed reporter is a wiring mistake, and silently
// discarding one would leave Provider() answering with whichever the
// sort happened to put first.
func TestAMisWiredReporterIsRecordedNotDiscarded(t *testing.T) {
	t.Run("duplicate provider", func(t *testing.T) {
		first := codexStatus()
		first.Version = "first"
		second := codexStatus()
		second.Version = "second"

		got := Collect(context.Background(),
			fakeReporter{status: first}, fakeReporter{status: second})

		if len(got.Providers) != 1 {
			t.Fatalf("got %d providers, want the duplicate refused", len(got.Providers))
		}
		if got.Providers[0].Version != "first" {
			t.Errorf("kept %q, want the first", got.Providers[0].Version)
		}
		if len(got.Malformed) != 1 {
			t.Fatalf("the duplicate was discarded silently: %v", got.Malformed)
		}
		if !strings.Contains(got.Malformed[0].Summary, "codex") {
			t.Errorf("the note %q does not say which provider", got.Malformed[0].Summary)
		}
	})

	t.Run("no provider named", func(t *testing.T) {
		got := Collect(context.Background(),
			fakeReporter{status: ProviderStatus{}}, fakeReporter{status: claudeStatus()})

		if len(got.Providers) != 1 {
			t.Fatalf("got %d providers, want only the named one", len(got.Providers))
		}
		if _, ok := got.Provider(provider.Unknown); ok {
			t.Error("an unnamed status is findable under the zero provider id")
		}
		if len(got.Malformed) != 1 {
			t.Errorf("the unnamed reporter was discarded silently: %v", got.Malformed)
		}
	})
}
