package provider

import "strings"

// Identity keys.
//
// A key is a deterministic string that stands for one account or one
// session across every provider cux manages. It exists because the
// identity cux keys on today — store.Account.CacheKey() — cannot carry a
// provider, and extending it in place is not an option: it is the key of
// the on-disk usage cache, and a changed encoding silently orphans every
// existing entry. A missing entry is indistinguishable from an account
// that has never been polled, so the failure is invisible.
//
// So these are new keys alongside the old ones, not a replacement.
// CacheKey() is untouched by this package.
//
// # Encoding
//
// Fields are joined with '|' after escaping, and prefixed with a format
// version and a kind marker:
//
//	1|claude|s|<accountID>|<workspaceID>   a seat: provider's own account id
//	1|claude|e|<email>                     degraded: email is all we have
//	1|claude|t|<sessionID>                 a session or thread
//
// The kind marker is what makes the encoding injective. Without it a
// two-field key and a one-field key could coincide, and an account whose
// email happened to look like an account id would be able to forge
// another account's key.
//
// Escaping is percent-style over the two characters that could otherwise
// break the framing. It is not URL encoding — only '%' and '|' are
// touched, so a UUID or an email survives unchanged and keys stay
// readable in a log line:
//
//	% -> %25
//	| -> %7C
//
// The version prefix is not read by anything yet, and deliberately so:
// nothing persists these keys in this phase. It is here because the
// alternative is what already happened once — an encoding that changed
// with no way for a reader to tell which one it is looking at.
const (
	keyVersion   = "1"
	keySeparator = "|"

	kindSeat    = "s"
	kindEmail   = "e"
	kindSession = "t"
)

// escapeField makes one component unambiguous within a key.
//
// Byte-wise rather than rune-wise: both characters it rewrites are
// ASCII, and every byte of a multi-byte UTF-8 sequence is >= 0x80, so no
// rune can be split or partially matched.
func escapeField(s string) string {
	if !strings.ContainsAny(s, "%|") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '%':
			b.WriteString("%25")
		case '|':
			b.WriteString("%7C")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// encodeKey assembles a key from already-unescaped components.
func encodeKey(provider ID, kind string, fields ...string) string {
	parts := make([]string, 0, len(fields)+3)
	parts = append(parts, keyVersion, escapeField(string(provider)), kind)
	for _, f := range fields {
		parts = append(parts, escapeField(f))
	}
	return strings.Join(parts, keySeparator)
}
