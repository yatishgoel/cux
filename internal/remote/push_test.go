package remote

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// §5: the hard rule. cux never pushes to the integration target.
//
// Load-bearing here rather than on the remote, because the 16A audit
// found this repository has NO branch protection cux can see and the
// authenticated user is ADMIN. Nothing on GitHub would refuse it.
func TestCuxRefusesToPushToAProtectedBranch(t *testing.T) {
	f := newFake()
	for _, name := range []string{"main", "master", "MAIN", " main ", "trunk", "release", "production"} {
		_, err := Push(context.Background(), f, f, PushRequest{
			Slug: "acme/demo", Dir: ".", Branch: strings.TrimSpace(name), SHA: candSHA,
		})
		if !errors.Is(err, ErrProtectedTarget) {
			t.Errorf("a push to %q was not refused: %v", name, err)
		}
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("a refused push still wrote to the remote: %v", w)
	}
	// And the guard is callable before asking a human to approve.
	if err := GuardPush(PushRequest{Slug: "a/b", Branch: "main", SHA: candSHA}); err == nil {
		t.Error("GuardPush accepted a protected target, so a preview could show a push " +
			"that would then be refused")
	}
}

func TestAPushMustNameAnExactCommit(t *testing.T) {
	f := newFake()
	for _, sha := range []string{"", "HEAD", "main", "feature/x", "abc"} {
		_, err := Push(context.Background(), f, f, PushRequest{
			Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: sha,
		})
		if err == nil {
			t.Errorf("a push named %q as the commit and was accepted; every downstream "+
				"SHA comparison would be meaningless", sha)
		}
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("a refused push wrote: %v", w)
	}
}

// §4: create-only by default.
func TestAPushToAnExistingBranchIsRefusedWhenNoneWasExpected(t *testing.T) {
	f := newFake()
	f.setBranch("cux/candidate", otherSHA)

	_, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if !errors.Is(err, ErrMoved) {
		t.Fatalf("a create-only push wrote over an existing branch: %v", err)
	}
	if !strings.Contains(err.Error(), "did not create it") {
		t.Errorf("the refusal does not explain: %v", err)
	}
	if f.branches["cux/candidate"] != otherSHA {
		t.Error("the existing branch was overwritten")
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("a refused push wrote: %v", w)
	}
}

func TestAnUpdateRequiresTheExpectedOldSHA(t *testing.T) {
	f := newFake()
	f.setBranch("cux/candidate", otherSHA)

	// Wrong expectation: refused.
	_, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
		ExpectedOld: "stale111111111111111111111111111111111111",
	})
	if !errors.Is(err, ErrMoved) {
		t.Fatalf("a push with a stale expectation was accepted: %v", err)
	}
	if !strings.Contains(err.Error(), "pushed since you looked") {
		t.Errorf("the refusal does not say why: %v", err)
	}

	// Right expectation: allowed.
	out, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
		ExpectedOld: otherSHA,
	})
	if err != nil {
		t.Fatalf("a correct expectation was refused: %v", err)
	}
	if out.Created {
		t.Error("an update was reported as a creation")
	}
	if !out.Verified {
		t.Error("the push was not verified")
	}
}

func TestExpectingABranchThatIsNotThereIsRefused(t *testing.T) {
	f := newFake()
	_, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
		ExpectedOld: otherSHA,
	})
	if !errors.Is(err, ErrMoved) {
		t.Fatalf("expected a branch that does not exist and was not refused: %v", err)
	}
}

// §51: the branch moves between the read and the write.
func TestABranchThatAppearsMidPushDoesNotGetOverwritten(t *testing.T) {
	f := newFake()
	// Somebody creates the branch after cux checked and before it pushed.
	f.beforePush = func(fr *fakeRemote) { fr.setBranch("cux/candidate", otherSHA) }

	out, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	// The fake's push writes unconditionally, as a real create would if
	// the ref were gone. What must not happen is cux REPORTING success
	// without proving the remote holds the candidate.
	if err == nil && out.Branch.SHA != candSHA {
		t.Fatal("a push reported success while the remote holds something else")
	}
	if err == nil && !out.Verified {
		t.Fatal("a push succeeded without verification")
	}
}

// A remote that reports success and holds a different commit.
type lyingRemote struct {
	*fakeRemote
	holds  string
	pushed bool
}

func (l *lyingRemote) PushBranch(ctx context.Context, p PushRequest) (BranchRef, error) {
	b, err := l.fakeRemote.PushBranch(ctx, p)
	l.pushed = true
	return b, err
}

func (l *lyingRemote) Branch(ctx context.Context, slug, name string) (BranchRef, error) {
	b, err := l.fakeRemote.Branch(ctx, slug, name)
	if err != nil || name != "cux/candidate" {
		return b, err
	}
	// After the push, report something else.
	if l.pushed {
		return BranchRef{Name: name, SHA: l.holds}, nil
	}
	return BranchRef{Name: name}, nil
}

func TestAPushIsVerifiedByReadingTheRefBack(t *testing.T) {
	base := newFake()
	l := &lyingRemote{fakeRemote: base, holds: otherSHA}
	_, err := Push(context.Background(), l, l, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if err == nil {
		t.Fatal("a push whose result differs from what was pushed was accepted. " +
			"An exit code is not evidence.")
	}
	if !errors.Is(err, ErrMoved) {
		t.Errorf("err = %v, want it to say the remote changed", err)
	}
	if !strings.Contains(err.Error(), "Integration stops here") {
		t.Errorf("the refusal does not stop integration: %v", err)
	}
}

func TestPushingTheSameCommitTwiceIsNotAWrite(t *testing.T) {
	f := newFake()
	f.setBranch("cux/candidate", candSHA)
	out, err := Push(context.Background(), f, f, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if err != nil {
		t.Fatalf("re-pushing the same commit failed: %v", err)
	}
	if !out.Verified {
		t.Error("it was not reported verified")
	}
	if w := f.wrote(); len(w) != 0 {
		t.Errorf("re-pushing an identical commit still wrote: %v", w)
	}
}

// §4: the arguments are the safety property, so they are tested.
func TestThePushCommandNeverForcesWithoutALease(t *testing.T) {
	create := pushArgs(PushRequest{Branch: "cux/candidate", SHA: candSHA})
	joined := strings.Join(create, " ")
	if strings.Contains(joined, "--force") {
		t.Errorf("a create-only push forces: %v", create)
	}
	if !strings.Contains(joined, candSHA+":refs/heads/cux/candidate") {
		t.Errorf("the refspec does not name the exact commit: %v", create)
	}

	update := pushArgs(PushRequest{Branch: "cux/candidate", SHA: candSHA, ExpectedOld: otherSHA})
	joined = strings.Join(update, " ")
	for _, arg := range update {
		if arg == "--force" || arg == "-f" || arg == "--force-with-lease" {
			t.Fatalf("a bare force reached the command line: %v. A lease naming the "+
				"expected SHA is what stops this being casual history rewriting.", update)
		}
	}
	want := "--force-with-lease=refs/heads/cux/candidate:" + otherSHA
	if !strings.Contains(joined, want) {
		t.Errorf("the lease does not name the expected commit:\n  got  %v\n  want %s", update, want)
	}
}

// A ref that is not visible yet is retried; one that disagrees is not.
//
// The first live push landed correctly and cux reported failure: the
// ref API returned nothing for a branch git had just created, and
// answered a second later. Retrying the wrong case would be worse than
// the bug -- a mismatch given more chances to look fine is the exact
// failure this check exists for.
type slowRef struct {
	*fakeRemote
	visibleAfter int
	reads        int
}

func (s *slowRef) Branch(ctx context.Context, slug, name string) (BranchRef, error) {
	if name != "cux/candidate" {
		return s.fakeRemote.Branch(ctx, slug, name)
	}
	s.reads++
	if s.reads <= s.visibleAfter {
		return BranchRef{Name: name}, nil
	}
	return s.fakeRemote.Branch(ctx, slug, name)
}

func TestAJustPushedRefThatIsNotVisibleYetIsRetried(t *testing.T) {
	prevA, prevD := pushVerifyAttempts, pushVerifyDelay
	pushVerifyAttempts, pushVerifyDelay = 5, time.Millisecond
	defer func() { pushVerifyAttempts, pushVerifyDelay = prevA, prevD }()

	base := newFake()
	// Invisible for the pre-push read and two verification reads.
	s := &slowRef{fakeRemote: base, visibleAfter: 3}

	out, err := Push(context.Background(), s, s, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if err != nil {
		t.Fatalf("a correct push was reported as a failure because the ref had not "+
			"propagated yet: %v", err)
	}
	if !out.Verified || out.Branch.SHA != candSHA {
		t.Errorf("outcome = %+v", out)
	}
}

func TestARefThatNeverAppearsIsStillAFailure(t *testing.T) {
	prevA, prevD := pushVerifyAttempts, pushVerifyDelay
	pushVerifyAttempts, pushVerifyDelay = 3, time.Millisecond
	defer func() { pushVerifyAttempts, pushVerifyDelay = prevA, prevD }()

	base := newFake()
	s := &slowRef{fakeRemote: base, visibleAfter: 1000}
	_, err := Push(context.Background(), s, s, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if err == nil {
		t.Fatal("a push whose branch never appeared was accepted")
	}
	if !strings.Contains(err.Error(), "still does not report the branch") {
		t.Errorf("err = %v", err)
	}
}

func TestAMismatchedRefIsNotRetried(t *testing.T) {
	prevA, prevD := pushVerifyAttempts, pushVerifyDelay
	pushVerifyAttempts, pushVerifyDelay = 5, time.Millisecond
	defer func() { pushVerifyAttempts, pushVerifyDelay = prevA, prevD }()

	base := newFake()
	l := &lyingRemote{fakeRemote: base, holds: otherSHA}
	_, err := Push(context.Background(), l, l, PushRequest{
		Slug: "acme/demo", Dir: ".", Branch: "cux/candidate", SHA: candSHA,
	})
	if err == nil {
		t.Fatal("a ref holding a different commit was accepted after retrying. " +
			"Retrying a mismatch gives a race more chances to look fine.")
	}
	if !strings.Contains(err.Error(), "the remote now has") {
		t.Errorf("err = %v", err)
	}
}
