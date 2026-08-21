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
// RESUME-001 — the --resume=<id> asymmetry (Phase 0 finding)
// ---------------------------------------------------------------------

// relaunchFlags understands both `--resume <id>` and `--resume=<id>`.
// isResumeArgv and shouldPreflightHardLimit scan for the exact tokens
// only, so the `=` form is invisible to them.
//
// User-visible consequence of `cux --resume=abc123`:
//   - no hard-limit preflight before launch (the account is not checked
//     for exhaustion even though this is a resume), and
//   - resumableSession loses its isResumeArgv fallback, so a relaunch
//     after a failure with no completed turn does not resume.
//
// Pins CURRENT behavior. Phase 2 candidate. Do not fix here.
func TestResumeEqualsFormIsInvisibleToIsResumeArgvAndPreflight_BUG(t *testing.T) {
	spaceForm := []string{"--resume", "abc123"}
	equalsForm := []string{"--resume=abc123"}

	// relaunchFlags treats the two forms identically: both are stripped.
	if got := relaunchFlags(spaceForm); len(got) != 0 {
		t.Fatalf("relaunchFlags(space form) = %v, want empty", got)
	}
	if got := relaunchFlags(equalsForm); len(got) != 0 {
		t.Fatalf("relaunchFlags(equals form) = %v, want empty", got)
	}

	// isResumeArgv does not.
	if !isResumeArgv(spaceForm) {
		t.Fatal("isResumeArgv(space form) = false; the premise of this test moved")
	}
	if isResumeArgv(equalsForm) {
		t.Fatal("defect appears fixed: isResumeArgv now understands --resume=<id>. " +
			"Update docs/behavior-inventory.md (RESUME-001) and this test together.")
	}

	// shouldPreflightHardLimit inherits the same blind spot.
	if !shouldPreflightHardLimit(spaceForm) {
		t.Fatal("shouldPreflightHardLimit(space form) = false; the premise moved")
	}
	if shouldPreflightHardLimit(equalsForm) {
		t.Fatal("defect appears fixed: preflight now understands --resume=<id>. " +
			"Update docs/behavior-inventory.md (RESUME-001) and this test together.")
	}

	// resumeSessionID likewise reads only the space form.
	if got := resumeSessionID(spaceForm); got != "abc123" {
		t.Fatalf("resumeSessionID(space form) = %q, want abc123", got)
	}
	if got := resumeSessionID(equalsForm); got != "" {
		t.Fatalf("resumeSessionID(equals form) = %q, want \"\" (current behavior)", got)
	}
}

// RESUME-002: the downstream effect of RESUME-001 on resumableSession.
//
// With a known session id, both forms resume. With NO session id and no
// completed turn, only the space form resumes — the equals form falls
// through to a fresh launch.
func TestResumableSessionInheritsTheEqualsFormBlindSpot(t *testing.T) {
	const sid = "sess-known"

	// A known session id resumes regardless of argv form.
	if got, ok := resumableSession(sid, []string{"--resume=abc"}, true, true); !ok || got != sid {
		t.Fatalf("with a known sid, equals form = (%q,%v), want (%q,true)", got, ok, sid)
	}

	// No session id, no completed turn: the space form still resumes via
	// the isResumeArgv fallback, because a resume argv implies a
	// transcript already exists.
	if got, ok := resumableSession("", []string{"--resume", "abc"}, true, false); !ok || got != "abc" {
		t.Fatalf("space form fallback = (%q,%v), want (\"abc\",true)", got, ok)
	}

	// The equals form does not.
	if got, ok := resumableSession("", []string{"--resume=abc"}, true, false); ok {
		t.Fatalf("equals form fallback = (%q,%v), want no resume (current behavior)", got, ok)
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
