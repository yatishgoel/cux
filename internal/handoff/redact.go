package handoff

import (
	"regexp"
	"strings"
)

// Redaction, applied to the ASSERTED half only.
//
// # Why cux does not trust the source
//
// The asserted half is written by a model or pasted by a human, and
// both routinely include things they should not: an error message with
// an Authorization header in it, a .env line quoted to explain a
// failure, an auth.json fragment. §21 is explicit that cux must not
// rely on the source to have removed them.
//
// # Why the verified half is not redacted
//
// It holds a branch name, a commit hash and file paths cux read from
// git. Running a secret scanner over a list of paths produces false
// positives and no true ones, and a scanner that cries wolf gets
// turned off.
//
// # Fail-safe on high confidence, cautious otherwise
//
// A string that is unmistakably a credential -- a bearer header, a
// PEM block, a known token prefix -- is removed. A string that merely
// looks entropic is NOT: "redacting" a commit hash or a UUID would
// destroy the asserted context's usefulness while protecting nothing,
// and a receiver that gets a summary full of [REDACTED] stops reading
// it.

// Placeholder replaces a removed value. Deliberately conspicuous.
const Placeholder = "[REDACTED]"

// highConfidence are patterns whose match is a credential.
//
// Each is anchored on a STRUCTURAL marker -- a header name, an armour
// line, a vendor prefix -- rather than on entropy, which is what keeps
// the false-positive rate near zero.
var highConfidence = []*regexp.Regexp{
	// Authorization headers, in any casing, however quoted.
	regexp.MustCompile(`(?i)authorization\s*[:=]\s*["']?(bearer|basic|token)\s+\S+`),
	regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._\-]{16,}`),
	// PEM armour: the whole block, not just the header.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	// Vendor token prefixes. Structural, so a sentence about a token
	// does not match but a token does.
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9\-_]{20,}`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	// JSON credential fields, with their values.
	regexp.MustCompile(`(?i)"(access_token|refresh_token|id_token|client_secret|api[_-]?key|password|secret)"\s*:\s*"[^"]{8,}"`),
	// Shell-style secret assignments: NAME=value where the name says
	// secret. The name is the marker, not the value.
	regexp.MustCompile(`(?i)\b[A-Z0-9_]*(TOKEN|SECRET|PASSWORD|APIKEY|API_KEY|CREDENTIAL)[A-Z0-9_]*\s*=\s*\S{8,}`),
	// A JWT: three base64url segments. Structural enough to be safe.
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),
}

// Redact removes high-confidence credentials from one string and
// reports how many it removed.
func Redact(s string) (string, int) {
	out := s
	count := 0
	for _, re := range highConfidence {
		out = re.ReplaceAllStringFunc(out, func(m string) string {
			count++
			return Placeholder
		})
	}
	return out, count
}

// redactAsserted cleans every asserted field.
//
// Applied field by field rather than to a serialised blob, so a
// redaction cannot merge two entries or break the structure.
func redactAsserted(a Asserted) (Asserted, int) {
	total := 0
	clean := func(s string) string {
		out, n := Redact(s)
		total += n
		return out
	}
	cleanList := func(in []string) []string {
		if in == nil {
			return nil
		}
		out := make([]string, 0, len(in))
		for _, s := range in {
			if t := strings.TrimSpace(clean(s)); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	return Asserted{
		Objective:         strings.TrimSpace(clean(a.Objective)),
		Decisions:         cleanList(a.Decisions),
		NegativeKnowledge: cleanList(a.NegativeKnowledge),
		OpenQuestions:     cleanList(a.OpenQuestions),
		NextActions:       cleanList(a.NextActions),
	}, total
}
