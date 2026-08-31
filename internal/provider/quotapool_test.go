package provider

import "testing"

// Two credentials for one account draw on one allowance.
//
// Measured in Phase 11A: the native login and a separately-issued slot
// login for the same canonical account returned rate limits whose reset
// epochs matched to the second. A selector that treated them as two
// pools would present imaginary capacity and would "switch" from an
// exhausted account to itself.
func TestTwoGrantsForOneAccountShareOnePool(t *testing.T) {
	a := AccountRef{Provider: Codex, AccountID: "user-abc", WorkspaceID: "ws-1", Email: "one@example.test"}
	// Same account, different login origin -- and a different email,
	// because the email is a label and must not decide this.
	b := AccountRef{Provider: Codex, AccountID: "user-abc", WorkspaceID: "ws-1", Email: "other@example.test"}

	if !SamePool(a, b) {
		t.Fatal("two grants for one account were treated as two allowances")
	}
	pa, _ := PoolOf(a)
	pb, _ := PoolOf(b)
	if pa.Key() != pb.Key() {
		t.Errorf("pool keys differ: %q vs %q", pa.Key(), pb.Key())
	}
	// And the key holds no email.
	if k := pa.Key(); k == "" || contains(k, "example.test") {
		t.Errorf("the pool key is built from an email: %q", k)
	}
}

// Different accounts are different allowances.
//
// The paired half: "everything shares a pool" would also pass the test
// above and would make a selector never switch at all.
func TestDifferentAccountsAreDifferentPools(t *testing.T) {
	a := AccountRef{Provider: Codex, AccountID: "user-abc", WorkspaceID: "ws-1"}
	b := AccountRef{Provider: Codex, AccountID: "user-xyz", WorkspaceID: "ws-1"}
	if SamePool(a, b) {
		t.Error("two accounts were collapsed into one allowance")
	}
	// And the same account id under two providers is two pools: the
	// ids are minted independently and nothing stops them colliding.
	c := AccountRef{Provider: Claude, AccountID: "user-abc", WorkspaceID: "ws-1"}
	if SamePool(a, c) {
		t.Error("one account id under two providers was treated as one allowance")
	}
}

// Workspace is part of the key, conservatively.
//
// Phase 11A could not rule out that workspace subdivides the pool --
// both readings were the same account AND the same workspace. Including
// it over-splits at worst, which loses capacity cux could have used;
// excluding it would invent capacity that does not exist, and a
// selector acting on invented capacity sends work to an account with
// none.
func TestWorkspaceSubdividesThePoolConservatively(t *testing.T) {
	a := AccountRef{Provider: Codex, AccountID: "user-abc", WorkspaceID: "ws-1"}
	b := AccountRef{Provider: Codex, AccountID: "user-abc", WorkspaceID: "ws-2"}
	if SamePool(a, b) {
		t.Error("two workspaces were merged into one allowance without evidence that they share it")
	}
}

// An account cux cannot identify has no pool, and is not "a different
// pool" either.
//
// "cux cannot tell" must not read as "different", because different is
// the answer that lets a selector count it as separate capacity.
func TestAnUnidentifiedAccountHasNoPool(t *testing.T) {
	byEmail := AccountRef{Provider: Codex, Email: "person@example.test"}
	if _, ok := PoolOf(byEmail); ok {
		t.Error("an email-only account was given a quota pool")
	}
	real := AccountRef{Provider: Codex, AccountID: "user-abc"}
	if SamePool(byEmail, real) {
		t.Error("an unidentified account shared a pool")
	}
	// And crucially NOT reported as a different pool either -- the
	// caller gets false from PoolOf and must handle it.
	if SamePool(byEmail, byEmail) {
		t.Error("two unidentified accounts were treated as one pool")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
