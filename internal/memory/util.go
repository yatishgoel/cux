package memory

import (
	"strings"

	"github.com/yatishgoel/cux/internal/redact"
)

func trimmed(s string) string { return strings.TrimSpace(s) }

// scanText names the first credential rule that fires, or "".
//
// Names the RULE, never the matched text: the caller's next move is an
// error message, and an error quoting the credential it refused would
// be the leak the refusal exists to prevent.
func scanText(s string) string {
	if found := redact.Scan(s); len(found) > 0 {
		return strings.Join(found, " and ")
	}
	return ""
}
