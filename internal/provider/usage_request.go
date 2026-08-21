package provider

// UsageRequest is what a caller can tell a usage source about the
// account it wants a reading for.
//
// A struct rather than a bare token, and that is the whole point of it.
// Arity is the assumption, not the type: a provider whose endpoint wants
// an account id alongside the credential, or that needs anything at all
// besides one string, has nowhere to put it — and the workarounds are
// both silent-corruption shapes. Packing a second value into the "opaque"
// string makes a format contract out of a parameter documented as having
// none; holding it in the source at construction breaks the moment one
// process serves two accounts.
type UsageRequest struct {
	// Token is the credential, opaque to the monitor. What it is and how
	// it is presented is the provider's business — an OAuth bearer for
	// Claude, something else elsewhere.
	//
	// cux's monitor extracts it, which means the shape of a credential is
	// still Claude's: refreshOne calls creds.ExtractAccessToken before
	// the provider is consulted. That is deliberate for now — credential
	// custody is explicitly not behind this seam — but it is the reason
	// a provider that caches auth at construction has to accept and
	// ignore a token here.
	Token string

	// Account is left for the identity the reading belongs to.
	// UsageSnapshot has an Account field that is currently
	// always zero, because this seam is handed a credential and never
	// told whose it is. Filling it needs store.Account.Ref, which is
	// #65's subject; the field is named here so the shape is settled
	// before there is a second implementation to break.
	Account AccountRef
}
