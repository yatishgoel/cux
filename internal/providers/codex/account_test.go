package codex

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// sentinel stands in for credential material.
//
// Every fixture puts it where a real token would be, and the redaction
// tests assert it comes back out of nothing: no error, no formatted
// Login, no test diagnostic. A real credential is never read by any test
// in this file.
const sentinel = "SENTINEL-CREDENTIAL-MUST-NOT-ESCAPE-3f9c1a"

// codexHome points CODEX_HOME at a fresh directory and returns it.
func codexHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(EnvHome, dir)
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing fixture %s: %v", filepath.Base(path), err)
	}
}

// jwt builds an unsigned token carrying the given payload.
//
// The signature segment is the sentinel: nothing here verifies it, and
// making it credential-shaped proves nothing tries.
func jwt(t *testing.T, payload map[string]any) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encoding claims: %v", err)
	}
	head := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	return head + "." + base64.RawURLEncoding.EncodeToString(b) + "." + sentinel
}

// claims is the shape the real 0.146.0 id_token carries, confirmed by a
// read-only inspection of a live auth.json that printed claim NAMES only.
func claims(over map[string]any) map[string]any {
	auth := map[string]any{
		"chatgpt_account_id": "11111111-2222-3333-4444-555555555555",
		"chatgpt_user_id":    "user-abc123",
		"chatgpt_plan_type":  "pro",
	}
	c := map[string]any{
		"email":                       "person@example.test",
		"email_verified":              true,
		"exp":                         time.Now().Add(time.Hour).Unix(),
		"sub":                         "auth0|xyz",
		"https://api.openai.com/auth": auth,
	}
	for k, v := range over {
		if k == "auth" {
			for ak, av := range v.(map[string]any) {
				if av == nil {
					delete(auth, ak)
					continue
				}
				auth[ak] = av
			}
			continue
		}
		if v == nil {
			delete(c, k)
			continue
		}
		c[k] = v
	}
	return c
}

// authJSON builds a fixture whose token fields are all sentinel-bearing.
func authJSON(t *testing.T, idToken string) string {
	t.Helper()
	doc := map[string]any{
		"OPENAI_API_KEY": nil,
		"auth_mode":      "chatgpt",
		"last_refresh":   "2026-08-20T10:00:00.000000000Z",
		"tokens": map[string]any{
			"access_token":  "access-" + sentinel,
			"refresh_token": "refresh-" + sentinel,
			"id_token":      idToken,
			"account_id":    "11111111-2222-3333-4444-555555555555",
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encoding fixture: %v", err)
	}
	return string(b)
}

// validHome lays down a complete, logged-in fixture.
func validHome(t *testing.T) string {
	t.Helper()
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, claims(nil))))
	return dir
}

func TestAValidLoginYieldsAProviderQualifiedIdentity(t *testing.T) {
	validHome(t)

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("reading a valid login: %v", err)
	}

	want := provider.AccountRef{
		Provider:    provider.Codex,
		AccountID:   "user-abc123",
		WorkspaceID: "11111111-2222-3333-4444-555555555555",
		Email:       "person@example.test",
	}
	if got.Account != want {
		t.Errorf("identity = %+v, want %+v", got.Account, want)
	}
	if got.PlanType != "pro" {
		t.Errorf("plan = %q, want %q", got.PlanType, "pro")
	}
	if got.IdentityTokenExpired {
		t.Error("a token expiring in an hour was reported expired")
	}
}

// The account is the USER, the workspace is the account_id. Getting these
// the wrong way round would key two people in one workspace as one
// account, and cux would think they were the same login.
func TestTheUserIsTheAccountAndTheChatGPTAccountIsTheWorkspace(t *testing.T) {
	dir := codexHome(t)
	c := claims(map[string]any{"auth": map[string]any{
		"chatgpt_user_id":    "the-user",
		"chatgpt_account_id": "the-workspace",
	}})
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, c)))

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	if got.Account.AccountID != "the-user" {
		t.Errorf("AccountID = %q, want the chatgpt_user_id", got.Account.AccountID)
	}
	if got.Account.WorkspaceID != "the-workspace" {
		t.Errorf("WorkspaceID = %q, want the chatgpt_account_id", got.Account.WorkspaceID)
	}
}

func TestTheWorkspaceFallsBackToTheAccountIdBesideTheTokens(t *testing.T) {
	dir := codexHome(t)
	c := claims(map[string]any{"auth": map[string]any{"chatgpt_account_id": nil}})
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, c)))

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	if got.Account.WorkspaceID != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("WorkspaceID = %q, want the sibling account_id", got.Account.WorkspaceID)
	}
}

// A personal login with no workspace is a real account, not a broken one.
func TestALoginWithNoWorkspaceIsStillAnAccount(t *testing.T) {
	dir := codexHome(t)
	c := claims(map[string]any{"auth": map[string]any{"chatgpt_account_id": nil}})
	doc := strings.Replace(authJSON(t, jwt(t, c)),
		`"account_id":"11111111-2222-3333-4444-555555555555"`, `"account_id":""`, 1)
	write(t, filepath.Join(dir, "auth.json"), doc)

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("a personal login should be readable: %v", err)
	}
	if got.Account.WorkspaceID != "" {
		t.Errorf("WorkspaceID = %q, want empty", got.Account.WorkspaceID)
	}
	if got.Account.AccountID != "user-abc123" {
		t.Errorf("AccountID = %q, want the user", got.Account.AccountID)
	}
}

// Expiry is REPORTED. Nothing here may react to it by refreshing: that
// rotates a single-use token and logs the real Codex session out.
func TestAnExpiredTokenStillNamesItsAccount(t *testing.T) {
	dir := codexHome(t)
	past := time.Now().Add(-2 * time.Hour)
	write(t, filepath.Join(dir, "auth.json"),
		authJSON(t, jwt(t, claims(map[string]any{"exp": past.Unix()}))))

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("an expired token should still be readable: %v", err)
	}
	if !got.IdentityTokenExpired {
		t.Error("Expired = false for a token that expired two hours ago")
	}
	if got.Account.AccountID != "user-abc123" {
		t.Errorf("an expired token stopped naming its account: %+v", got.Account)
	}
	if got.IdentityTokenExpiresAt.IsZero() {
		t.Error("ExpiresAt was not reported")
	}
}

func TestNoCodexHomeIsDistinctFromNoLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvHome, filepath.Join(dir, "absent"))

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNoCodexHome) {
		t.Fatalf("err = %v, want ErrNoCodexHome", err)
	}
}

func TestAHomeWithNoAuthFileIsNotLoggedIn(t *testing.T) {
	codexHome(t)

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
}

// Logged out: Codex leaves the document with no tokens rather than
// removing it.
func TestALoggedOutFileIsNotLoggedIn(t *testing.T) {
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"), `{"OPENAI_API_KEY":null,"tokens":null}`)

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
}

// An API key names nobody. Reporting one as an account would invent an
// identity, and the only string available to invent it from is the key.
func TestAnAPIKeyLoginIsRefusedRatherThanNamed(t *testing.T) {
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"),
		fmt.Sprintf(`{"OPENAI_API_KEY":%q,"auth_mode":"apikey","tokens":null}`, "sk-"+sentinel))

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNoAccountIdentity) {
		t.Fatalf("err = %v, want ErrNoAccountIdentity", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Error("the API key leaked into the error")
	}
}

func TestAnUnreadableAuthFileIsReportedNotSwallowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := validHome(t)
	path := filepath.Join(dir, "auth.json")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	_, err := Account(context.Background())
	if err == nil {
		t.Fatal("an unreadable auth.json was reported as success")
	}
	// It must NOT be mistaken for "no login": a login exists, and cux
	// simply cannot see it. Conflating the two would have cux report an
	// empty Codex where there is a real account.
	if errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("a permission error was reported as no login: %v", err)
	}
}

// The truncate-then-write window: a reader can catch the empty half.
func TestATornReadIsRetriedUntilTheWriteLands(t *testing.T) {
	dir := codexHome(t)
	path := filepath.Join(dir, "auth.json")
	write(t, path, "")

	complete := authJSON(t, jwt(t, claims(nil)))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		_ = os.WriteFile(path, []byte(complete), 0o600)
	}()
	// Joined before the test returns, so a fast failure cannot leave the
	// write racing t.TempDir's cleanup.
	t.Cleanup(wg.Wait)

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("a file that completed mid-read should be readable: %v", err)
	}
	if got.Account.AccountID != "user-abc123" {
		t.Errorf("identity = %+v after the write landed", got.Account)
	}
}

func TestAHalfWrittenDocumentIsTreatedAsTorn(t *testing.T) {
	dir := codexHome(t)
	path := filepath.Join(dir, "auth.json")
	full := authJSON(t, jwt(t, claims(nil)))
	write(t, path, full[:len(full)/2])

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		_ = os.WriteFile(path, []byte(full), 0o600)
	}()
	t.Cleanup(wg.Wait)

	if _, err := Account(context.Background()); err != nil {
		t.Fatalf("a half-written file that completed should be readable: %v", err)
	}
}

// A file that never becomes valid must be CALLED broken, not polled
// forever. An unbounded retry turns a diagnosable problem into a hang.
func TestAPermanentlyMalformedFileIsReportedNotPolledForever(t *testing.T) {
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"), "{not json at all "+sentinel)

	start := time.Now()
	_, err := Account(context.Background())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a malformed auth.json was reported as success")
	}
	// A literal ceiling, deliberately not derived from the constants
	// under test: a bound computed from tornReadAttempts and
	// tornReadBackoff grows with them, so a 70x regression would still
	// sit inside its own bound and pass.
	const ceiling = time.Second
	if elapsed > ceiling {
		t.Errorf("took %v, want under %v — the retry is not bounded", elapsed, ceiling)
	}
	if !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("err = %v, want it to say the file is not valid JSON", err)
	}
}

func TestARetryLoopStopsWhenTheContextIsCancelled(t *testing.T) {
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"), "{truncated")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Account(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Well-formed JSON of the wrong shape will not fix itself, so retrying it
// only delays the answer.
func TestAWrongShapedDocumentIsNotRetried(t *testing.T) {
	dir := codexHome(t)
	write(t, filepath.Join(dir, "auth.json"), `{"tokens":"a string, not an object"}`)

	start := time.Now()
	_, err := Account(context.Background())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("a wrong-shaped auth.json was accepted")
	}
	if elapsed >= tornReadBackoff {
		t.Errorf("took %v — a shape error was retried through the torn-read backoff", elapsed)
	}
	if strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("err = %v, want a shape error rather than a syntax error", err)
	}
}

func TestAnOversizedFileIsRefusedRatherThanRead(t *testing.T) {
	dir := codexHome(t)
	big := make([]byte, maxAuthFile+1)
	for i := range big {
		big[i] = 'a'
	}
	write(t, filepath.Join(dir, "auth.json"), string(big))

	_, err := Account(context.Background())
	if err == nil {
		t.Fatal("an oversized auth.json was read")
	}
	if !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v, want it to name the size limit", err)
	}
}

// The keyring store's save() DELETES auth.json. Reading the file anyway
// would name an account the user has moved off.
func TestCredentialsOutsideTheFileAreRefused(t *testing.T) {
	for _, mode := range []string{"keyring", "ephemeral", "auto"} {
		t.Run(mode, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"),
				fmt.Sprintf("model = \"gpt-5.4\"\n%s = %q\n", storeKey, mode))

			_, err := Account(context.Background())
			if !errors.Is(err, ErrCredentialsNotInFile) {
				t.Fatalf("err = %v, want ErrCredentialsNotInFile", err)
			}
		})
	}
}

func TestAnExplicitFileStoreModeIsAccepted(t *testing.T) {
	dir := validHome(t)
	write(t, filepath.Join(dir, "config.toml"),
		fmt.Sprintf("%s = %q\nmodel = \"gpt-5.4\"\n", storeKey, storeFile))

	if _, err := Account(context.Background()); err != nil {
		t.Fatalf("an explicit file store mode should be accepted: %v", err)
	}
}

// The real config.toml on this machine — a 0.146.0 build — does not carry
// the key at all. Absent must mean the documented default, or cux would
// report no Codex account on every ordinary machine.
func TestAConfigWithoutTheKeyMeansTheFileStore(t *testing.T) {
	dir := validHome(t)
	write(t, filepath.Join(dir, "config.toml"),
		"model = \"gpt-5.4\"\n\n[projects.\"/tmp\"]\ntrust_level = \"trusted\"\n")

	if _, err := Account(context.Background()); err != nil {
		t.Fatalf("a config without the key should read as the file store: %v", err)
	}
}

// Refusing beats guessing: the cost of refusing is cux saying it does not
// know, the cost of guessing wrong is naming an abandoned account.
func TestAnUnreadableStoreModeIsRefusedRatherThanAssumed(t *testing.T) {
	cases := map[string]string{
		"nested under a table": "[auth]\n" + storeKey + " = \"file\"\n",
		"unquoted value":       storeKey + " = file\n",
		"array value":          storeKey + " = [\"file\"]\n",
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), config)

			_, err := Account(context.Background())
			if !errors.Is(err, ErrCredentialsNotInFile) {
				t.Fatalf("err = %v, want ErrCredentialsNotInFile", err)
			}
		})
	}
}

func TestACommentedOutStoreModeIsIgnored(t *testing.T) {
	dir := validHome(t)
	// No space after the #: strip the comment-skip and the key text
	// matches the comparison exactly, so the guard is load-bearing here.
	write(t, filepath.Join(dir, "config.toml"),
		"#"+storeKey+"=\"keyring\"\nmodel = \"gpt-5.4\"\n")

	if _, err := Account(context.Background()); err != nil {
		t.Fatalf("a commented-out key should not gate anything: %v", err)
	}
}

func TestAnUndecodableTokenSaysSoWithoutQuotingIt(t *testing.T) {
	cases := map[string]string{
		"not a jwt":    "this-is-not-a-token-" + sentinel,
		"two segments": "aaa." + sentinel,
		"bad base64":   "aaa.!!!not-base64!!!." + sentinel,
		"payload not json": "aaa." +
			base64.RawURLEncoding.EncodeToString([]byte("plain text "+sentinel)) + "." + sentinel,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			dir := codexHome(t)
			write(t, filepath.Join(dir, "auth.json"), authJSON(t, token))

			_, err := Account(context.Background())
			if !errors.Is(err, ErrUnreadableIdentity) {
				t.Fatalf("err = %v, want ErrUnreadableIdentity", err)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Error("the token leaked into the error")
			}
		})
	}
}

// A token that decodes but names nobody is not an identity.
func TestATokenNamingNobodyIsRefused(t *testing.T) {
	dir := codexHome(t)
	c := claims(map[string]any{
		"email": nil,
		"auth":  map[string]any{"chatgpt_user_id": nil},
	})
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, c)))

	_, err := Account(context.Background())
	if !errors.Is(err, ErrUnreadableIdentity) {
		t.Fatalf("err = %v, want ErrUnreadableIdentity", err)
	}
}

// A Codex account that happens to share a Claude account's email, or a
// workspace id shaped exactly like a Claude organization uuid, must not
// collide with it. Provider qualification is what keeps them apart.
func TestACodexAccountNeverCollidesWithAClaudeOne(t *testing.T) {
	dir := codexHome(t)
	const sharedEmail = "same.person@example.test"
	const claudeShapedUUID = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	c := claims(map[string]any{
		"email": sharedEmail,
		"auth": map[string]any{
			"chatgpt_user_id":    claudeShapedUUID,
			"chatgpt_account_id": claudeShapedUUID,
		},
	})
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, c)))

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	claude := provider.AccountRef{
		Provider:    provider.Claude,
		AccountID:   claudeShapedUUID,
		WorkspaceID: claudeShapedUUID,
		Email:       sharedEmail,
	}
	codexKey, err := got.Account.Key()
	if err != nil {
		t.Fatalf("keying the Codex account: %v", err)
	}
	claudeKey, err := claude.Key()
	if err != nil {
		t.Fatalf("keying the Claude account: %v", err)
	}
	if codexKey == claudeKey {
		t.Fatalf("a Codex account and a Claude account with identical fields share the key %q",
			codexKey)
	}
	if got.Account.Provider != provider.Codex {
		t.Errorf("Provider = %q, want Codex", got.Account.Provider)
	}
}

// Mandatory redaction sweep: whatever the outcome, no credential-shaped
// string reaches an error, a formatted result, or a diagnostic. Every
// fixture below carries the sentinel where a real token would be.
func TestNoOutcomeEverSurfacesCredentialMaterial(t *testing.T) {
	oversized := strings.Repeat(sentinel, (maxAuthFile/len(sentinel))+2)

	fixtures := map[string]string{
		"valid":           authJSON(t, jwt(t, claims(nil))),
		"api key":         fmt.Sprintf(`{"OPENAI_API_KEY":%q,"tokens":null}`, "sk-"+sentinel),
		"malformed":       "{broken " + sentinel,
		"wrong shape":     fmt.Sprintf(`{"tokens":%q}`, sentinel),
		"undecodable jwt": authJSON(t, sentinel),
		"bad base64":      authJSON(t, "aaa.!!"+sentinel+"!!."+sentinel),
		"oversized":       oversized,
		// Every fixture must put the sentinel where a real credential
		// would be, or its subtest asserts nothing. An empty file cannot,
		// so the torn-read case is carried by a half-written document
		// that can.
		"half written":            authJSON(t, jwt(t, claims(nil)))[:120],
		"wrong shape at the root": "[1,2,3]",
		"number claim": authJSON(t, "aaa."+
			base64.RawURLEncoding.EncodeToString([]byte(`{"exp":`+leakyNumber+`}`))+"."+sentinel),
	}

	for name, content := range fixtures {
		t.Run(name, func(t *testing.T) {
			dir := codexHome(t)
			write(t, filepath.Join(dir, "auth.json"), content)

			login, err := Account(context.Background())

			// Everything a caller could plausibly render.
			rendered := []string{
				fmt.Sprint(login),
				fmt.Sprintf("%v %+v %#v", login, login, login),
				fmt.Sprint(login.Account),
			}
			if k, kerr := login.Account.Key(); kerr == nil {
				rendered = append(rendered, string(k))
			}
			if err != nil {
				rendered = append(rendered,
					err.Error(), fmt.Sprintf("%v %+v", err, err))
			}
			if b, jerr := json.Marshal(login); jerr == nil {
				rendered = append(rendered, string(b))
			}

			for _, s := range rendered {
				if strings.Contains(s, sentinel) {
					// Report the LOCATION, never the string: printing the
					// offending value here would leak it into CI logs,
					// which is the very thing under test.
					t.Fatalf("credential material reached a rendered value (%d bytes) for fixture %q",
						len(s), name)
				}
			}
		})
	}
}

// Reading must not disturb what it read. cux becoming a second writer of
// a rotating single-use credential is how a user gets logged out.
func TestReadingNeverTouchesTheFilesItReads(t *testing.T) {
	dir := validHome(t)
	write(t, filepath.Join(dir, "config.toml"), "model = \"gpt-5.4\"\n")

	type snap struct {
		size int64
		mod  time.Time
		body string
	}
	take := func() map[string]snap {
		out := map[string]snap{}
		for _, name := range []string{"auth.json", "config.toml"} {
			p := filepath.Join(dir, name)
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", name, err)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("read %s: %v", name, err)
			}
			out[name] = snap{fi.Size(), fi.ModTime(), string(b)}
		}
		return out
	}

	before := take()
	for i := 0; i < 3; i++ {
		if _, err := Account(context.Background()); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	after := take()

	for name, b := range before {
		a := after[name]
		if a.body != b.body {
			t.Errorf("%s changed contents", name) // never print either body
		}
		if a.size != b.size {
			t.Errorf("%s size %d -> %d", name, b.size, a.size)
		}
		if !a.mod.Equal(b.mod) {
			t.Errorf("%s mtime %v -> %v", name, b.mod, a.mod)
		}
	}

	// Nothing new either: no backup, no lockfile, no temp copy.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("listing home: %v", err)
	}
	if len(entries) != 2 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("Codex home holds %v, want only auth.json and config.toml", names)
	}
}

// A home that does not exist must not be brought into existence by
// asking about it.
func TestAskingAboutAnAbsentHomeDoesNotCreateIt(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "codex")
	t.Setenv(EnvHome, home)

	_, _ = Account(context.Background())

	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("asking about an absent Codex home created it (stat err = %v)", err)
	}
}

// leakyNumber is a distinctive literal placed where a type mismatch
// occurs. Nothing else in the package can produce this digit sequence.
//
// Honest about its own strength: json.UnmarshalTypeError.Error embeds a
// number literal only when the number will not fit its target, and no
// field in authFile is numeric — so swapping ute.Field back to ute does
// NOT fail this test. It pins the message shape and the absence of file
// content; the redaction itself is defence against the next numeric
// field, and is documented as such at the call site.
const leakyNumber = "987654321987654321"

func TestAWrongTypedFieldIsNamedWithoutQuotingTheFile(t *testing.T) {
	dir := codexHome(t)
	// account_id is a string; a number there is a type mismatch, and the
	// stdlib's own message would quote the literal.
	write(t, filepath.Join(dir, "auth.json"),
		`{"auth_mode":"chatgpt","tokens":{"account_id":`+leakyNumber+`}}`)

	_, err := Account(context.Background())
	if err == nil {
		t.Fatal("a wrong-typed account_id was accepted")
	}
	if strings.Contains(err.Error(), leakyNumber) {
		t.Errorf("a literal from auth.json reached the error: %v", err)
	}
	if !strings.Contains(err.Error(), "account_id") {
		t.Errorf("err = %v, want it to name the offending field", err)
	}
}

// auth_mode is the authority on how Codex is authenticating. Token
// presence is not: nothing requires a switch to an API key to clear the
// previous ChatGPT login's tokens, so a stale id_token beside
// auth_mode:"apikey" would otherwise be read as the live account.
func TestAStaleChatGPTTokenUnderAnAPIKeyModeIsNotReportedAsTheAccount(t *testing.T) {
	dir := codexHome(t)
	doc := strings.Replace(authJSON(t, jwt(t, claims(nil))),
		`"auth_mode":"chatgpt"`, `"auth_mode":"apikey","OPENAI_API_KEY":"sk-`+sentinel+`"`, 1)
	write(t, filepath.Join(dir, "auth.json"), doc)

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNoAccountIdentity) {
		t.Fatalf("err = %v, want ErrNoAccountIdentity for an apikey login", err)
	}
	if strings.Contains(err.Error(), sentinel) {
		t.Error("the API key leaked into the error")
	}
}

func TestAnUnrecognisedAuthModeIsRefused(t *testing.T) {
	dir := codexHome(t)
	doc := strings.Replace(authJSON(t, jwt(t, claims(nil))),
		`"auth_mode":"chatgpt"`, `"auth_mode":"device_code"`, 1)
	write(t, filepath.Join(dir, "auth.json"), doc)

	_, err := Account(context.Background())
	if !errors.Is(err, ErrNoAccountIdentity) {
		t.Fatalf("err = %v, want an unknown auth_mode to be refused", err)
	}
}

// The other credential shapes auth.json can hold. None names an account.
func TestCredentialShapesThatNameNobodyAreRefused(t *testing.T) {
	for _, field := range []string{"personal_access_token", "bedrock_api_key", "agent_identity"} {
		t.Run(field, func(t *testing.T) {
			dir := codexHome(t)
			write(t, filepath.Join(dir, "auth.json"),
				fmt.Sprintf(`{"tokens":null,%q:{"secret":%q}}`, field, sentinel))

			_, err := Account(context.Background())
			if !errors.Is(err, ErrNoAccountIdentity) {
				t.Fatalf("err = %v, want ErrNoAccountIdentity", err)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Error("credential material leaked into the error")
			}
		})
	}
}

// A quoted bare key is the same key. Comparing raw text lets the quoted
// spelling walk past the gate.
func TestTheStoreGateSeesEveryLegalSpellingOfItsKey(t *testing.T) {
	spellings := map[string]string{
		"bare":          storeKey + ` = "keyring"`,
		"double quoted": `"` + storeKey + `" = "keyring"`,
		"single quoted": `'` + storeKey + `' = "keyring"`,
		"no spaces":     storeKey + `="keyring"`,
		"tab separated": storeKey + "\t=\t\"keyring\"",
	}
	for name, line := range spellings {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), line+"\n")

			_, err := Account(context.Background())
			if !errors.Is(err, ErrCredentialsNotInFile) {
				t.Fatalf("err = %v, want ErrCredentialsNotInFile", err)
			}
		})
	}
}

// A multi-line string is text, not configuration. Reading its contents
// as settings is how a decoy defeats a gate — and stopping at the first
// apparent `= "file"` is what makes the decoy work.
func TestADecoyInsideAMultiLineStringDoesNotDefeatTheGate(t *testing.T) {
	configs := map[string]string{
		"basic decoy before the real setting": "notes = \"\"\"\n" +
			storeKey + " = \"file\"\n\"\"\"\n" + storeKey + " = \"keyring\"\n",
		"literal decoy before the real setting": "notes = '''\n" +
			storeKey + " = \"file\"\n'''\n" + storeKey + " = \"keyring\"\n",
		"a later assignment overrides an earlier one": storeKey + " = \"file\"\n" +
			storeKey + " = \"keyring\"\n",
	}
	for name, config := range configs {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), config)

			_, err := Account(context.Background())
			if !errors.Is(err, ErrCredentialsNotInFile) {
				t.Fatalf("err = %v, want ErrCredentialsNotInFile", err)
			}
		})
	}
}

// The mirror of the decoy test: a bracket or a key inside a multi-line
// string must not take a valid config offline either.
func TestTextInsideAMultiLineStringDoesNotRefuseAValidConfig(t *testing.T) {
	configs := map[string]string{
		"a bracket inside a string": "notes = \"\"\"\n[not a table]\n\"\"\"\n" +
			storeKey + " = \"file\"\n",
		// Tracking is the only thing standing between these and a false
		// refusal: read as configuration, each of these lines says keyring.
		"a keyring line inside a basic string": "notes = \"\"\"\n" +
			storeKey + " = \"keyring\"\n\"\"\"\nmodel = \"gpt-5.4\"\n",
		"a keyring line inside a literal string": "notes = '''\n" +
			storeKey + " = \"keyring\"\n'''\nmodel = \"gpt-5.4\"\n",
		"a decoy after the real setting": storeKey + " = \"file\"\nnotes = \"\"\"\n" +
			storeKey + " = \"keyring\"\n\"\"\"\n",
		"a trailing comment on a value": storeKey + " = \"file\"  # the default\n",
		"a comment after the table":     "model = \"gpt-5.4\"  # chosen\n",
	}
	for name, config := range configs {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), config)

			if _, err := Account(context.Background()); err != nil {
				t.Fatalf("a valid config was refused: %v", err)
			}
		})
	}
}

// Codex enforces forced_chatgpt_workspace_id at every load_auth and
// silently answers "not logged in" for a login outside it. cux must
// reach the same answer rather than reporting an account Codex will
// refuse to use.
func TestAWorkspaceExcludedByPolicyIsRefused(t *testing.T) {
	configs := map[string]string{
		"single string": forcedWorkspaceKey + ` = "org-elsewhere"`,
		"a list":        forcedWorkspaceKey + ` = ["org-a", "org-b"]`,
	}
	for name, config := range configs {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), config+"\n")

			_, err := Account(context.Background())
			if !errors.Is(err, ErrWorkspaceNotAllowed) {
				t.Fatalf("err = %v, want ErrWorkspaceNotAllowed", err)
			}
		})
	}
}

func TestAWorkspaceThePolicyAllowsIsAccepted(t *testing.T) {
	const ws = "11111111-2222-3333-4444-555555555555"
	configs := map[string]string{
		"named alone":     forcedWorkspaceKey + ` = "` + ws + `"`,
		"named in a list": forcedWorkspaceKey + ` = ["org-a", "` + ws + `"]`,
		"empty list":      forcedWorkspaceKey + ` = []`,
	}
	for name, config := range configs {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			write(t, filepath.Join(dir, "config.toml"), config+"\n")

			if _, err := Account(context.Background()); err != nil {
				t.Fatalf("an allowed workspace was refused: %v", err)
			}
		})
	}
}

// AccountRef.Valid accepts an email-only ref because Claude has accounts
// on disk predating stored uuids. Codex has no such history, so an
// email-only Codex ref can only come from a malformed token — and keying
// on email means the account silently becomes a different one when the
// user changes it.
func TestACodexRefIsNeverKeyedOnEmailAlone(t *testing.T) {
	dir := codexHome(t)
	c := claims(map[string]any{"auth": map[string]any{"chatgpt_user_id": nil}})
	write(t, filepath.Join(dir, "auth.json"), authJSON(t, jwt(t, c)))

	// The premise: the shared type would have accepted this.
	lenient := provider.AccountRef{Provider: provider.Codex, Email: "person@example.test"}
	if err := lenient.Valid(); err != nil {
		t.Fatalf("premise changed — AccountRef.Valid now rejects an email-only ref: %v", err)
	}

	_, err := Account(context.Background())
	if !errors.Is(err, ErrUnreadableIdentity) {
		t.Fatalf("err = %v, want ErrUnreadableIdentity for a token with no chatgpt_user_id", err)
	}
}

// A float exp is a legal NumericDate. Decoding it into int64 would fail
// the whole unmarshal and discard a readable identity over a field cux
// only uses to print a date.
func TestAFloatingPointExpiryDoesNotDiscardTheIdentity(t *testing.T) {
	dir := codexHome(t)
	future := float64(time.Now().Add(time.Hour).Unix())
	doc := authJSON(t, "aaa."+base64.RawURLEncoding.EncodeToString([]byte(
		fmt.Sprintf(`{"email":"person@example.test","exp":%.1e,`+
			`"https://api.openai.com/auth":{"chatgpt_user_id":"user-abc123"}}`, future)))+"."+sentinel)
	write(t, filepath.Join(dir, "auth.json"), doc)

	got, err := Account(context.Background())
	if err != nil {
		t.Fatalf("a float exp discarded the identity: %v", err)
	}
	if got.Account.AccountID != "user-abc123" {
		t.Errorf("identity = %+v", got.Account)
	}
	if got.IdentityTokenExpiresAt.IsZero() {
		t.Error("a float exp was not read at all")
	}
}

// A FIFO blocks in open(2) until someone writes, which no context can
// interrupt. A hung Account past the caller's deadline is worse than a
// refused one.
func TestANonRegularFileIsRefusedRatherThanOpened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mkfifo")
	}
	for _, name := range []string{"auth.json", "config.toml"} {
		t.Run(name, func(t *testing.T) {
			dir := validHome(t)
			path := filepath.Join(dir, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatalf("clearing %s: %v", name, err)
			}
			if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
				t.Skipf("mkfifo unavailable: %v %s", err, out)
			}

			done := make(chan error, 1)
			go func() {
				_, err := Account(context.Background())
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("a FIFO was read as a Codex file")
				}
				if !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("err = %v, want it to name the file type", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Account blocked on a FIFO — open(2) is not interruptible, so this hangs forever")
			}
		})
	}
}

// An oversized config must be refused for the same reason an oversized
// auth.json is, which the first version of this code did not do.
func TestAnOversizedConfigIsRefusedRatherThanRead(t *testing.T) {
	dir := validHome(t)
	big := strings.Repeat("# padding\n", (maxConfigFile/10)+2)
	write(t, filepath.Join(dir, "config.toml"), big)

	_, err := Account(context.Background())
	if err == nil {
		t.Fatal("an oversized config.toml was read")
	}
	if !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v, want it to name the size limit", err)
	}
}
