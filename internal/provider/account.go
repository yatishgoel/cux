package provider

import "fmt"

// AccountRef names one account on one provider.
//
// # The hierarchy
//
// Identity is (provider, account, workspace). Each level narrows the one
// above it, and all three are needed:
//
//   - Provider — Claude's account 123 and Codex's account 123 are
//     different accounts that happen to share a number.
//   - AccountID — the provider's own identifier for the login.
//     Claude: accountUuid. Codex: chatgpt_user_id.
//   - WorkspaceID — the organization or workspace the login is acting
//     as. Claude: organizationUuid. Codex: chatgpt_account_id.
//
// Workspace is not decoration. cux already tracks usage per *seat* — one
// (account, organization) pair — because one login in two organizations
// has two independent rate limits, and collapsing them produced a single
// cache entry that every refresh overwrote.
//
// # Email is not identity
//
// Email is display and legacy fallback, nothing else. It is not unique:
// cux deliberately permits the same email in two slots for two different
// organizations, so an email can already name two accounts today. Once a
// second provider exists it can name four. Any code that reaches for
// Email to decide *which account this is* is wrong; it may only use it to
// show a human which account cux means, or to resolve identity recorded
// before account and workspace ids were stored.
type AccountRef struct {
	Provider    ID
	AccountID   string
	WorkspaceID string
	Email       string
}

// Identified reports whether the ref carries the provider's own account
// identifier — that is, whether it is a real identity rather than a
// best-effort one.
//
// Gated on Valid because this is the predicate a caller is most likely
// to branch on, and answering "yes, a real identity" for a ref that
// names no provider is the failure this package exists to prevent. A ref
// that cannot be used is neither Identified nor Degraded.
func (r AccountRef) Identified() bool {
	return r.Valid() == nil && r.AccountID != ""
}

// Degraded reports whether the ref lacks the provider's own account
// identifier and is identified by email instead.
//
// This is a first-class state, not an error: cux has accounts on disk
// recorded before store.Account carried uuids, and refusing to represent
// them would mean refusing to manage them.
//
// What is actually lost is narrower than it first appears. A degraded
// ref still keys on its workspace when it has one, so two organization
// seats sharing an email stay distinct. What it cannot do is survive the
// email changing, or distinguish two accounts that share both an email
// and a workspace. It is weaker evidence of identity, not a merged one.
//
// The swap verifier reaches the same shape from the other side: when a
// stored account has no account uuid it still compares the organization,
// and records that the seat was matched on weaker evidence rather than
// passing it off as a full match. Degraded is that record here.
//
// A ref that is not usable at all is neither Identified nor Degraded.
func (r AccountRef) Degraded() bool {
	return r.Valid() == nil && r.AccountID == ""
}

// Valid reports why the ref cannot be used, or nil.
//
// An unknown provider is an error even when the account fields are
// perfectly good, because every downstream use — which verifier applies,
// which lock, which storage root — is a provider decision.
func (r AccountRef) Valid() error {
	if !r.Provider.Known() {
		if r.Provider == Unknown {
			return fmt.Errorf("account ref: no provider")
		}
		return fmt.Errorf("account ref: unknown provider %q", string(r.Provider))
	}
	if r.AccountID == "" && r.Email == "" {
		return fmt.Errorf("account ref: %s account has neither an account id nor an email", r.Provider)
	}
	return nil
}

// Key returns the deterministic identity key for this account.
//
// A ref carrying an account id keys on (account, workspace) even when the
// workspace is empty — a personal login with no organization is still a
// real, distinct account. Only a ref with no account id at all falls back
// to email, and that key is shaped differently so the two can never
// collide.
//
// Note this is deliberately stricter than store.Account.CacheKey(), which
// returns the bare email for a personal account because it predates
// account ids being stored. Both are correct for their own purpose;
// Key is not a drop-in replacement and nothing in this phase treats it
// as one.
func (r AccountRef) Key() (AccountKey, error) {
	if err := r.Valid(); err != nil {
		return "", err
	}
	if r.Identified() {
		return AccountKey(encodeKey(r.Provider, kindSeat, r.AccountID, r.WorkspaceID)), nil
	}
	// The degraded key carries the workspace too. Dropping it merged two
	// organization seats of a pre-uuid account into one key — while
	// CacheKey() keeps them apart, because it has a branch for exactly
	// this shape. That made the "neutral key does better" claim false in
	// the one direction nobody had tested.
	return AccountKey(encodeKey(r.Provider, kindEmail, r.Email, r.WorkspaceID)), nil
}

// AccountKey is a provider-qualified account identity.
//
// A distinct type, not a string, because cux already has an identity key
// in circulation — store.Account.CacheKey() — and the two are not
// interchangeable. Passing one where the other is expected would produce
// a lookup that misses silently, which is the failure mode this whole
// area is trying to make impossible.
type AccountKey string

func (k AccountKey) String() string { return string(k) }

// String renders a ref for humans and logs. It leads with the email
// because that is what a user recognises, and marks a degraded ref so an
// identity the data cannot fully support never reads like one it can.
func (r AccountRef) String() string {
	who := r.Email
	if who == "" {
		who = r.AccountID
	}
	if who == "" {
		who = "<no identity>"
	}
	// Workspace is reported whenever it is present, degraded or not: two
	// degraded refs differing only by workspace are distinct accounts,
	// and an operator reading a log needs to see which.
	suffix := ""
	if r.WorkspaceID != "" {
		suffix = fmt.Sprintf(" (workspace %s)", r.WorkspaceID)
	}
	if r.AccountID == "" && r.Email != "" {
		suffix += " (email only)"
	}
	return fmt.Sprintf("%s:%s%s", r.Provider, who, suffix)
}
