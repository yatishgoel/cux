package remote

import (
	"strings"
	"testing"
)

// §17: the hard invariant. A result from SHA A cannot satisfy SHA B,
// and the branch name is the same in both cases -- which is exactly how
// this goes wrong in real life.
func TestChecksFromOneCommitCannotSatisfyAnother(t *testing.T) {
	green := passing(candSHA, "Go", "Build (linux/arm64)")

	if !green.FreshFor(candSHA) {
		t.Fatal("checks are not fresh for their own commit")
	}
	if green.FreshFor(otherSHA) {
		t.Fatal("checks from one commit reported themselves fresh for another. " +
			"That is 'CI passed yesterday' and the branch name would be identical.")
	}
	if green.FreshFor("") {
		t.Error("checks reported themselves fresh for no commit at all")
	}

	// The container agrees but the runs do not. Checks.SHA records what
	// an adapter ASKED about; the runs record what actually ran.
	mixed := Checks{SHA: candSHA, Runs: []Check{
		{Name: "Go", SHA: otherSHA, Conclusion: CheckSuccess},
	}}
	if mixed.FreshFor(candSHA) {
		t.Error("a Checks whose runs are all about a different commit reported itself " +
			"fresh. The container SHA says what was requested, not what ran.")
	}

	// A run that reports no commit is not evidence against: some
	// sources do not provide one.
	partial := Checks{SHA: candSHA, Runs: []Check{
		{Name: "Go", Conclusion: CheckSuccess},
	}}
	if !partial.FreshFor(candSHA) {
		t.Error("a run with no reported commit was treated as a mismatch")
	}
	// And with runs that name nothing, the CONTAINER's commit is the
	// only evidence there is -- so it has to be checked on its own.
	// Without this case the container comparison is masked by the
	// per-run one and a sabotage of it survives.
	if partial.FreshFor(otherSHA) {
		t.Error("a Checks whose runs name no commit reported itself fresh for a " +
			"commit it does not claim. With nothing on the runs, the container's " +
			"SHA is the only thing that says which commit these are about.")
	}
}

// Pending is not failure, and not merge-ready either (§20).
func TestPendingIsNeitherPassNorFail(t *testing.T) {
	c := Checks{SHA: candSHA, Runs: []Check{
		{Name: "Go", SHA: candSHA, Conclusion: CheckSuccess},
		{Name: "Build", SHA: candSHA, Conclusion: CheckPending},
	}}
	if !c.Pending() {
		t.Error("a queued check was not reported pending")
	}
	if len(c.Failed()) != 0 {
		t.Error("a pending check was counted as a failure")
	}
	if CheckPending.Blocking() {
		t.Error("pending reports itself blocking; it is not a failure")
	}
}

// A cancelled run did not pass.
func TestCancelledBlocks(t *testing.T) {
	if !CheckCancelled.Blocking() {
		t.Error("a cancelled check does not block. Somebody stopped that run, and " +
			"treating it as neutral lets a merge proceed on a run nobody finished.")
	}
	if !CheckFailure.Blocking() {
		t.Error("a failure does not block")
	}
	for _, c := range []CheckConclusion{CheckSuccess, CheckSkipped, CheckNeutral} {
		if c.Blocking() {
			t.Errorf("%q blocks", c)
		}
	}
}

// §19: unknown requirements must not read as "nothing is required".
func TestUnknownRequirementsAreVisible(t *testing.T) {
	c := passing(candSHA, "Go")
	if c.RequirementsKnown {
		t.Fatal("the zero value claims to know which checks are required. On this " +
			"repository the protection endpoint 403s, so that would be a guess.")
	}
	if !strings.Contains(c.Describe(), "UNKNOWN") && !strings.Contains(c.Describe(), "unknown") {
		t.Errorf("the description does not surface that requirements are unknown: %q", c.Describe())
	}

	known := passing(candSHA, "Go")
	known.RequirementsKnown = true
	known.Required = []string{"Go"}
	if strings.Contains(known.Describe(), "unknown") {
		t.Errorf("a known requirement set still says unknown: %q", known.Describe())
	}
}

// The trap the 16A audit found: an unfamiliar conclusion must not pass.
func TestAnUnfamiliarConclusionIsNotAPass(t *testing.T) {
	for status, conclusion := range map[string]string{
		"completed":   "some_future_conclusion",
		"in_progress": "",
		"queued":      "",
		"waiting":     "",
	} {
		got := conclusionOf(status, conclusion)
		if got == CheckSuccess {
			t.Errorf("status=%q conclusion=%q was read as a pass. A future GitHub "+
				"adding a conclusion must not silently satisfy a merge gate.",
				status, conclusion)
		}
	}
	// The ones cux does understand.
	for _, tc := range []struct {
		conclusion string
		want       CheckConclusion
	}{
		{"success", CheckSuccess},
		{"failure", CheckFailure},
		{"timed_out", CheckFailure},
		{"action_required", CheckFailure},
		{"startup_failure", CheckFailure},
		{"cancelled", CheckCancelled},
		{"stale", CheckCancelled},
		{"skipped", CheckSkipped},
		{"neutral", CheckNeutral},
	} {
		if got := conclusionOf("completed", tc.conclusion); got != tc.want {
			t.Errorf("conclusion %q → %q, want %q", tc.conclusion, got, tc.want)
		}
	}
}

// An empty combined status means "unused", never "pending".
//
// The 16A audit observed exactly this: this repository's combined
// status endpoint reports state "pending" with zero entries for a
// commit whose CI finished successfully, because nothing publishes
// commit statuses here. An adapter that believed that field would wait
// forever and never say why.
func TestAnEmptyStatusSetContributesNothing(t *testing.T) {
	// A Checks built only from check-runs, with no statuses merged in.
	c := passing(candSHA, "Go", "Build (linux/arm64)")
	if c.Pending() {
		t.Fatal("checks with no pending runs reported themselves pending. If an " +
			"empty commit-status list added a pending entry, every commit on this " +
			"repository would look unfinished forever.")
	}
	if s := checkState(c); s != "passing" {
		t.Errorf("checkState = %q, want passing", s)
	}
}

func TestCheckStateNamesWhatItSees(t *testing.T) {
	none := Checks{SHA: candSHA}
	if got := checkState(none); got != "none reported" {
		t.Errorf("no checks → %q", got)
	}
	failing := passing(candSHA, "Go")
	failing.Runs = append(failing.Runs, Check{Name: "Build", SHA: candSHA, Conclusion: CheckFailure})
	if got := checkState(failing); got != "failing" {
		t.Errorf("a failure → %q", got)
	}
	pending := passing(candSHA, "Go")
	pending.Runs = append(pending.Runs, Check{Name: "Build", SHA: candSHA, Conclusion: CheckPending})
	if got := checkState(pending); got != "pending" {
		t.Errorf("a pending → %q", got)
	}
}

// §42: a remote's own text never reaches an error string.
func TestRemoteErrorsDoNotCarryResponseBodies(t *testing.T) {
	const secret = "ghp_SUPERSECRETTOKENVALUE0123456789ABCD"
	body := "HTTP 403: {\"message\":\"Bad credentials for " + secret + "\"}"

	err := classify(body, errFake{})
	if err == nil {
		t.Fatal("classify returned nothing")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("a remote response body reached an error string, carrying a token: %v", err)
	}
	if strings.Contains(err.Error(), "Bad credentials for") {
		t.Errorf("the remote's own text was interpolated: %v", err)
	}
	// It still says something useful.
	if !strings.Contains(err.Error(), "cannot do that") {
		t.Errorf("the classification is not actionable: %v", err)
	}

	// The UNCLASSIFIED path, which is where a leak would actually hide.
	//
	// The case above matches a rule and never reaches the fallback, so
	// it proved nothing about it -- a sabotage that made the fallback
	// interpolate stderr survived this test until this case existed.
	unknown := "gh: something nobody anticipated happened, token=" + secret
	err = classify(unknown, errFake{})
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("an unclassified remote failure carried its body into the error, "+
			"with a token in it: %v", err)
	}
	if strings.Contains(err.Error(), "nobody anticipated") {
		t.Errorf("the remote's own text was interpolated on the fallback path: %v", err)
	}
}

type errFake struct{}

func (errFake) Error() string { return "exit status 1" }

// §41: failures are classified, not collapsed.
func TestRemoteFailuresAreClassified(t *testing.T) {
	for body, want := range map[string]error{
		"gh: To get started with GitHub CLI, please run: gh auth login": ErrAuth,
		"API rate limit exceeded":                          ErrRateLimit,
		"HTTP 403: Resource not accessible by integration": ErrPermission,
		"remote: GH006 Protected branch update failed":     ErrProtected,
		"HTTP 404: Not Found":                              ErrNotFound,
		"! [rejected] main -> main (non-fast-forward)":     ErrMoved,
		"Pull request is not mergeable: merge conflict":    ErrConflict,
		"dial tcp: lookup api.github.com: no such host":    ErrNetwork,
	} {
		got := classify(body, errFake{})
		if !errorsIs(got, want) {
			t.Errorf("%q classified as %v, want %v", body, got, want)
		}
	}
}

func errorsIs(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// A commit the remote does not have yet reports no checks, not an error.
//
// Found by running `cux integrate plan` before the push: GitHub answers
// 422 "No commit found for SHA", and treating that as a failure made
// the dry run impossible at the one moment somebody most wants it.
func TestAnUnknownCommitIsClassifiedAsAbsence(t *testing.T) {
	err := classify("gh: No commit found for SHA: abc123 (HTTP 422)", errFake{})
	if !errorsIs(err, ErrNotFound) {
		t.Fatalf("a commit the remote does not have was classified as %v, not absence", err)
	}
}

// And absence of checks is never mistaken for passing checks.
func TestNoChecksIsNotPassingChecks(t *testing.T) {
	none := Checks{SHA: candSHA}
	if len(none.Failed()) != 0 {
		t.Error("no checks reported a failure")
	}
	if none.Pending() {
		t.Error("no checks reported pending")
	}
	if s := checkState(none); s == "passing" {
		t.Fatal("a commit with no checks at all was described as passing. " +
			"propose.nextStep requires at least one run before merge, and this is " +
			"the other half of that.")
	}
}
