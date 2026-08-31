package provider

import "strings"

// QuotaPoolRef identifies a shared allowance.
//
// # Why this is not the account ref
//
// Because two credentials can be two accounts and one allowance, and a
// selector that could not tell would invent capacity.
//
// Phase 9 proved that two independently issued logins for one ChatGPT
// account coexist and rotate independently. Phase 11A measured what
// they SPEND: asked for rate limits, the native login and a
// separately-issued slot login returned the same windows with reset
// epochs identical to the second. The percentages agreeing at zero
// would prove nothing; the reset epochs agreeing is one server-side
// window observed twice.
//
// So an allowance belongs to the ACCOUNT, not to the credential. A
// selector keying capacity by slot would show two slots for one account
// as two pools, and would "switch" away from an exhausted account to
// itself — picking a slot whose headroom it had just measured as zero,
// under a different name.
type QuotaPoolRef struct {
	// Provider, because two providers' account ids are minted
	// independently and nothing stops the strings colliding.
	Provider ID

	// AccountID is the provider's own canonical identifier. NEVER the
	// email: an email is a label that changes under a stable account,
	// and two accounts can share one.
	AccountID string

	// WorkspaceID is included because Phase 11A could NOT rule out that
	// workspace subdivides the pool -- both readings were the same
	// account and the same workspace, so the measurement cannot
	// separate them.
	//
	// The conservative direction is to include it. Over-splitting a
	// pool loses capacity cux could have used; under-splitting invents
	// capacity that does not exist, and a selector acting on invented
	// capacity sends work to an account that has none.
	WorkspaceID string
}

// PoolOf returns the allowance an account draws on.
//
// Degraded refs -- ones identified only by email -- get no pool. An
// email is not an identity, and a pool key built from one would merge
// two accounts that happen to share an address or split one that
// changed its own.
func PoolOf(r AccountRef) (QuotaPoolRef, bool) {
	if r.Valid() != nil || r.AccountID == "" {
		return QuotaPoolRef{}, false
	}
	return QuotaPoolRef{
		Provider:    r.Provider,
		AccountID:   r.AccountID,
		WorkspaceID: r.WorkspaceID,
	}, true
}

// Key is a stable string for maps and diagnostics. Holds no secret:
// account and workspace identifiers are names, not credentials.
func (p QuotaPoolRef) Key() string {
	return string(p.Provider) + "/" + p.AccountID + "/" + p.WorkspaceID
}

// SamePool reports whether two accounts draw on one allowance.
//
// False when either is unidentified. "cux cannot tell" must not read as
// "different pools", because different pools is the answer that would
// let a selector treat them as separate capacity.
func SamePool(a, b AccountRef) bool {
	pa, okA := PoolOf(a)
	pb, okB := PoolOf(b)
	if !okA || !okB {
		return false
	}
	return pa == pb
}

// String renders a pool for a human.
func (p QuotaPoolRef) String() string {
	id := p.AccountID
	if len(id) > 12 {
		id = id[:8] + "…"
	}
	out := string(p.Provider) + " " + id
	if p.WorkspaceID != "" {
		ws := p.WorkspaceID
		if len(ws) > 12 {
			ws = ws[:8] + "…"
		}
		out += " workspace " + ws
	}
	return strings.TrimSpace(out)
}
