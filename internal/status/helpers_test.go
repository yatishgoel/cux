package status

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeFixtureLogin lays down a complete, fake Codex login.
//
// Fake throughout: the token is an unsigned JWT built here, and no test
// in this package reads a real credential.
func writeFixtureLogin(t *testing.T, home string) {
	t.Helper()
	claims := map[string]any{
		"email": "person@example.test",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_user_id":    "user-abc123",
			"chatgpt_account_id": "11111111-2222-3333-4444-555555555555",
			"chatgpt_plan_type":  "pro",
		},
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." + secret

	doc, err := json.Marshal(map[string]any{
		"auth_mode": "chatgpt",
		"tokens": map[string]any{
			"id_token":      token,
			"access_token":  "access-" + secret,
			"refresh_token": "refresh-" + secret,
			"account_id":    "11111111-2222-3333-4444-555555555555",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
}

// fingerprint captures a directory closely enough that a write shows.
//
// Includes the directory's OWN mtime, which the kernel bumps on every
// create and unlink — so a file that comes and goes between calls cannot
// hide from two listings.
func fingerprint(t *testing.T, dir string) string {
	t.Helper()
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := fmt.Sprintf("dir mode=%v mtime=%d;", di.Mode(), di.ModTime().UnixNano())

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		sum := ""
		if fi.Mode().IsRegular() {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			h := sha256.Sum256(b)
			sum = hex.EncodeToString(h[:])
		}
		out += fmt.Sprintf("%s mode=%v size=%d mtime=%d sha=%s;",
			e.Name(), fi.Mode(), fi.Size(), fi.ModTime().UnixNano(), sum)
	}
	return out
}
