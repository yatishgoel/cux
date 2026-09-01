package integrate

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// §49: "PR head differs from reviewed SHA" and "CI from old SHA
// accepted" are two of the listed attacks, and they are the same
// mistake in two places -- trusting a remote's word about which commit
// it is talking about.

func remotePolicy() Policy {
	p := DefaultPolicy()
	p.RequireRemoteCI = true
	return p
}

func TestAPullRequestProposingADifferentCommitBlocks(t *testing.T) {
	s, _, c := captured(t)
	makeReady(t, s, c)

	// The remote is open on a commit somebody pushed after the review.
	if _, err := s.SetRemote(c.ID, RemoteState{
		Stage: RemoteOpen, Number: 42,
		HeadSHA: "cccccccccccccccccccccccccccccccccccccccc",
		CI:      CIPassed, CISHA: "cccccccccccccccccccccccccccccccccccccccc",
	}); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, s, c.ID)
	d := Decide(got, readyPolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Fatal("a pull request proposing a commit nobody reviewed was declared ready. " +
			"Everything that was reviewed was about different code.")
	}
	var blocked bool
	for _, b := range d.Blockers {
		if b.Kind == BlockRemote {
			blocked = true
		}
	}
	if !blocked {
		t.Errorf("nothing blocked on the mismatched head: %+v", d.Blockers)
	}
}

func TestAPullRequestOnTheReviewedCommitDoesNotBlock(t *testing.T) {
	s, _, c := captured(t)
	makeReady(t, s, c)
	if _, err := s.SetRemote(c.ID, RemoteState{
		Stage: RemoteOpen, Number: 7, HeadSHA: c.Facts.Head,
		CI: CIPassed, CISHA: c.Facts.Head,
	}); err != nil {
		t.Fatal(err)
	}
	d := Decide(mustGet(t, s, c.ID), readyPolicy(), DriftReport{Drift: DriftNone})
	if !d.Ready {
		t.Errorf("a pull request on exactly the reviewed commit blocked:\n%s", d.Describe())
	}
}

// §35: "CI passed yesterday" is not an answer about today's commit.
func TestCIFromAnEarlierCommitIsNotAccepted(t *testing.T) {
	s, _, c := captured(t)
	makeReady(t, s, c)
	if _, err := s.SetRemote(c.ID, RemoteState{
		Stage: RemoteOpen, Number: 8, HeadSHA: c.Facts.Head,
		CI:    CIPassed,
		CISHA: "dddddddddddddddddddddddddddddddddddddddd", // an earlier push
	}); err != nil {
		t.Fatal(err)
	}
	got := mustGet(t, s, c.ID)
	if got.Remote.CIFreshFor(got.Facts.Head) {
		t.Fatal("a CI result about a different commit reported itself fresh")
	}
	d := Decide(got, remotePolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Fatal("a green tick from an earlier commit satisfied the remote-CI requirement")
	}
	var blocked bool
	for _, b := range d.Blockers {
		if b.Kind == BlockCI {
			blocked = true
		}
	}
	if !blocked {
		t.Errorf("nothing blocked on the stale CI: %+v", d.Blockers)
	}
}

func TestRequiringRemoteCIWithNoPullRequestBlocks(t *testing.T) {
	s, _, c := captured(t)
	makeReady(t, s, c)
	d := Decide(mustGet(t, s, c.ID), remotePolicy(), DriftReport{Drift: DriftNone})
	if d.Ready {
		t.Error("remote CI was required and there is no pull request, yet the " +
			"candidate was ready")
	}
}

// §39: an API returning success is not integration.
func TestMarkingIntegratedNeedsTheTargetToActuallyContainTheWork(t *testing.T) {
	s, _, c := captured(t)

	if _, err := s.MarkIntegrated(c.ID, 0, "", true); err == nil {
		t.Error("a candidate was marked integrated with no observed target commit")
	}
	_, err := s.MarkIntegrated(c.ID, 0, "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", false)
	if err == nil {
		t.Fatal("a candidate was marked integrated while the target does not contain " +
			"its work. An API result is not integration.")
	}
	if !strings.Contains(err.Error(), "not integration") {
		t.Errorf("the refusal does not explain: %v", err)
	}
	got := mustGet(t, s, c.ID)
	if got.Stage == StageIntegrated {
		t.Error("the refused call changed the stage anyway")
	}

	if _, err := s.MarkIntegrated(c.ID, 0, "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", true); err != nil {
		t.Fatalf("a genuine integration was refused: %v", err)
	}
	if mustGet(t, s, c.ID).Stage != StageIntegrated {
		t.Error("stage did not advance")
	}
}

// A reviewer must know it is not seeing everything.
func TestATruncatedDiffSaysSo(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	// A change far larger than the pack will carry.
	var big strings.Builder
	big.WriteString("package app\n\n")
	for i := 0; i < 20000; i++ {
		big.WriteString("// a line of padding that makes this diff enormous\n")
	}
	r.branchWithChange("feature", big.String())
	s := store(t, r)
	c, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"})
	if err != nil {
		t.Fatal(err)
	}
	rp, err := BuildReviewPack(r.dir, c, "make it big", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rp.DiffTruncated {
		t.Fatalf("a %d-byte change was not truncated at %d", len(rp.Diff), MaxDiffBytes)
	}
	text := rp.Render()
	if !strings.Contains(text, "TRUNCATED") {
		t.Fatal("the reviewer was handed a truncated diff with nothing saying so. " +
			"It would approve code it never saw.")
	}
	if !strings.Contains(text, "not seeing the whole change") {
		t.Errorf("the warning does not say what it means:\n%s", text[len(text)-400:])
	}
}

// The same durability rule as every other store.
func TestACorruptCandidateStoreIsRefusedRatherThanReset(t *testing.T) {
	isolateHome(t)
	r := newRepo(t)
	r.branchWithChange("feature", "package app\n")
	s := store(t, r)
	if _, err := s.Capture(CaptureOptions{TaskID: "t-1", Author: author(), Dir: r.dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}

	truncated := []byte(`{"version":1,"candidates":[{"id":"cand-0`)
	if err := os.WriteFile(s.file, truncated, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a truncated store did not report corruption: %v", err)
	}
	after, err := os.ReadFile(s.file)
	if err != nil || string(after) != string(truncated) {
		t.Errorf("the corrupt file was modified or removed")
	}

	future := []byte(`{"version":99,"candidates":[]}`)
	if err := os.WriteFile(s.file, future, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(); !errors.Is(err, ErrVersion) {
		t.Fatalf("a version-99 store was accepted: %v", err)
	}
	// A write must refuse too, or "left alone" lasts until the next
	// capture -- and every reviewed candidate would vanish.
	if _, err := s.Capture(CaptureOptions{TaskID: "t-2", Author: author(), Dir: r.dir, Target: "main"}); !errors.Is(err, ErrVersion) {
		t.Errorf("a capture onto a future store did not refuse: %v", err)
	}
	nowFile, _ := os.ReadFile(s.file)
	if string(nowFile) != string(future) {
		t.Errorf("the future store was overwritten")
	}
}

func TestRemoteStateIsAbsentNotEmptyWhenThereIsNoPullRequest(t *testing.T) {
	var r *RemoteState
	if r.HeadMatches("abc") {
		t.Error("a nil remote matched a head")
	}
	if r.CIFreshFor("abc") {
		t.Error("a nil remote reported fresh CI")
	}
	if r.Describe() != "no pull request" {
		t.Errorf("Describe = %q", r.Describe())
	}
	_ = time.Now
}
