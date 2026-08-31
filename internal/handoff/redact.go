package handoff

import (
	"strings"

	"github.com/yatishgoel/cux/internal/redact"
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
// # Where the patterns live now
//
// internal/redact, since Phase 13. They were moved rather than copied:
// durable memory has to refuse exactly what a handoff redacts, and two
// scanners would have drifted until the store's bar was quietly lower
// than the envelope's. The patterns themselves are unchanged.
//
// The POLICY stays here and stays different. A handoff replaces a match
// and is still sent, because a preview is read once by a human who is
// told how many values were filtered. Memory refuses the write instead,
// because a redacted durable entry is a permanent record that something
// credential-shaped got into a store that promised to hold none.

// Placeholder replaces a removed value. Deliberately conspicuous.
//
// Re-exported so callers and tests written against handoff keep working
// without reaching through to the scanner package.
const Placeholder = redact.Placeholder

// Redact removes high-confidence credentials from one string and
// reports how many it removed.
func Redact(s string) (string, int) { return redact.Clean(s) }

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
