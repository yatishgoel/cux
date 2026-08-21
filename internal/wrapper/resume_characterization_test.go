package wrapper

import (
	"testing"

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

// wrapper.go:375 does `toUsageCache[to.Email]` where every other cache
// read in the tree goes through cachedUsage(cache, cacheKey, email).
// For an org seat, whose CacheKey() is "uuid|org", the email lookup
// misses and the swap-history entry silently records zero usage.
//
// The write itself is inside Run's loop and is not reachable without
// launching a child process, so this test pins the MECHANISM at the
// helper level rather than the call site: it shows that the two lookups
// disagree for exactly the account shape the call site uses.
//
// Classification: PINNED_BY_TEST (mechanism) — the call site itself is
// UNTESTABLE WITHOUT SEAM. See docs/behavior-inventory.md.
func TestSwapHistoryEmailLookupMissesOrgSeats_BUG(t *testing.T) {
	orgSeat := store.Account{
		Slot:    2,
		Email:   "alice@example.com",
		UUID:    "u-alice",
		OrgUUID: "org-corp",
	}

	five := usage.Window{Utilization: 42}
	seven := usage.Window{Utilization: 63}
	cache := usage.Cache{
		orgSeat.CacheKey(): usage.AccountUsage{FiveHour: &five, SevenDay: &seven},
	}

	// What the call site does today.
	byEmail := cache[orgSeat.Email]
	// What every other reader in the tree does.
	byKey, found := cachedUsage(cache, orgSeat.CacheKey(), orgSeat.Email)

	if !found {
		t.Fatal("cachedUsage could not find the seat by its cache key; premise moved")
	}
	if utilizationOrZero(byKey.FiveHour) != 42 {
		t.Fatalf("cachedUsage 5h = %v, want 42", utilizationOrZero(byKey.FiveHour))
	}

	if byEmail.FiveHour != nil || byEmail.SevenDay != nil {
		t.Fatal("defect B appears fixed: the email lookup now resolves an org seat. " +
			"Update docs/behavior-inventory.md (HIST-001) and this test together.")
	}
	if utilizationOrZero(byEmail.FiveHour) != 0 || utilizationOrZero(byEmail.SevenDay) != 0 {
		t.Fatal("expected the email lookup to yield zeroes for an org seat")
	}
}

// HIST-002: the control case. For a legacy seat whose CacheKey() FALLS
// BACK to the email, both lookups agree — which is why the defect went
// unnoticed for single-org pools.
func TestSwapHistoryEmailLookupIsCorrectForLegacySeats(t *testing.T) {
	legacy := store.Account{Slot: 1, Email: "bob@example.com"}

	five := usage.Window{Utilization: 12}
	cache := usage.Cache{legacy.CacheKey(): usage.AccountUsage{FiveHour: &five}}

	byEmail := cache[legacy.Email]
	if utilizationOrZero(byEmail.FiveHour) != 12 {
		t.Fatalf("legacy seat email lookup = %v, want 12", utilizationOrZero(byEmail.FiveHour))
	}
}
