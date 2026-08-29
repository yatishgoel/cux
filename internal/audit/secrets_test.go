package audit

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/codexcapture"
	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/providers/codex"
)

// Every distinct credential string in the fixture is a sentinel, so a
// leak names WHICH one escaped rather than merely that something did.
const (
	accessSentinel  = "SENTINEL-ACCESS-c41d"
	refreshSentinel = "SENTINEL-REFRESH-9b2e"
	idSigSentinel   = "SENTINEL-IDSIG-70af"
	apiKeySentinel  = "SENTINEL-APIKEY-1f55"
)

func allSentinels() map[string]string {
	return map[string]string{
		"the access token":         accessSentinel,
		"the refresh token":        refreshSentinel,
		"the id token's signature": idSigSentinel,
		"the API key":              apiKeySentinel,
	}
}

// nativeLogin writes a Codex home whose every credential field is a
// distinct sentinel, and points CODEX_HOME at it.
func nativeLogin(t *testing.T, account, workspace, email string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	claims, err := json.Marshal(map[string]any{
		"email": email,
		"exp":   time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_user_id":    account,
			"chatgpt_account_id": workspace,
			"chatgpt_plan_type":  "pro",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	idToken := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(claims) + "." + idSigSentinel
	doc, err := json.Marshal(map[string]any{
		"OPENAI_API_KEY": apiKeySentinel,
		"auth_mode":      "chatgpt",
		"tokens": map[string]any{
			"id_token":      idToken,
			"access_token":  accessSentinel,
			"refresh_token": refreshSentinel,
			"account_id":    workspace,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(codex.EnvHome, dir)
	return dir
}

// No credential reaches any surface a user, a log or an issue report
// can see.
//
// The surfaces are swept together rather than one per package because
// a leak is a property of the SYSTEM: a field that is safe in the store
// and safe in the CLI can still be unsafe once one renders the other.
//
// Note what is deliberately NOT swept: the managed home's own
// auth.json. That file is a copy of the credential and is supposed to
// contain it. Asserting the sentinel is absent from cux's tree
// wholesale would either fail or, worse, pass while the capture wrote
// nothing.
func TestNoCredentialReachesAnyReportableSurface(t *testing.T) {
	isolate(t)
	nativeLogin(t, "user-abc", "ws-1", "person@example.test")

	res, err := codexcapture.Capture(t.Context(), codexcapture.Options{Alias: "work"})
	if err != nil {
		t.Fatal(err)
	}

	var surfaces []struct{ what, text string }
	add := func(what, text string) {
		surfaces = append(surfaces, struct{ what, text string }{what, text})
	}

	// The value the capture handed back, at every verb.
	add("Result via %v", fmt.Sprintf("%v", res))
	add("Result via %+v", fmt.Sprintf("%+v", res))
	add("Result via %#v", fmt.Sprintf("%#v", res))
	if b, err := json.Marshal(res); err == nil {
		add("Result as JSON", string(b))
	}

	// The store, as written to disk.
	store, probs, err := codexstore.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	add("the store via %+v", fmt.Sprintf("%+v", store))
	if b, err := json.Marshal(store); err == nil {
		add("the store as JSON", string(b))
	}
	for _, p := range probs {
		add("a store problem", p.Error())
	}
	root, err := paths.ProviderRoot(provider.Codex)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "accounts.json")); err == nil {
		add("accounts.json on disk", string(b))
	}

	// What `cux codex list` renders.
	entries, err := codexslots.List()
	if err != nil {
		t.Fatal(err)
	}
	add("the list via %+v", fmt.Sprintf("%+v", entries))
	if b, err := json.Marshal(entries); err == nil {
		add("the list as JSON", string(b))
	}

	// Errors, which are the surface most likely to be pasted verbatim
	// into an issue. Each of these is a real refusal path.
	if _, err := codexcapture.Capture(t.Context(), codexcapture.Options{}); err != nil {
		add("the duplicate-capture error", err.Error())
	}
	if _, err := codexslots.Remove(99, ""); err != nil {
		add("the missing-slot error", err.Error())
	}
	if _, err := codex.AccountIn(t.Context(), t.TempDir()); err != nil {
		add("the no-login error", err.Error())
	}
	if _, err := codex.Account(t.Context()); err == nil {
		add("the native identity read", "ok")
	} else {
		add("the native identity error", err.Error())
	}

	// And the identity cux keeps, which is the thing derived FROM the
	// credential and so the likeliest to carry part of it.
	add("the account ref", fmt.Sprintf("%+v", res.Slot.Ref()))
	add("the custody record", fmt.Sprintf("%+v", res.Slot.Custody))

	if len(surfaces) < 12 {
		t.Fatalf("only %d surfaces were swept; this asserts too little", len(surfaces))
	}
	for _, s := range surfaces {
		for name, sentinel := range allSentinels() {
			if strings.Contains(s.text, sentinel) {
				t.Errorf("%s reached %s", name, s.what)
			}
		}
		// The encoded id_token as a whole, not just its signature: a
		// surface that printed the JWT would leak every claim in it.
		if strings.Contains(s.text, "eyJ") {
			t.Errorf("an encoded token reached %s", s.what)
		}
	}
}
