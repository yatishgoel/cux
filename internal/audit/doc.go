// Package audit holds the Phase 7G cross-cutting safety checks (#117).
//
// These do not belong to any one package because the properties do not.
// "Two slots never share a credential" is a claim about codexstore AND
// codexcapture AND codexslots AND paths together; asserting it inside
// any one of them tests that package's opinion of the invariant rather
// than the invariant.
//
// The counterpart is scripts/sabotage, which breaks each guard on
// purpose and requires a test to notice. Tests here say what must be
// true; that harness says which of those statements are load-bearing.
// Neither is worth much alone: a green suite proves nothing about a
// property nobody asserted, and a sabotage that survives names a claim
// with no test behind it.
package audit
