package wrapper

import (
	"testing"

	"github.com/inulute/cux/internal/history"
	"github.com/inulute/cux/internal/store"
	"github.com/inulute/cux/internal/usage"
)

// Characterization tests for cross-function invariants in the wrapper.
//
// relaunch_test.go and wrapper_test.go already cover each argv helper in
// isolation. What is NOT covered — and what a provider-neutral argv layer
// would have to preserve or consciously fix — is how those helpers agree
// (or fail to agree) with each other on the same input.

// ---------------------------------------------------------------------
// RESUME-001 — every resume flag form behaves identically
// ---------------------------------------------------------------------

// No cux behavior may depend on which syntactic form the user typed.
//
// This was a BUG until #9. `relaunchFlags` understood `--resume=<id>` but
// `isResumeArgv`, `shouldPreflightHardLimit`, and `resumeSessionID`
// matched the exact tokens only, so `cux --resume=abc123` silently
// skipped the hard-limit preflight and lost the resumable-session
// fallback.
//
// Evolved from
// `TestResumeEqualsFormIsInvisibleToIsResumeArgvAndPreflight_BUG`.
func TestEveryResumeFlagFormIsTreatedIdentically(t *testing.T) {
	forms := []struct {
		name string
		argv []string
	}{
		{"long separated", []string{"--resume", "abc123"}},
		{"long inline", []string{"--resume=abc123"}},
		{"short separated", []string{"-r", "abc123"}},
		{"short inline", []string{"-r=abc123"}},
	}

	for _, f := range forms {
		t.Run(f.name, func(t *testing.T) {
			if !isResumeArgv(f.argv) {
				t.Errorf("isResumeArgv(%v) = false", f.argv)
			}
			if !shouldPreflightHardLimit(f.argv) {
				t.Errorf("shouldPreflightHardLimit(%v) = false", f.argv)
			}
			if got := resumeSessionID(f.argv); got != "abc123" {
				t.Errorf("resumeSessionID(%v) = %q, want abc123", f.argv, got)
			}
			if got := relaunchFlags(f.argv); len(got) != 0 {
				t.Errorf("relaunchFlags(%v) = %v, want empty", f.argv, got)
			}
			// With no known session id and no completed turn, the resume
			// argv itself is the evidence a transcript exists.
			if sid, ok := resumableSession("", f.argv, true, false); !ok || sid != "abc123" {
				t.Errorf("resumableSession(%v) = (%q,%v), want (abc123,true)", f.argv, sid, ok)
			}
		})
	}
}

// RESUME-002: a non-resume argv is not mistaken for one, in any helper.
func TestNonResumeArgvIsNotTreatedAsResume(t *testing.T) {
	notResume := [][]string{
		{"--model", "sonnet"},
		{"--resumed"},          // prefix of the flag, not the flag
		{"--resume-session"},   // ditto
		{"-rf"},                // not -r
		{"--verbose", "hello"}, // ordinary
		{},
	}

	for _, argv := range notResume {
		if isResumeArgv(argv) {
			t.Errorf("isResumeArgv(%v) = true", argv)
		}
		if shouldPreflightHardLimit(argv) {
			t.Errorf("shouldPreflightHardLimit(%v) = true", argv)
		}
		if got := resumeSessionID(argv); got != "" {
			t.Errorf("resumeSessionID(%v) = %q, want empty", argv, got)
		}
	}
}

// RESUME-003: auto-resume disabled short-circuits every path, including
// an explicit resume argv.
func TestResumableSessionRespectsAutoResumeDisabled(t *testing.T) {
	if _, ok := resumableSession("sess-1", []string{"--resume", "sess-1"}, false, true); ok {
		t.Fatal("auto_resume=false should suppress resuming entirely")
	}
}

// RESUME-004: a bare `--resume` with no id must not be re-emitted on
// relaunch — it would open Claude Code's interactive session picker with
// nobody there to answer.
//
// Note where the safety actually lives: resumeSessionID is an UNGUARDED
// helper that happily returns the next token even when it is a flag. The
// `-` prefix check that makes this safe is in resumableSession, its
// caller. Any future refactor that calls resumeSessionID directly
// inherits the hazard.
func TestBareResumeIsNeverReEmittedButTheGuardIsInTheCaller(t *testing.T) {
	argv := []string{"--resume", "--dangerously-skip-permissions"}

	// relaunchFlags strips the bare resume and keeps the user's flag.
	got := relaunchFlags(argv)
	for _, a := range got {
		if a == "--resume" || a == "-r" {
			t.Fatalf("relaunchFlags kept a bare resume: %v", got)
		}
	}
	if len(got) != 1 || got[0] != "--dangerously-skip-permissions" {
		t.Fatalf("relaunchFlags = %v, want the boolean flag preserved", got)
	}

	// The raw helper is unguarded: it returns the following FLAG as if
	// it were a session id.
	if id := resumeSessionID(argv); id != "--dangerously-skip-permissions" {
		t.Fatalf("resumeSessionID = %q; the unguarded behavior changed — "+
			"see docs/behavior-inventory.md (RESUME-004)", id)
	}

	// resumableSession is where the guard lives, so the composed
	// behavior is safe: no resume is attempted.
	if sid, ok := resumableSession("", argv, true, false); ok {
		t.Fatalf("a bare resume with no discoverable id resumed with %q", sid)
	}
}

// RESUME-005: the leading-dash guard applies only to a SEPARATED value,
// which is ambiguous between "an id" and "the next flag". An inline value
// is unambiguous by construction, so `--resume=-weird-id` is an id.
func TestInlineValueIsNotSubjectToTheLeadingDashGuard(t *testing.T) {
	// Separated: "-x" is the next flag, not an id.
	if sid, ok := resumableSession("", []string{"--resume", "-x"}, true, false); ok {
		t.Errorf("separated form accepted a flag as an id: %q", sid)
	}
	// Inline: the user said explicitly that this is the value.
	if sid, ok := resumableSession("", []string{"--resume=-x"}, true, false); !ok || sid != "-x" {
		t.Errorf("inline form = (%q,%v), want (-x,true)", sid, ok)
	}
}

// ---------------------------------------------------------------------
// HIST-001 — swap history reads the usage cache by EMAIL (defect B)
// ---------------------------------------------------------------------
// HIST-001 — swap history uses the canonical seat key
// ---------------------------------------------------------------------

// swapHistoryEntry uses the canonical seat key, so an organization seat
// records its real usage.
//
// This was a BUG until #12. The entry was built inline with
// cache[to.Email] — the only raw map index in the tree — which silently
// missed every seat whose CacheKey() is "uuid|org" and recorded zero
// usage for the account just swapped to.
//
// Evolved from `TestSwapHistoryEmailLookupMissesOrgSeats_BUG`, which
// could only pin the mechanism because the call site was unreachable
// without launching a child process. Extracting the helper made the call
// site itself testable.
func TestSwapHistoryEntryUsesTheCanonicalSeatKey(t *testing.T) {
	five := usage.Window{Utilization: 42}
	seven := usage.Window{Utilization: 63}

	cases := []struct {
		name string
		to   store.Account
	}{
		{
			name: "organization seat",
			to:   store.Account{Slot: 2, Email: "alice@example.com", UUID: "u-alice", OrgUUID: "org-corp"},
		},
		{
			name: "legacy seat keyed by email",
			to:   store.Account{Slot: 3, Email: "bob@example.com"},
		},
		{
			name: "org-only seat",
			to:   store.Account{Slot: 4, Email: "carol@example.com", OrgUUID: "org-solo"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cache := usage.Cache{
				c.to.CacheKey(): usage.AccountUsage{FiveHour: &five, SevenDay: &seven},
			}
			from := store.Account{Slot: 1, Email: "from@example.com"}
			p := &pending{
				trigger:   history.TriggerThreshold,
				reason:    "5h utilization 95% >= threshold 90%",
				fromUsage: usage.AccountUsage{FiveHour: &usage.Window{Utilization: 95}},
			}

			got := swapHistoryEntry(from, c.to, p, "sess-1", "/tmp/proj", cache)

			if got.ToUsage5h != 42 {
				t.Errorf("ToUsage5h = %v, want 42 (seat key %q)", got.ToUsage5h, c.to.CacheKey())
			}
			if got.ToUsage7d != 63 {
				t.Errorf("ToUsage7d = %v, want 63", got.ToUsage7d)
			}
			if got.FromUsage5h != 95 {
				t.Errorf("FromUsage5h = %v, want 95", got.FromUsage5h)
			}
			if got.From != from.Email || got.To != c.to.Email {
				t.Errorf("From/To = %q/%q, want %q/%q", got.From, got.To, from.Email, c.to.Email)
			}
			if got.Trigger != history.TriggerThreshold || got.SessionID != "sess-1" || got.CWD != "/tmp/proj" {
				t.Errorf("metadata not carried through: %+v", got)
			}
		})
	}
}

// HIST-003: a missing cache entry yields zeroes rather than failing. The
// history log is best-effort and must never block a swap.
func TestSwapHistoryEntryToleratesAMissingCacheEntry(t *testing.T) {
	to := store.Account{Slot: 2, Email: "alice@example.com", UUID: "u-a", OrgUUID: "org-a"}
	from := store.Account{Slot: 1, Email: "from@example.com"}
	p := &pending{trigger: history.TriggerRateLimit}

	for _, cache := range []usage.Cache{nil, {}, {"someone-else": usage.AccountUsage{}}} {
		got := swapHistoryEntry(from, to, p, "", "", cache)
		if got.ToUsage5h != 0 || got.ToUsage7d != 0 {
			t.Errorf("missing entry produced %v/%v, want zeroes", got.ToUsage5h, got.ToUsage7d)
		}
		if got.Trigger != history.TriggerRateLimit {
			t.Errorf("trigger lost: %+v", got)
		}
	}
}

// HIST-004: usage.Cache.Lookup is the single seat-key lookup. A raw
// cache[email] index is what caused HIST-001, so pin the difference.
func TestCacheLookupFallsBackToEmailOnlyForLegacyEntries(t *testing.T) {
	orgSeat := store.Account{Email: "alice@example.com", UUID: "u-a", OrgUUID: "org-a"}
	five := usage.Window{Utilization: 42}
	cache := usage.Cache{orgSeat.CacheKey(): usage.AccountUsage{FiveHour: &five}}

	if _, ok := cache.Lookup(orgSeat.CacheKey(), orgSeat.Email); !ok {
		t.Error("Lookup missed the seat by its canonical key")
	}
	// The raw index that used to be used finds nothing.
	if _, present := cache[orgSeat.Email]; present {
		t.Error("premise moved: the email index now resolves an org seat")
	}

	legacy := usage.Cache{"bob@example.com": usage.AccountUsage{FiveHour: &five}}
	if _, ok := legacy.Lookup("bob@example.com", "bob@example.com"); !ok {
		t.Error("Lookup missed a legacy email-keyed entry")
	}

	var nilCache usage.Cache
	if _, ok := nilCache.Lookup("k", "e"); ok {
		t.Error("Lookup on a nil cache reported a hit")
	}
}

// HIST-002: the control case that explains why HIST-001 went unnoticed.
// For a legacy seat whose CacheKey() falls back to the email, the
// canonical lookup and a raw email index agree — so a single-org pool
// never saw the defect.
func TestSwapHistoryEmailLookupIsCorrectForLegacySeats(t *testing.T) {
	legacy := store.Account{Slot: 1, Email: "bob@example.com"}
	five := usage.Window{Utilization: 12}
	cache := usage.Cache{legacy.CacheKey(): usage.AccountUsage{FiveHour: &five}}

	// Canonical lookup.
	got, ok := cache.Lookup(legacy.CacheKey(), legacy.Email)
	if !ok || utilizationOrZero(got.FiveHour) != 12 {
		t.Fatalf("canonical lookup = %v (ok=%v), want 12", utilizationOrZero(got.FiveHour), ok)
	}
	// The raw email index the old code used agrees here, and only here.
	if utilizationOrZero(cache[legacy.Email].FiveHour) != 12 {
		t.Fatal("legacy seat should also resolve by a raw email index")
	}

	// And end to end through the helper.
	entry := swapHistoryEntry(store.Account{Email: "from@example.com"}, legacy,
		&pending{trigger: history.TriggerManual}, "", "", cache)
	if entry.ToUsage5h != 12 {
		t.Fatalf("swapHistoryEntry ToUsage5h = %v, want 12", entry.ToUsage5h)
	}
}
