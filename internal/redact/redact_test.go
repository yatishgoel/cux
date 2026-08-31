package redact

import (
	"strings"
	"testing"
)

// The credentials this package exists to catch.
//
// Deliberately shaped like the places they actually leak from: an error
// message somebody pasted, a quoted .env line, a fragment of auth.json.
var credentials = []struct {
	name  string
	text  string
	rule  string
	token string // the part that must not survive
}{
	{
		"an Authorization header in a pasted error",
		`request failed: Authorization: Bearer sk-live-abcdefghijklmnopqrstuvwxyz012345`,
		"an Authorization header",
		"sk-live-abcdefghijklmnopqrstuvwxyz012345",
	},
	{
		"a bare bearer token",
		`retry with bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9xyz`,
		"a bearer token",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9xyz",
	},
	{
		"a PEM private key block",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----",
		"a private key block",
		"MIIEowIBAAKCAQEA",
	},
	{
		"a GitHub token",
		`push failed, token ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 rejected`,
		"a GitHub token",
		"ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
	},
	{
		"an sk- API key",
		`client configured with sk-proj-abcdefghijklmnopqrstuvwxyz`,
		"an sk- API key",
		"sk-proj-abcdefghijklmnopqrstuvwxyz",
	},
	{
		"a Slack token",
		`webhook uses xoxb-123456789012-abcdefgh`,
		"a Slack token",
		"xoxb-123456789012-abcdefgh",
	},
	{
		"an AWS access key id",
		`credentials file had AKIAIOSFODNN7EXAMPLE in it`,
		"an AWS access key id",
		"AKIAIOSFODNN7EXAMPLE",
	},
	{
		"a refresh_token field from auth.json",
		`{"refresh_token": "rt-abcdefghijklmnopqrstuvwxyz0123456789"}`,
		"a credential field in JSON",
		"rt-abcdefghijklmnopqrstuvwxyz0123456789",
	},
	{
		"a .env line quoted to explain a failure",
		`the deploy read STRIPE_SECRET_KEY=sk_live_51H8xQwerty from the env`,
		"a secret-named assignment",
		"sk_live_51H8xQwerty",
	},
	{
		"a JWT",
		`session cookie was eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NSJ9.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk`,
		"a JSON Web Token",
		"dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk",
	},
}

func TestEveryCredentialShapeIsFound(t *testing.T) {
	for _, c := range credentials {
		t.Run(c.name, func(t *testing.T) {
			found := Scan(c.text)
			if len(found) == 0 {
				t.Fatalf("Scan found nothing in %q", c.text)
			}
			var named bool
			for _, f := range found {
				if f == c.rule {
					named = true
				}
			}
			if !named {
				t.Errorf("Scan named %v, want it to include %q", found, c.rule)
			}
		})
	}
}

func TestEveryCredentialShapeIsRemoved(t *testing.T) {
	for _, c := range credentials {
		t.Run(c.name, func(t *testing.T) {
			out, n := Clean(c.text)
			if n == 0 {
				t.Fatalf("Clean removed nothing from %q", c.text)
			}
			if strings.Contains(out, c.token) {
				t.Errorf("the credential survived Clean:\n  in:  %q\n  out: %q", c.text, out)
			}
			if !strings.Contains(out, Placeholder) {
				t.Errorf("Clean removed %d value(s) but left no placeholder: %q", n, out)
			}
		})
	}
}

// Scan must not hand the caller the credential back.
//
// The likely next move for a caller is to put the result in an error
// message a user or a log will see. A finding that quoted what it
// matched would be the leak this package exists to prevent -- and the
// mistake is easy enough to make that it needs a test rather than a
// comment.
func TestAFindingNeverQuotesWhatItMatched(t *testing.T) {
	for _, c := range credentials {
		for _, f := range Scan(c.text) {
			if strings.Contains(f, c.token) {
				t.Errorf("Scan(%s) returned a finding containing the credential: %q", c.name, f)
			}
			// Nothing from the input at all, beyond ordinary English.
			if strings.Contains(c.text, f) {
				t.Errorf("Scan(%s) returned a finding lifted from the input: %q", c.name, f)
			}
		}
	}
}

// Precision is the property being defended, not recall.
//
// The doc comment rejects entropy-based detection because redacting a
// commit hash or a UUID protects nothing and destroys the context a
// receiver needs. These are the strings that a naive high-entropy
// scanner would eat, and every one of them is something a real handoff
// or memory entry carries.
var innocent = []struct {
	name string
	text string
}{
	{"a commit sha", "regression landed in 8d18e24030d761aebb8317868526c2733232050a"},
	{"a short sha", "cherry-pick 105ca68 onto main"},
	{"a UUID session id", "session 3f2504e0-4f89-11d3-9a0c-0305e82c3301 failed"},
	{"a base64 blob that is not a token", "the fixture decodes to aGVsbG8gd29ybGQgdGhpcyBpcyBub3QgYSB0b2tlbg=="},
	{"prose about a token", "the refresh token rotates and is single-use, so two holders race"},
	{"prose about a password", "the password field is never persisted by cux"},
	{"a file path", "internal/codexstore/codexstore.go holds the access token"},
	{"an env var name with no value", "CODEX_HOME isolates auth in every store mode"},
	{"a sha256 of a path", "the keyring key is SHA-256(canonical codex_home)"},
	{"a workspace id", "workspace r4a9f2c8e1b7d3a6 has three sessions"},
	{"an sk- word in prose", "we use sk-learn for the clustering"},
	{"an http error body", `usage: HTTP 429: {"error":{"type":"rate_limit_error"}}`},
}

func TestOrdinaryProjectKnowledgeIsNotTouched(t *testing.T) {
	for _, c := range innocent {
		t.Run(c.name, func(t *testing.T) {
			if found := Scan(c.text); len(found) != 0 {
				t.Errorf("Scan flagged innocent text as %v: %q", found, c.text)
			}
			out, n := Clean(c.text)
			if n != 0 || out != c.text {
				t.Errorf("Clean altered innocent text:\n  in:  %q\n  out: %q", c.text, out)
			}
		})
	}
}

// Scan and Clean must agree, always.
//
// Two entry points over one rule set is exactly where a divergence
// hides: memory refuses on Scan, handoff filters on Clean, and if one
// sees a credential the other misses then the store's bar is quietly
// lower than the envelope's -- which is the failure the extraction was
// done to prevent.
func TestScanAndCleanNeverDisagree(t *testing.T) {
	var all []string
	for _, c := range credentials {
		all = append(all, c.text)
	}
	for _, c := range innocent {
		all = append(all, c.text)
	}
	for _, s := range all {
		flagged := len(Scan(s)) > 0
		_, removed := Clean(s)
		if flagged != (removed > 0) {
			t.Errorf("Scan says %v but Clean removed %d, for %q", flagged, removed, s)
		}
	}
}

func TestFindingsAreDeduplicatedAndSorted(t *testing.T) {
	// Three GitHub tokens and two AWS keys: two distinct rules, five
	// matches. A caller listing findings for a user wants two lines.
	s := `ghp_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA and ghp_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB ` +
		`and ghp_CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC plus AKIAIOSFODNN7EXAMPLE AKIAIOSFODNN7EXAMPLB`
	found := Scan(s)
	if len(found) != 2 {
		t.Fatalf("Scan returned %d findings, want 2 distinct rules: %v", len(found), found)
	}
	if found[0] > found[1] {
		t.Errorf("findings are not sorted: %v", found)
	}
	if _, n := Clean(s); n != 5 {
		t.Errorf("Clean removed %d values, want all 5", n)
	}
}

func TestNothingIsFoundInAnEmptyString(t *testing.T) {
	if found := Scan(""); len(found) != 0 {
		t.Errorf("Scan(%q) = %v, want none", "", found)
	}
	if out, n := Clean(""); out != "" || n != 0 {
		t.Errorf("Clean(%q) = %q, %d", "", out, n)
	}
}
