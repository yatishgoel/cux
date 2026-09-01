// Package redact detects credential-shaped strings.
//
// One scanner, two policies. It was extracted verbatim from
// internal/handoff so that durable memory could reuse it rather than
// grow a second, weaker copy that would drift from this one -- the
// patterns below are the product of Phase 12's review and nothing about
// them changed in the move.
//
// # Structural markers, never entropy
//
// Every pattern is anchored on something that MEANS credential: a
// header name, PEM armour, a vendor prefix, a JSON field name, a shell
// variable whose name says secret. None of them fire on a string merely
// because it looks random.
//
// That was a deliberate rejection. Redacting a commit hash or a UUID
// protects nothing and destroys the context a receiver needs, and a
// reader who gets a summary full of [REDACTED] stops reading it. A
// scanner that cries wolf gets turned off, so precision is the property
// being defended here -- not recall.
//
// # Why detection and reaction are separated
//
// handoff REPLACES a match and sends the envelope anyway, with a count
// so the human reviewing the preview knows filtering happened. Durable
// memory REFUSES the write instead.
//
// The asymmetry is about lifetime, and it is the whole reason this
// package returns findings rather than just a cleaned string. A
// redacted preview is read once and discarded. A redacted durable entry
// is a permanent record that something credential-shaped reached a
// store that promised to hold none -- and the honest response to that
// is to not have the record.
package redact

import (
	"regexp"
	"sort"
	"strings"
)

// Placeholder replaces a removed value. Deliberately conspicuous.
const Placeholder = "[REDACTED]"

// rule is one pattern and the name a human sees when it fires.
//
// The name matters: a store that refuses a write owes the caller an
// explanation more useful than "it matched something", and "an
// Authorization header" tells them what to remove.
type rule struct {
	name string
	re   *regexp.Regexp
}

// rules are patterns whose match IS a credential.
//
// Order is not significant -- every rule is applied to every input.
var rules = []rule{
	// Authorization headers, in any casing, however quoted.
	{"an Authorization header", regexp.MustCompile(`(?i)authorization\s*[:=]\s*["']?(bearer|basic|token)\s+\S+`)},
	{"a bearer token", regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._\-]{16,}`)},
	// PEM armour: the whole block, not just the header.
	{"a private key block", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"a private key header", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	// Vendor token prefixes. Structural, so a sentence about a token
	// does not match but a token does.
	{"a GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`)},
	{"an sk- API key", regexp.MustCompile(`\bsk-[A-Za-z0-9\-_]{20,}`)},
	{"a Slack token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9\-]{10,}`)},
	{"an AWS access key id", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	// JSON credential fields, with their values.
	{"a credential field in JSON", regexp.MustCompile(`(?i)"(access_token|refresh_token|id_token|client_secret|api[_-]?key|password|secret)"\s*:\s*"[^"]{8,}"`)},
	// Shell-style secret assignments: NAME=value where the NAME is the
	// marker, not the value.
	{"a secret-named assignment", regexp.MustCompile(`(?i)\b[A-Z0-9_]*(TOKEN|SECRET|PASSWORD|APIKEY|API_KEY|CREDENTIAL)[A-Z0-9_]*\s*=\s*\S{8,}`)},
	// A JWT: three base64url segments. Structural enough to be safe.
	{"a JSON Web Token", regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`)},
}

// Scan reports which rules matched, by name, sorted and deduplicated.
//
// It returns WHAT was found and not the matched text, because the
// caller's likely next move is to put this in an error message, and an
// error naming the credential it refused would be the leak it exists to
// prevent.
func Scan(s string) []string {
	var found []string
	seen := map[string]bool{}
	for _, r := range rules {
		if r.re.MatchString(s) && !seen[r.name] {
			seen[r.name] = true
			found = append(found, r.name)
		}
	}
	sort.Strings(found)
	return found
}

// Clean removes every match and reports how many were removed.
//
// The count, not a boolean: a reviewer who is told an envelope was
// filtered wants to know whether it was one value or thirty.
func Clean(s string) (string, int) {
	out := s
	count := 0
	for _, r := range rules {
		out = r.re.ReplaceAllStringFunc(out, func(string) string {
			count++
			return Placeholder
		})
	}
	return out, count
}

// ScanJoin is Scan rendered as one phrase, or "" when nothing matched.
//
// The shape every caller wanted: a refusal message says "looks like it
// contains an Authorization header and a JSON Web Token", and building
// that string at each call site is how one of them ends up joining the
// MATCHES instead of the names.
func ScanJoin(s string) string {
	found := Scan(s)
	if len(found) == 0 {
		return ""
	}
	return strings.Join(found, " and ")
}
