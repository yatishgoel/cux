package provider

import "testing"

// FuzzKeyInjectivity turns the injectivity argument into a demonstration.
//
// The claim that distinct accounts get distinct keys lived only in a
// comment and five hand-picked pairs, and a real defect slipped past
// both: the degraded key discarded WorkspaceID, so two organization
// seats of a pre-uuid account merged. A fuzzer varying every field would
// have found it immediately, because WorkspaceID provably did not affect
// the output.
//
// The property: two refs that differ in any identity-bearing field must
// not produce the same key. Fields that do NOT bear identity are
// excluded deliberately rather than by omission — see below.
func FuzzKeyInjectivity(f *testing.F) {
	f.Add("u1", "o1", "a@x.test", "u2", "o2", "b@x.test")
	f.Add("", "o1", "a@x.test", "", "o2", "a@x.test") // the defect
	f.Add("a", "b|c", "e@x", "a|b", "c", "e@x")       // the movable split
	f.Add("%", "%25", "e@x", "%25", "%", "e@x")       // escape forgery
	f.Add("", "", "a@x.test", "", "", "b@x.test")     // email only
	f.Add("u1", "", "a@x.test", "u1", "", "b@x.test") // same account, two emails

	f.Fuzz(func(t *testing.T, a1, w1, e1, a2, w2, e2 string) {
		x := AccountRef{Provider: Claude, AccountID: a1, WorkspaceID: w1, Email: e1}
		y := AccountRef{Provider: Claude, AccountID: a2, WorkspaceID: w2, Email: e2}

		kx, errx := x.Key()
		ky, erry := y.Key()
		if errx != nil || erry != nil {
			return // unusable refs mint no key; that is tested elsewhere
		}
		if kx != ky {
			return
		}

		// The keys match. That is only allowed when the refs name the
		// same account. Two exemptions, both deliberate:
		//
		//  - Email does not participate in an identified key, because an
		//    account id outranks it and an email can change.
		//  - Email-only refs ignore the account id, since there is none.
		switch {
		case x.Identified() && y.Identified():
			if a1 != a2 || w1 != w2 {
				t.Fatalf("distinct seats share key %q: (%q,%q) vs (%q,%q)", kx, a1, w1, a2, w2)
			}
		case !x.Identified() && !y.Identified():
			if e1 != e2 || w1 != w2 {
				t.Fatalf("distinct degraded accounts share key %q: (%q,%q) vs (%q,%q)", kx, e1, w1, e2, w2)
			}
		default:
			t.Fatalf("an identified ref and a degraded ref share key %q", kx)
		}
	})
}

// FuzzKeyIsDeterministic pins that a key depends on nothing but the ref.
func FuzzKeyIsDeterministic(f *testing.F) {
	f.Add("u1", "o1", "a@x.test")
	f.Add("", "", "a@x.test")
	f.Fuzz(func(t *testing.T, acct, ws, email string) {
		r := AccountRef{Provider: Claude, AccountID: acct, WorkspaceID: ws, Email: email}
		first, err := r.Key()
		if err != nil {
			return
		}
		for i := 0; i < 8; i++ {
			again, err := r.Key()
			if err != nil {
				t.Fatalf("Key() errored on repeat: %v", err)
			}
			if again != first {
				t.Fatalf("Key() is not deterministic: %q then %q", first, again)
			}
		}
	})
}
