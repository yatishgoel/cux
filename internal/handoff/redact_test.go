package handoff

import (
	"strings"
	"testing"
)

// Every secret shape the brief names is removed.
//
// The source is a model or a human, and both routinely paste an error
// message with an Authorization header in it or a .env line quoted to
// explain a failure. cux does not rely on them to have removed it.
func TestHighConfidenceSecretsAreRemoved(t *testing.T) {
	for _, tc := range []struct {
		name   string
		input  string
		secret string
	}{
		{"authorization header",
			`the call failed with Authorization: Bearer sk-abcdefghij0123456789xyz`, "sk-abcdefghij0123456789xyz"},
		{"bare bearer",
			`tried bearer eyJhbGciOiJIUzI1NiJ9abcdefgh and it 401'd`, "eyJhbGciOiJIUzI1NiJ9abcdefgh"},
		{"openai key",
			`set OPENAI_API_KEY then retried with sk-proj-AAAABBBBCCCCDDDDEEEEFFFF`, "sk-proj-AAAABBBBCCCCDDDDEEEEFFFF"},
		{"github token",
			`pushed with ghp_AAAABBBBCCCCDDDDEEEEFFFFGGGG1234`, "ghp_AAAABBBBCCCCDDDDEEEEFFFFGGGG1234"},
		{"slack token",
			`the hook used xoxb-1234567890-abcdefghij`, "xoxb-1234567890-abcdefghij"},
		{"aws key id",
			`the profile had AKIAIOSFODNN7EXAMPLE in it`, "AKIAIOSFODNN7EXAMPLE"},
		{"access_token json",
			`auth.json held {"access_token": "abcdefghijklmnop12345"} which had expired`, "abcdefghijklmnop12345"},
		{"refresh_token json",
			`{"refresh_token": "rt-abcdefghijklmnop12345"}`, "rt-abcdefghijklmnop12345"},
		{"env assignment",
			`the failure was because MY_API_TOKEN=abcdefghij123456 was unset`, "abcdefghij123456"},
		{"jwt",
			`the id was eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U`,
			"dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"},
		{"private key",
			"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----", "MIIEowIBAAKCAQEA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, n := Redact(tc.input)
			if n == 0 {
				t.Fatalf("nothing was redacted from %q", tc.input)
			}
			if strings.Contains(out, tc.secret) {
				t.Errorf("the secret survived: %q", out)
			}
			if !strings.Contains(out, Placeholder) {
				t.Errorf("no placeholder in %q", out)
			}
		})
	}
}

// A secret cannot ride into the envelope through any asserted field.
//
// Field by field rather than through a serialised blob, so a redaction
// cannot merge entries or break the structure.
func TestNoAssertedFieldCanCarryASecret(t *testing.T) {
	secret := "ghp_AAAABBBBCCCCDDDDEEEEFFFFGGGG1234"
	a := Asserted{
		Objective:         "fix auth using " + secret,
		Decisions:         []string{"used " + secret},
		NegativeKnowledge: []string{"tried Authorization: Bearer " + secret},
		OpenQuestions:     []string{"is " + secret + " rotated?"},
		NextActions:       []string{"revoke " + secret},
	}
	v := Verified{CapturedAt: nowForTest()}
	e, err := Build("w1", v, a)
	if err != nil {
		t.Fatal(err)
	}
	rendered := e.Summary() + mustJSON(t, e)
	if strings.Contains(rendered, secret) {
		t.Fatalf("a secret reached the envelope:\n%s", rendered)
	}
	if e.Redactions == 0 {
		t.Error("redactions were not counted, so a reviewer cannot tell the envelope was filtered")
	}
}

// Ordinary technical prose is left alone.
//
// A scanner that cries wolf gets turned off, and an asserted summary
// full of [REDACTED] stops being read. Commit hashes, UUIDs and file
// paths are exactly what a useful handoff is made of.
func TestOrdinaryProseIsNotRedacted(t *testing.T) {
	for _, s := range []string{
		"HEAD is 272e583ae3ce2c01c50bb6742e29c0aa396c04ba on main",
		"the thread id was 01a05643-f6e6-7201-bdb4-1eec5317876f",
		"rejected the approach because AuthManager caches at construction",
		"internal/providers/codex/credential.go reads the token for one request",
		"set the API key in the environment before running",
		"the 401 came back with code token_invalidated",
	} {
		out, n := Redact(s)
		if n != 0 {
			t.Errorf("redacted ordinary prose %q -> %q", s, out)
		}
	}
}

// The verified half is not scanned, and does not need to be.
//
// It holds a branch, a hash and paths cux read from git. Scanning them
// finds false positives and no true ones.
func TestTheVerifiedHalfIsNotRedacted(t *testing.T) {
	v := Verified{
		CapturedAt:   nowForTest(),
		Branch:       "feature/api-key-rotation",
		Head:         "272e583ae3ce2c01c50bb6742e29c0aa396c04ba",
		ChangedFiles: []string{"internal/creds/token_test.go", ".env.example"},
	}
	e, err := Build("w1", v, Asserted{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Verified.Branch != v.Branch || e.Verified.Head != v.Head {
		t.Errorf("the verified half was altered: %+v", e.Verified)
	}
	if len(e.Verified.ChangedFiles) != 2 {
		t.Errorf("file paths were dropped: %v", e.Verified.ChangedFiles)
	}
	if e.Redactions != 0 {
		t.Errorf("%d redactions against a clean envelope", e.Redactions)
	}
}
