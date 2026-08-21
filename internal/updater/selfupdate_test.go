package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the checksum verification gate.
//
// The invariant: an update is never installed unless checksum
// verification positively succeeds. Every failure mode below previously
// either returned nil (skipping verification), or was downgraded to a
// warning by the caller, or panicked.

func writePayload(t *testing.T, content string) (path, digest string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "cux-download")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(content))
	return path, hex.EncodeToString(sum[:])
}

// sidecarServer serves body at "/sum" with the given status.
func sidecarServer(t *testing.T, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/sum"
}

// UPD-001: a valid sidecar verifies. This is the only path that may
// return nil.
func TestVerifyChecksumAcceptsAValidSidecar(t *testing.T) {
	path, digest := writePayload(t, "the real release binary")

	t.Run("sha256sum format", func(t *testing.T) {
		url := sidecarServer(t, http.StatusOK, digest+"  cux-darwin-arm64\n")
		if err := verifyChecksum(path, url); err != nil {
			t.Fatalf("valid sidecar rejected: %v", err)
		}
	})

	t.Run("bare digest", func(t *testing.T) {
		url := sidecarServer(t, http.StatusOK, digest)
		if err := verifyChecksum(path, url); err != nil {
			t.Fatalf("bare digest rejected: %v", err)
		}
	})

	t.Run("uppercase digest", func(t *testing.T) {
		url := sidecarServer(t, http.StatusOK, strings.ToUpper(digest))
		if err := verifyChecksum(path, url); err != nil {
			t.Fatalf("uppercase digest rejected: %v", err)
		}
	})
}

// UPD-002: surrounding whitespace does not defeat an otherwise valid sum.
func TestVerifyChecksumToleratesWhitespace(t *testing.T) {
	path, digest := writePayload(t, "payload")

	for _, c := range []struct{ name, body string }{
		{"leading and trailing", "  " + digest + "  cux\n"},
		{"newline and tab", "\n\t" + digest + "\n"},
		{"crlf", digest + "\r\n"},
		{"binary-mode marker", digest + " *cux-linux-amd64\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := sidecarServer(t, http.StatusOK, c.body)
			if err := verifyChecksum(path, url); err != nil {
				t.Errorf("whitespace variant %q rejected: %v", c.body, err)
			}
		})
	}
}

// UPD-003: a mismatch is an error. Previously the caller printed this as
// a warning and installed the binary anyway.
func TestVerifyChecksumRejectsMismatch(t *testing.T) {
	path, _ := writePayload(t, "the real release binary")
	wrong := strings.Repeat("a", 64)

	url := sidecarServer(t, http.StatusOK, wrong+"  cux\n")
	err := verifyChecksum(path, url)
	if err == nil {
		t.Fatal("a SHA-256 mismatch was accepted")
	}
	if !strings.Contains(err.Error(), "mismatch") {
		t.Errorf("error = %v, want it to name the mismatch", err)
	}
}

// UPD-004: an empty sidecar is an error, not a panic. This is the
// `strings.Fields(body)[0]` index-out-of-range case.
func TestVerifyChecksumRejectsEmptySidecarWithoutPanicking(t *testing.T) {
	path, _ := writePayload(t, "payload")

	for _, c := range []struct{ name, body string }{
		{"empty", ""},
		{"whitespace", "   \n\t\r\n  "},
	} {
		name, body := c.name, c.body
		t.Run(name, func(t *testing.T) {
			url := sidecarServer(t, http.StatusOK, body)
			err := verifyChecksum(path, url) // must not panic
			if err == nil {
				t.Fatal("an empty sidecar was accepted")
			}
			if !strings.Contains(err.Error(), "empty") {
				t.Errorf("error = %v, want it to say the sidecar is empty", err)
			}
		})
	}
}

// UPD-005: a body that is not a well-formed SHA-256 digest is an error.
// Anything short, long, or non-hex is refused rather than silently
// skipping verification.
func TestVerifyChecksumRejectsMalformedSidecar(t *testing.T) {
	path, _ := writePayload(t, "payload")

	cases := []struct{ name, body string }{
		{"too short", "abc123"},
		{"too long", strings.Repeat("a", 65)},
		{"not hex", strings.Repeat("z", 64)},
		{"html error page", "<!doctype html><html><body>404</body></html>"},
		{"truncated download", strings.Repeat("a", 63)},
		{"invalid utf-8", strings.Repeat("\xff", 64)},
	}

	for _, c := range cases {
		name, body := c.name, c.body
		t.Run(name, func(t *testing.T) {
			url := sidecarServer(t, http.StatusOK, body)
			err := verifyChecksum(path, url)
			if err == nil {
				t.Fatalf("malformed sidecar %q was accepted", body)
			}
			if !strings.Contains(err.Error(), "malformed") && !strings.Contains(err.Error(), "empty") {
				t.Errorf("error = %v, want it to name the malformation", err)
			}
		})
	}
}

// UPD-006: a missing sidecar is an error. This is the behavior change
// with the widest blast radius — a release with no .sha256 asset can no
// longer be installed. The release workflow always publishes one.
func TestVerifyChecksumRejectsMissingSidecar(t *testing.T) {
	path, _ := writePayload(t, "payload")

	url := sidecarServer(t, http.StatusNotFound, "Not Found")
	err := verifyChecksum(path, url)
	if err == nil {
		t.Fatal("a missing sidecar (404) skipped verification instead of failing")
	}
	if !strings.Contains(err.Error(), "404") {
		t.Errorf("error = %v, want it to report the status", err)
	}
}

// UPD-007: an unreachable sidecar host is an error, not a skipped check.
func TestVerifyChecksumRejectsUnreachableSidecar(t *testing.T) {
	path, _ := writePayload(t, "payload")

	// Port 1 is not bindable by an unprivileged process, so this URL is
	// well-formed and reliably unreachable. Reusing a just-closed
	// httptest port would race anything else binding it.
	err := verifyChecksum(path, "http://127.0.0.1:1/sum")
	if err == nil {
		t.Fatal("an unreachable sidecar skipped verification instead of failing")
	}
	if !strings.Contains(err.Error(), "fetching checksum") {
		t.Errorf("error = %v, want it to name the fetch failure", err)
	}
}

// UPD-008: an unreadable download is an error. Verification cannot
// succeed on a file that cannot be hashed.
func TestVerifyChecksumRejectsUnreadableDownload(t *testing.T) {
	_, digest := writePayload(t, "payload")
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	url := sidecarServer(t, http.StatusOK, digest+"  cux\n")
	if err := verifyChecksum(missing, url); err == nil {
		t.Fatal("verification succeeded against a nonexistent download")
	}
}

// UPD-009: parseChecksumSidecar in isolation — the pure half of the gate.
func TestParseChecksumSidecar(t *testing.T) {
	valid := strings.Repeat("ab", 32) // 64 hex chars

	cases := []struct {
		name    string
		body    string
		want    string
		wantErr bool
	}{
		{"bare", valid, valid, false},
		{"sha256sum format", valid + "  cux-linux-amd64", valid, false},
		{"binary marker", valid + " *cux.exe", valid, false},
		{"uppercase", strings.ToUpper(valid), valid, false},
		{"leading whitespace", "\n  " + valid, valid, false},
		{"empty", "", "", true},
		{"whitespace only", " \n\t ", "", true},
		{"short", "abc", "", true},
		{"long", valid + "ab", "", true},
		{"non-hex", strings.Repeat("zz", 32), "", true},
		// strings.ToLower replaces each invalid byte with U+FFFD, so a
		// 64-byte non-UTF-8 field becomes 192 bytes and is caught by the
		// length check. That ordering is load-bearing: checking length
		// before lowercasing would let this reach hex.DecodeString.
		{"invalid utf-8", strings.Repeat("\xff", 64), "", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseChecksumSidecar(c.body)
			if c.wantErr {
				if err == nil {
					t.Fatalf("parseChecksumSidecar(%q) = %q, want an error", c.body, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseChecksumSidecar(%q) returned %v", c.body, err)
			}
			if got != c.want {
				t.Fatalf("parseChecksumSidecar(%q) = %q, want %q", c.body, got, c.want)
			}
		})
	}
}

// UPD-010: fileSHA256 really computes SHA-256.
//
// The first assertion uses a published test vector rather than a digest
// computed by the same stdlib call chain the implementation uses, so it
// would catch a wrong algorithm — not merely wrong plumbing.
func TestFileSHA256MatchesKnownDigest(t *testing.T) {
	const (
		vector    = "abc"
		vectorSHA = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	)
	fixed := filepath.Join(t.TempDir(), "vector")
	if err := os.WriteFile(fixed, []byte(vector), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := fileSHA256(fixed)
	if err != nil {
		t.Fatal(err)
	}
	if got != vectorSHA {
		t.Fatalf("fileSHA256(%q) = %s, want the published vector %s", vector, got, vectorSHA)
	}

	// And that it streams a larger file correctly.
	path, digest := writePayload(t, strings.Repeat("cux release payload\n", 4096))
	got, err = fileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != digest {
		t.Fatalf("fileSHA256 over a multi-block file = %s, want %s", got, digest)
	}

	if _, err := fileSHA256(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("fileSHA256 succeeded on a missing file")
	}
}
