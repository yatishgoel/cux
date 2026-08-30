package appserver

import "testing"

// Two canonical names that normalise together with different classes
// are refused when the index is built.
//
// Otherwise one wire method has two classes and which one applies is
// decided by map iteration order -- so the same method is permitted on
// some runs and refused on others, which is the worst possible shape
// for a safety gate.
func TestACollidingClassificationIsRefusedWhenTheIndexIsBuilt(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("two spellings of one method with different classes were accepted")
		}
	}()
	normalisedIndex(map[string]Class{
		"account/rateLimits/read": ClassAuthenticating,
		"account/ratelimits/read": ClassReadOnly,
	})
}

// The same two spellings with the SAME class are fine.
//
// The guard is against disagreement, not against redundancy: a table
// that lists a method twice under one class says one thing, and
// panicking on it would make the guard a nuisance rather than a check.
func TestARedundantSpellingWithTheSameClassIsAccepted(t *testing.T) {
	idx := normalisedIndex(map[string]Class{
		"account/rateLimits/read": ClassAuthenticating,
		"account/ratelimits/read": ClassAuthenticating,
	})
	if got := idx[normaliseMethod("account/rateLimits/read")]; got != ClassAuthenticating {
		t.Fatalf("class = %v, want authenticating", got)
	}
}
