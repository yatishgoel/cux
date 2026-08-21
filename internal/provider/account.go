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
func (r AccountRef) Identified() bool { return r.AccountID != "" }

// Degraded reports whether the ref has no account id and must fall back
// to email.
//
// This is a first-class state, not an error: cux has accounts on disk
// recorded before store.Account carried uuids, and refusing to represent
// them would mean refusing to manage them. But it must be *visible* —
// a degraded ref cannot distinguish two organization seats sharing an
// email, so a caller that treats it as a full identity is making a claim
// the data does not support. The swap verifier already reports this
// degradation rather than passing it off as a full seat match; the same
// rule applies here.
func (r AccountRef) Degraded() bool { return r.AccountID == "" && r.Email != "" }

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
	return AccountKey(encodeKey(r.Provider, kindEmail, r.Email)), nil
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
	switch {
	case r.Degraded():
		return fmt.Sprintf("%s:%s (email only)", r.Provider, who)
	case r.WorkspaceID != "":
		return fmt.Sprintf("%s:%s (workspace %s)", r.Provider, who, r.WorkspaceID)
	default:
		return fmt.Sprintf("%s:%s", r.Provider, who)
	}
}
