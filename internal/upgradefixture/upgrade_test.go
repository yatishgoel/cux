// Package upgradefixture holds no code. It answers one question that
// §43 and §44 ask and nothing else in the tree answers behaviourally:
// when cux upgrades itself, does anything else on disk change?
//
// internal/audit already forbids the updater from importing creds,
// codexstore, store, switcher, memory, task, ownership, wrapper, monitor,
// providers or remote — it cannot modify them because it cannot name
// them. That is a strong guarantee about the Go code. It says nothing
// about the shell installer, which is the path a real upgrade takes.
//
// So this snapshots the WHOLE home directory rather than the paths a
// reader happens to think of. An assertion that names the files it
// expects to be preserved can only protect the files its author
// remembered; an assertion that nothing changed except the binary
// protects the ones they did not.
package upgradefixture

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// The literal base URLs in the shipped script and how many times each
// appears, asserted so a script that stops using them fails here rather
// than silently exercising a rewrite that changed nothing.
var rewrites = map[string]int{
	"https://api.github.com": 3,
	"https://github.com":     1,
}

type fixture struct {
	t      *testing.T
	home   string
	bindir string
	script string
	asset  string
	api    map[string][]byte
	dl     map[string][]byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer")
	}
	home := t.TempDir()
	f := &fixture{
		t:      t,
		home:   home,
		bindir: filepath.Join(home, ".local", "bin"),
		asset:  "cux-" + runtime.GOOS + "-" + runtime.GOARCH,
		api:    map[string][]byte{},
		dl:     map[string][]byte{},
	}

	serve := func(table map[string][]byte) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if body, ok := table[r.URL.Path]; ok {
				_, _ = w.Write(body)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	apiSrv, dlSrv := serve(f.api), serve(f.dl)

	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "install.sh"))
	if err != nil {
		t.Fatalf("reading install.sh: %v", err)
	}
	s := string(raw)
	for host, want := range rewrites {
		if got := strings.Count(s, host); got != want {
			t.Fatalf("install.sh contains %q %d times, expected %d", host, got, want)
		}
	}
	s = strings.ReplaceAll(s, "https://api.github.com", apiSrv.URL)
	s = strings.ReplaceAll(s, "https://github.com", dlSrv.URL)
	f.script = filepath.Join(t.TempDir(), "install.sh")
	if err := os.WriteFile(f.script, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}

	f.api["/repos/o/r"] = []byte(`{"full_name":"o/r"}`)
	return f
}

func (f *fixture) publish(tag, version string) {
	f.t.Helper()
	f.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"` + tag + `"}`)
	f.api["/repos/o/r/releases/tags/"+tag] = []byte(`{"tag_name":"` + tag + `"}`)
	bin := []byte("#!/bin/sh\necho \"cux " + version + "\"\n")
	f.serveAsset(tag, bin, hashOf(bin))
}

func (f *fixture) serveAsset(tag string, bin []byte, digest string) {
	base := "/o/r/releases/download/" + tag + "/"
	f.dl[base+f.asset] = bin
	f.dl[base+f.asset+".sha256"] = []byte(digest + "  " + f.asset + "\n")
}

func (f *fixture) install(env ...string) (string, error) {
	f.t.Helper()
	cmd := exec.Command("sh", f.script)
	cmd.Env = append(os.Environ(),
		"HOME="+f.home, "CUX_NO_BANNER=1", "CUX_REPO=o/r",
		"CUX_INSTALL_DIR="+f.bindir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *fixture) installedVersion() string {
	out, err := exec.Command(filepath.Join(f.bindir, "cux"), "version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// seedUserState writes the things an upgrade must not touch.
//
// Real paths, so the fixture is testing the layout cux actually uses —
// but the assertion does not depend on knowing them.
func (f *fixture) seedUserState() {
	f.t.Helper()
	files := map[string]string{
		// Claude credential custody. cux holds the only copy of some of
		// these; losing one is not recoverable by logging in again.
		".claude/.credentials.json": `{"claudeAiOauth":{"accessToken":"SEEDED-NOT-REAL"}}`,
		".claude/settings.json":     `{"hooks":{"PreToolUse":[]}}`,
		// Codex slot custody.
		".cux/codex/slot-1/auth.json": `{"tokens":{"id_token":"SEEDED-NOT-REAL"}}`,
		".cux/codex/slot-2/auth.json": `{"tokens":{"id_token":"SEEDED-NOT-REAL"}}`,
		// cux's own state, on both layouts so the fixture does not depend
		// on which one this platform uses.
		".local/share/cux/state.json":                `{"version":1,"active":2}`,
		".local/share/cux/swap-history.json":         `{"entries":[]}`,
		".local/share/cux/accounts/account-1.json":   `{"email":"seed@example.invalid"}`,
		"Library/Application Support/cux/state.json": `{"version":1,"active":2}`,
		// Shared project memory and task ownership.
		".local/share/cux/projects/p1/memory.json":    `{"version":1,"entries":[{"id":"m1"}]}`,
		".local/share/cux/projects/p1/tasks.json":     `{"version":1,"tasks":[{"id":"t1","owner":"claude-1"}]}`,
		".local/share/cux/projects/p1/ownership.json": `{"version":1,"claims":[]}`,
	}
	for rel, body := range files {
		p := filepath.Join(f.home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
}

// snapshot hashes every file under home except the installed binary.
func (f *fixture) snapshot() map[string]string {
	f.t.Helper()
	binary := filepath.Join(f.bindir, "cux")
	out := map[string]string{}
	err := filepath.Walk(f.home, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || p == binary {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		rel, _ := filepath.Rel(f.home, p)
		out[rel] = hashOf(b) + fmt.Sprintf(" mode=%v", fi.Mode().Perm())
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// diff reports what changed between two snapshots, in a form a reader can
// act on rather than a boolean.
func diff(before, after map[string]string) []string {
	var out []string
	for k, v := range before {
		switch av, ok := after[k]; {
		case !ok:
			out = append(out, "DELETED  "+k)
		case av != v:
			out = append(out, "MODIFIED "+k)
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			out = append(out, "CREATED  "+k)
		}
	}
	sort.Strings(out)
	return out
}

// §43. An upgrade replaces one file.
//
// Not "an upgrade does not modify these particular files" — an upgrade
// does not modify ANYTHING except the binary. Stated that way, the test
// also protects whatever a future version of cux starts keeping on disk.
func TestAnUpgradeChangesNothingButTheBinary(t *testing.T) {
	f := newFixture(t)
	f.publish("v0.4.0", "0.4.0")
	if out, err := f.install(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	f.seedUserState()
	before := f.snapshot()
	if len(before) < 10 {
		t.Fatalf("the fixture seeded only %d files; it is not testing much", len(before))
	}

	f.publish("v0.5.0", "0.5.0")
	out, err := f.install()
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	if got := f.installedVersion(); got != "cux 0.5.0" {
		t.Fatalf("after upgrade the binary reports %q\n%s", got, out)
	}

	if d := diff(before, f.snapshot()); len(d) != 0 {
		t.Fatalf("an upgrade changed %d file(s) other than the binary:\n  %s\n\n"+
			"An upgrade must not touch Claude credentials, Codex auth, the active "+
			"account, project memory or task ownership (§43).",
			len(d), strings.Join(d, "\n  "))
	}
}

// §30. A failed upgrade leaves the previous version installed AND the
// user's state untouched. The second half is the one worth stating: a
// verification failure that rolled back the binary but corrupted state
// would still be a failed upgrade.
func TestAFailedUpgradeLeavesTheOldVersionAndTheStateIntact(t *testing.T) {
	for _, tc := range []struct {
		name    string
		publish func(*fixture)
	}{
		{"checksum mismatch", func(f *fixture) {
			f.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"v0.5.0"}`)
			f.serveAsset("v0.5.0", []byte("#!/bin/sh\necho \"cux 0.5.0\"\n"), strings.Repeat("a", 64))
		}},
		{"artefact that is not cux", func(f *fixture) {
			f.api["/repos/o/r/releases/latest"] = []byte(`{"tag_name":"v0.5.0"}`)
			bin := []byte("")
			f.serveAsset("v0.5.0", bin, hashOf(bin))
		}},
		{"no release at all", func(f *fixture) {
			delete(f.api, "/repos/o/r/releases/latest")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.publish("v0.4.0", "0.4.0")
			if out, err := f.install(); err != nil {
				t.Fatalf("install: %v\n%s", err, out)
			}
			f.seedUserState()
			before := f.snapshot()
			binBefore := readFile(t, filepath.Join(f.bindir, "cux"))

			tc.publish(f)
			if out, err := f.install(); err == nil {
				t.Fatalf("a broken upgrade succeeded:\n%s", out)
			}

			if got := f.installedVersion(); got != "cux 0.4.0" {
				t.Errorf("the installed version is now %q, want cux 0.4.0", got)
			}
			if got := readFile(t, filepath.Join(f.bindir, "cux")); got != binBefore {
				t.Error("the working binary was replaced by a failed upgrade")
			}
			if d := diff(before, f.snapshot()); len(d) != 0 {
				t.Errorf("a failed upgrade changed %d file(s):\n  %s",
					len(d), strings.Join(d, "\n  "))
			}
		})
	}
}

// §31, behaviourally rather than by reading the comparison: the
// resolver must not walk a machine backwards on its own.
func TestAnAutomaticUpgradeNeverWalksTheVersionBackwards(t *testing.T) {
	f := newFixture(t)
	f.publish("v0.9.0", "0.9.0")
	if out, err := f.install(); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	f.seedUserState()
	before := f.snapshot()

	// The published "latest" goes backwards, which is what re-publishing
	// an older release does to GitHub's idea of latest.
	f.publish("v0.4.0", "0.4.0")
	if out, err := f.install(); err == nil {
		t.Fatalf("the installer downgraded on its own:\n%s", out)
	}
	if got := f.installedVersion(); got != "cux 0.9.0" {
		t.Fatalf("the installed version changed to %q", got)
	}
	if d := diff(before, f.snapshot()); len(d) != 0 {
		t.Errorf("a refused downgrade still changed %d file(s):\n  %s",
			len(d), strings.Join(d, "\n  "))
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("reading %s: %v", p, err)
	}
	return hashOf(b)
}

// §44 and §45. A newer cux must open an older cux's stores, and the way
// this release earns that is by not changing any persisted format at all.
//
// The check is deliberately a tripwire rather than a migration test.
// Every store already refuses a version it does not recognise, so the
// risk is not that an unreadable file is misread — it is that a version
// is bumped without anyone deciding what happens to the state already on
// disk. cux writes these documents WHOLESALE: an older binary reading a
// newer document does not merge, it rewrites, so a field only the newer
// one understands is erased on the next save. That is why nothing
// downgrades automatically, and why a bump has to be a decision.
//
// If a future slice needs to change one of these, this test is where the
// decision gets made: update the number here, and say in the same commit
// what happens to state written by the previous version.
func TestNoPersistedFormatChangedInThisRelease(t *testing.T) {
	for _, tc := range []struct {
		file string
		name string
		want string
	}{
		{"internal/memory/store.go", "StoreVersion", "1"},
		{"internal/task/store.go", "StoreVersion", "1"},
		{"internal/integrate/store.go", "StoreVersion", "1"},
		{"internal/store/store.go", "stateVersion", "1"},
		{"internal/codexstore/codexstore.go", "storeVersion", "1"},
		{"internal/ownership/ownership.go", "registryVersion", "1"},
		{"internal/handoff/envelope.go", "EnvelopeVersion", "1"},
		{"internal/memory/pack.go", "PackVersion", "1"},
	} {
		b, err := os.ReadFile(filepath.Join("..", "..", tc.file))
		if err != nil {
			t.Errorf("reading %s: %v", tc.file, err)
			continue
		}
		got := versionConst(string(b), tc.name)
		if got == "" {
			t.Errorf("%s no longer declares %s; if it moved, move this check with it",
				tc.file, tc.name)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: %s is %s, was %s.\n\n"+
				"Changing a persisted format is a decision, not a detail. cux writes "+
				"these documents wholesale, so an older binary rewrites a newer one's "+
				"file and erases what it does not understand. Say in this commit what "+
				"happens to state written by the previous version, then update this "+
				"expectation.", tc.file, tc.name, got, tc.want)
		}
	}
}

// versionConst finds `name = <digits>` in Go source, tolerating gofmt's
// alignment padding.
func versionConst(src, name string) string {
	for _, line := range strings.Split(src, "\n") {
		t := strings.TrimSpace(line)
		// Declarations appear as `const Name = 1` and, inside a grouped
		// const block, as a bare `Name = 1`.
		t = strings.TrimPrefix(t, "const ")
		if !strings.HasPrefix(t, name) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(t, name))
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(rest, "="))
		if i := strings.IndexAny(v, " /\t"); i >= 0 {
			v = v[:i]
		}
		if v != "" && strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
			return v
		}
	}
	return ""
}
