package ownership

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// domain points this process's ownership domain at a temp directory and
// returns it. Every test needs it: the real domain is anchored on the
// passwd home and does not follow HOME.
func domain(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "domain")
	t.Setenv(EnvDomain, dir)
	return dir
}

func claim(t *testing.T, root, account, workspace string, slot int) Claim {
	t.Helper()
	abs := filepath.Join(t.TempDir(), root)
	if err := os.MkdirAll(abs, 0o700); err != nil {
		t.Fatal(err)
	}
	return ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: account, WorkspaceID: workspace,
	}, abs, slot)
}

// never says the owning root still holds the account, which is what a
// live owner looks like.
func never(Claim) (bool, error) { return true, nil }

// gone says the owner's root no longer records it: a crashed capture.
func gone(Claim) (bool, error) { return false, nil }

// Root A owns an account; root B is refused.
//
// The failure this prevents: both roots hold a copy of one rotating,
// single-use refresh token, and whichever refreshes first signs the
// other out along with the user's native login.
func TestASecondRootCannotOwnAnAccountTheFirstAlreadyOwns(t *testing.T) {
	domain(t)
	a := claim(t, "rootA", "user-x", "ws-1", 1)
	b := claim(t, "rootB", "user-x", "ws-1", 1)

	if err := Reserve(a, never); err != nil {
		t.Fatal(err)
	}
	err := Reserve(b, never)
	if !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("Reserve(rootB) = %v, want ErrOwnedElsewhere", err)
	}
	// And the refusal names the holder, because a user who cannot find
	// the other installation cannot resolve this.
	if !strings.Contains(err.Error(), a.Root) {
		t.Errorf("the refusal does not name the owning root: %v", err)
	}
}

// Different workspaces of one account are different logins, and both
// may be owned.
func TestTwoWorkspacesOfOneAccountAreSeparatelyOwnable(t *testing.T) {
	domain(t)
	a := claim(t, "rootA", "user-x", "ws-1", 1)
	b := claim(t, "rootB", "user-x", "ws-2", 1)

	if err := Reserve(a, never); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(b, never); err != nil {
		t.Fatalf("a different workspace was refused: %v", err)
	}
}

// Two genuinely different accounts that happen to share an email are
// two owners. Email is not identity — the store already refuses to
// treat it as such, and this must agree.
func TestTwoAccountsSharingAnEmailAreSeparatelyOwnable(t *testing.T) {
	domain(t)
	a := claim(t, "rootA", "user-one", "ws-1", 1)
	b := claim(t, "rootB", "user-two", "ws-1", 1)

	if err := Reserve(a, never); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(b, never); err != nil {
		t.Fatalf("a genuinely different account was refused: %v", err)
	}
}

// Omitting the workspace must not be a way around ownership.
//
// THIS TEST ASSERTED THE OPPOSITE AND WAS WRONG. Its first version said
// a claim with no workspace is "a DIFFERENT identity from one with a
// workspace, exactly as codexstore treats it" — and codexstore treats
// it as the SAME. sameAccount makes an empty workspace a wildcard,
// deliberately, calling it "the permissive direction on the one
// question that must never be answered permissively by accident".
//
// Independent review reproduced the consequence with a real binary:
// root A captures a login before it has a workspace, root B captures
// the same chatgpt_user_id after the user joins one, and both succeed
// with byte-identical refresh tokens on disk — while a single root
// refuses exactly that. The cross-root guard was weaker than the
// in-root guard on the very axis it existed to close.
//
// Both orders are tested, because a wildcard has to work from either
// side.
func TestOmittingTheWorkspaceIsNotAWayAroundOwnership(t *testing.T) {
	t.Run("no workspace first", func(t *testing.T) {
		domain(t)
		if err := Reserve(claim(t, "rootA", "user-x", "", 1), never); err != nil {
			t.Fatal(err)
		}
		if err := Reserve(claim(t, "rootB", "user-x", "ws-1", 1), never); !errors.Is(err, ErrOwnedElsewhere) {
			t.Fatalf("a workspace-bearing claim slipped past a wildcard owner: %v", err)
		}
	})
	t.Run("workspace first", func(t *testing.T) {
		domain(t)
		if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err != nil {
			t.Fatal(err)
		}
		if err := Reserve(claim(t, "rootB", "user-x", "", 1), never); !errors.Is(err, ErrOwnedElsewhere) {
			t.Fatalf("a wildcard claim slipped past a workspace-bearing owner: %v", err)
		}
	})
	// And the relation is NOT transitive, which is why it cannot be a
	// key: two DIFFERENT workspaces of one account remain separately
	// ownable even though each conflicts with the empty spelling.
	t.Run("two real workspaces stay separate", func(t *testing.T) {
		domain(t)
		if err := Reserve(claim(t, "rootA", "user-x", "ws-1", 1), never); err != nil {
			t.Fatal(err)
		}
		if err := Reserve(claim(t, "rootB", "user-x", "ws-2", 1), never); err != nil {
			t.Fatalf("two genuinely distinct workspaces were merged: %v", err)
		}
	})
}

// conflicts must agree with codexstore.sameAccount, case by case.
//
// If the two ever disagree, an account is one identity to the store and
// a different one to ownership — and that gap is exactly where a second
// writer appears.
func TestConflictsMatchesTheStoresNotionOfOneAccount(t *testing.T) {
	c := func(account, workspace string) Claim {
		return Claim{Provider: provider.Codex, AccountID: account, WorkspaceID: workspace}
	}
	for _, tc := range []struct {
		name string
		a, b Claim
		want bool
	}{
		{"identical", c("x", "w"), c("x", "w"), true},
		{"different accounts", c("x", "w"), c("y", "w"), false},
		{"empty workspace is a wildcard", c("x", ""), c("x", "w"), true},
		{"wildcard the other way", c("x", "w"), c("x", ""), true},
		{"both empty", c("x", ""), c("x", ""), true},
		{"two real workspaces", c("x", "w1"), c("x", "w2"), false},
		{"case folded account", c("X", "w"), c("x", "w"), true},
		{"case folded workspace", c("x", "W"), c("x", "w"), true},
		{"spacing folded", c("  x  ", "w"), c("x", " w"), true},
	} {
		if got := conflicts(tc.a, tc.b); got != tc.want {
			t.Errorf("conflicts(%q/%q, %q/%q) = %v, want %v",
				tc.a.AccountID, tc.a.WorkspaceID, tc.b.AccountID, tc.b.WorkspaceID, got, tc.want)
		}
	}
	// Two providers are never one owner.
	if conflicts(Claim{Provider: provider.Codex, AccountID: "x"}, Claim{Provider: provider.Claude, AccountID: "x"}) {
		t.Error("two providers were treated as one owner")
	}
}

// Cosmetic differences in an account id are the same account.
func TestCosmeticAccountIdDifferencesCannotCreateASecondOwner(t *testing.T) {
	domain(t)
	if err := Reserve(claim(t, "rootA", "User-X", "WS-1", 1), never); err != nil {
		t.Fatal(err)
	}
	for _, spelling := range [][2]string{
		{"user-x", "ws-1"},
		{"  user-x  ", "ws-1"},
		{"USER-X", "  WS-1"},
	} {
		c := claim(t, "rootB", spelling[0], spelling[1], 1)
		if err := Reserve(c, never); !errors.Is(err, ErrOwnedElsewhere) {
			t.Errorf("Reserve(%q,%q) = %v, want ErrOwnedElsewhere", spelling[0], spelling[1], err)
		}
	}
}

// A crash between reserving and committing must not poison the account.
//
// Reserve runs before the credential is copied, so a process that dies
// in between leaves a claim its root does not back. The staleness rule
// is what makes that reclaimable rather than permanent.
func TestACrashedReservationIsReclaimable(t *testing.T) {
	domain(t)
	dead := claim(t, "rootA", "user-x", "ws-1", 1)
	if err := Reserve(dead, never); err != nil {
		t.Fatal(err)
	}

	// While the owner still records it, nobody else may have it.
	other := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(other, never); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("a live claim was taken over: %v", err)
	}
	// Once the owner no longer records it, it is free.
	if err := Reserve(other, gone); err != nil {
		t.Fatalf("a stale claim was not reclaimable: %v", err)
	}
	got, found, err := Holder(other)
	if err != nil || !found {
		t.Fatalf("Holder after reclaim: found=%v err=%v", found, err)
	}
	if !sameRoot(got.Root, other.Root) {
		t.Errorf("the claim still names %s, want %s", got.Root, other.Root)
	}
}

// An owner cux cannot READ is still an owner.
//
// Fail closed: the alternative is that unmounting a volume, or a
// permissions change, silently frees somebody else's credential.
func TestAnUnreadableOwnerIsNotTreatedAsAbsent(t *testing.T) {
	domain(t)
	held := claim(t, "rootA", "user-x", "ws-1", 1)
	if err := Reserve(held, never); err != nil {
		t.Fatal(err)
	}
	unreadable := func(Claim) (bool, error) { return false, errors.New("volume not mounted") }

	other := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(other, unreadable); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("an unreadable owner was treated as absent: %v", err)
	}
}

// The same root re-reserving its own account is not a second owner —
// it is a retry, and refusing it would make a crashed capture
// unrepeatable from the machine that crashed.
func TestTheSameRootMayReReserveItsOwnAccount(t *testing.T) {
	domain(t)
	c := claim(t, "rootA", "user-x", "ws-1", 1)
	if err := Reserve(c, never); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(c, never); err != nil {
		t.Fatalf("a root could not re-reserve its own account: %v", err)
	}
}

// Release frees the account, and only for the root that holds it.
func TestOnlyTheOwningRootCanRelease(t *testing.T) {
	domain(t)
	mine := claim(t, "rootA", "user-x", "ws-1", 1)
	theirs := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(mine, never); err != nil {
		t.Fatal(err)
	}
	if err := Release(theirs); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("a foreign root released a claim it did not hold: %v", err)
	}
	if err := Release(mine); err != nil {
		t.Fatal(err)
	}
	if _, found, err := Holder(mine); err != nil || found {
		t.Errorf("the claim survived its release: found=%v err=%v", found, err)
	}
	// Releasing twice is not an error: removal has to be repeatable.
	if err := Release(mine); err != nil {
		t.Errorf("a second release errored: %v", err)
	}
	// And now another root may have it.
	if err := Reserve(theirs, never); err != nil {
		t.Errorf("a released account was not re-ownable: %v", err)
	}
}

// A claim that arrived inside a synced home directory is not this
// machine's to reclaim: the root path it names means something else
// here, so the staleness rule must not consult it.
func TestAClaimFromAnotherMachineIsNotSilentlyReclaimed(t *testing.T) {
	domain(t)
	foreign := claim(t, "rootA", "user-x", "ws-1", 1)

	oldHost := hostname
	hostname = func() string { return "some-other-machine" }
	if err := Reserve(foreign, never); err != nil {
		hostname = oldHost
		t.Fatal(err)
	}
	hostname = oldHost

	mine := claim(t, "rootB", "user-x", "ws-1", 1)
	// gone would reclaim it if the host were ignored.
	if err := Reserve(mine, gone); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("a claim from another machine was reclaimed: %v", err)
	}
}

// A cux root that MOVED must still be able to release its own claim.
//
// Review reproduced the previous behaviour as data loss plus a
// permanent lock-out: rename a root (an XDG_DATA_HOME change, a
// restore to a new path — both listed as covered cases) and Release
// compared the new root against a recorded path that no longer exists.
// sameRoot falls back to os.SameFile, which needs both to exist, so it
// could never match again. The credential was deleted anyway, the user
// was told the removal FAILED, and no root could ever re-add the
// account.
func TestARootThatMovedCanStillReleaseItsClaim(t *testing.T) {
	domain(t)
	base := t.TempDir()
	oldRoot := filepath.Join(base, "before")
	newRoot := filepath.Join(base, "after")
	if err := os.MkdirAll(oldRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	held := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-1",
	}, oldRoot, 1)
	if err := Reserve(held, never); err != nil {
		t.Fatal(err)
	}

	// The root moves.
	if err := os.Rename(oldRoot, newRoot); err != nil {
		t.Fatal(err)
	}
	moved := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-1",
	}, newRoot, 1)

	if err := Release(moved); err != nil {
		t.Fatalf("a moved root could not release its own claim: %v", err)
	}
	if _, found, err := Holder(moved); err != nil || found {
		t.Errorf("the claim survived: found=%v err=%v", found, err)
	}
	// And the account is capturable again from the new location.
	if err := Reserve(moved, never); err != nil {
		t.Errorf("the moved root could not re-reserve: %v", err)
	}
}

// A claim whose owning root was DELETED is reclaimable.
//
// The strongest evidence there is that nobody holds something, and the
// previous code treated it as the weakest: an absent root produced an
// error, every error became "still held", and the account was locked
// out for good — while the refusal message invited the user to "remove
// its slot there", which a reader can reasonably do by deleting the
// other installation.
func TestAClaimWhoseRootWasDeletedIsReclaimable(t *testing.T) {
	domain(t)
	base := t.TempDir()
	deadRoot := filepath.Join(base, "deleted")
	if err := os.MkdirAll(deadRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-1",
	}, deadRoot, 1)
	if err := Reserve(dead, never); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(deadRoot); err != nil {
		t.Fatal(err)
	}

	// `never` says the owner still holds it — and it must not be
	// consulted, because the root is gone.
	other := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(other, never); err != nil {
		t.Fatalf("a claim whose root was deleted was not reclaimable: %v", err)
	}
}

// The same, when the claim also came from another machine. A renamed
// host, a DHCP change, or a container's fresh random hostname must not
// make a dead claim immortal.
func TestADeletedRootIsReclaimableEvenFromAnotherHost(t *testing.T) {
	domain(t)
	base := t.TempDir()
	deadRoot := filepath.Join(base, "deleted")
	if err := os.MkdirAll(deadRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-1",
	}, deadRoot, 1)

	old := hostname
	hostname = func() string { return "a-machine-that-no-longer-exists" }
	err := Reserve(dead, never)
	hostname = old
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(deadRoot); err != nil {
		t.Fatal(err)
	}

	other := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(other, never); err != nil {
		t.Fatalf("a foreign-host claim with a deleted root stayed immortal: %v", err)
	}
}

// A claim from another machine whose root DOES exist here is still not
// this machine's to reclaim: the path means something else here.
func TestAForeignHostClaimWithALiveRootIsStillProtected(t *testing.T) {
	domain(t)
	foreign := claim(t, "rootA", "user-x", "ws-1", 1) // its root exists

	old := hostname
	hostname = func() string { return "some-other-machine" }
	err := Reserve(foreign, never)
	hostname = old
	if err != nil {
		t.Fatal(err)
	}

	mine := claim(t, "rootB", "user-x", "ws-1", 1)
	if err := Reserve(mine, gone); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("a live foreign-host claim was reclaimed: %v", err)
	}
}

// A control character in any claim field makes the registry
// untrustworthy, so a hostile claim cannot be read back and rendered.
func TestAClaimWithControlCharactersIsRefused(t *testing.T) {
	for _, f := range []struct{ name, account, workspace, host string }{
		{"account", "user\x1b[2K", "w", "h"},
		{"workspace", "user", "w\n", "h"},
		{"host", "user", "w", "h\rCopied"},
	} {
		t.Run(f.name, func(t *testing.T) {
			domain(t)
			c := ClaimFor(provider.AccountRef{
				Provider: provider.Codex, AccountID: f.account, WorkspaceID: f.workspace,
			}, filepath.Join(t.TempDir(), "r"), 1)
			c.Host = f.host
			// Reserve overwrites Host, so this asserts on valid() via
			// the fields it does not overwrite plus a direct check.
			if err := c.valid(); err == nil {
				t.Errorf("a claim holding a control character was accepted")
			}
		})
	}
}

// A wildcard claim must not be granted alongside a live foreign one.
//
// conflicts is deliberately non-transitive: (X,"") conflicts with both
// (X,"ws1") and (X,"ws2") while those two do not conflict with each
// other. Reserve used to act on the FIRST conflicting claim and return,
// so replacing a stale one left a second, live conflict untouched —
// granting a wildcard claim beside a foreign owner, two roots on one
// refresh lifecycle. It also left the registry recording one account
// twice, which load() then refuses, bricking the domain for every
// account in it including the escape hatch.
//
// Review reproduced both with a real binary.
func TestAWildcardClaimCannotSlipPastASecondConflict(t *testing.T) {
	domain(t)
	base := t.TempDir()

	// A stale claim first in the list: its root is gone.
	deadRoot := filepath.Join(base, "dead")
	if err := os.MkdirAll(deadRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-one",
	}, deadRoot, 1)
	if err := Reserve(dead, never); err != nil {
		t.Fatal(err)
	}

	// A live claim on a different workspace of the same account: legal,
	// and it must survive.
	live := claim(t, "live", "user-x", "ws-two", 1)
	if err := Reserve(live, never); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(deadRoot); err != nil {
		t.Fatal(err)
	}

	// The wildcard conflicts with both. The first is stale; the second
	// is not, so this must be refused.
	wildcard := claim(t, "wild", "user-x", "", 1)
	if err := Reserve(wildcard, never); !errors.Is(err, ErrOwnedElsewhere) {
		t.Fatalf("a wildcard claim was granted beside a live owner: %v", err)
	}

	// And the registry is still readable: it must not have been left
	// recording one account twice, which is what bricked the domain.
	//
	// The stale claim is still there, and that is correct: a REFUSED
	// Reserve makes no mutation at all, so it does not tidy up on its
	// way out. It is reclaimed when someone legitimately takes ws-one.
	claims, err := List()
	if err != nil {
		t.Fatalf("the registry was left unreadable: %v", err)
	}
	var liveSurvived bool
	for _, c := range claims {
		if sameRoot(c.Root, live.Root) {
			liveSurvived = true
		}
		if sameRoot(c.Root, wildcard.Root) {
			t.Errorf("the refused wildcard was recorded anyway: %+v", c)
		}
	}
	if !liveSurvived {
		t.Errorf("the live owner's claim was dropped by a refused Reserve: %+v", claims)
	}
}

// Release must remove THIS root's claim, not a conflicting one that
// belongs to somebody else.
//
// Under the wildcard rule a conflicting claim need not be the caller's,
// and the first-match version deleted another root's claim while
// leaving the caller's behind as a phantom owner.
//
// The registry is written by hand, because Reserve now refuses to
// CREATE this state — which is the point of the other fix. A hand edit,
// a synced home, or an older build still can, and those are exactly the
// inputs load() exists to survive.
func TestReleaseRemovesTheCallersOwnClaim(t *testing.T) {
	dir := domain(t)
	base := t.TempDir()

	deadRoot := filepath.Join(base, "dead") // conflicts with mine, root gone
	myRoot := filepath.Join(base, "mine")   // ours
	if err := os.MkdirAll(myRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	// Two workspaces of one account: legal, coexisting, and a READABLE
	// registry — they do not conflict with each other. Both conflict
	// with a wildcard, which is the shape that makes "first match wins"
	// pick the wrong one.
	seedRegistry(t, dir, []Claim{
		{Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-one", Root: deadRoot, Slot: 1, Host: hostname()},
		{Provider: provider.Codex, AccountID: "user-x", WorkspaceID: "ws-two", Root: myRoot, Slot: 1, Host: hostname()},
	})

	// Our slot records no workspace, so the claim we release is a
	// wildcard — which conflicts with BOTH entries.
	mine := ClaimFor(provider.AccountRef{
		Provider: provider.Codex, AccountID: "user-x",
	}, myRoot, 1)
	if err := Release(mine); err != nil {
		t.Fatal(err)
	}

	claims, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range claims {
		if sameRoot(c.Root, myRoot) {
			t.Errorf("Release left the caller's own claim behind: %+v", c)
		}
	}
	// And it must not have taken the other root's instead.
	var otherSurvived bool
	for _, c := range claims {
		if filepath.Clean(c.Root) == filepath.Clean(deadRoot) {
			otherSurvived = true
		}
	}
	if !otherSurvived {
		t.Errorf("Release deleted a different root's claim: %+v", claims)
	}
}

// seedRegistry writes a registry directly, for states Reserve refuses
// to create but a hand edit or a synced home can still produce.
func seedRegistry(t *testing.T, dir string, claims []Claim) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range claims {
		if claims[i].ClaimedAt.IsZero() {
			claims[i].ClaimedAt = time.Now().UTC()
		}
	}
	b, err := json.MarshalIndent(registry{Version: registryVersion, Claims: claims}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, registryFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}
