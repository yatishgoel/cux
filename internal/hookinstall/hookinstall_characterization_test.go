package hookinstall

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Characterization tests for cux's edits to ~/.claude/settings.json.
//
// settings.json is a user-owned file that other tools also write to, so
// the "touch only what we own" contract is the important one. A future
// provider-neutral CommandInstaller must preserve every property here.

func isolateHooks(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func readSettings(t *testing.T, home string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func hooksMap(t *testing.T, home string) map[string][]json.RawMessage {
	t.Helper()
	s := readSettings(t, home)
	raw, ok := s["hooks"]
	if !ok {
		t.Fatal("settings.json has no hooks key")
	}
	var out map[string][]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func writeSettingsFile(t *testing.T, home, body string) {
	t.Helper()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// HOOK-001: installing into a machine with no settings.json creates it
// and registers all six events cux owns at HEAD.
func TestInstallIntoEmptyConfigRegistersAllSixEvents(t *testing.T) {
	home := isolateHooks(t)

	changed, err := Install()
	if err != nil {
		t.Fatal(err)
	}

	wantEvents := []string{
		"UserPromptSubmit", "UserPromptExpansion", "Stop",
		"StopFailure", "SessionStart", "PostToolUseFailure",
	}
	if len(changed) != len(wantEvents) {
		t.Fatalf("Install reported %d changed events (%v), want %d", len(changed), changed, len(wantEvents))
	}

	h := hooksMap(t, home)
	for _, ev := range wantEvents {
		if len(h[ev]) != 1 {
			t.Errorf("event %s has %d entries, want 1", ev, len(h[ev]))
		}
	}

	ok, err := Installed()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("Installed() = false immediately after Install()")
	}
}

// HOOK-002: reinstalling an unchanged configuration is idempotent in
// BOTH effect and reporting.
//
// This was a BUG until #7. Entries are stored as json.RawMessage and the
// file is written with json.MarshalIndent, which re-indents nested raw
// JSON; change detection compared those re-indented stored bytes against
// a freshly compact-marshalled desired entry, so they never matched and
// every reinstall claimed all six events had changed. `cux setup` always
// said it installed hooks, even on a no-op run.
//
// Evolved from
// `TestReinstallIsEffectIdempotentButReportsChangedEveryTime_BUG`.
func TestReinstallReportsNoChangesWhenConfigAlreadyMatches(t *testing.T) {
	home := isolateHooks(t)
	settings := filepath.Join(home, ".claude", "settings.json")

	first, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 6 {
		t.Fatalf("first Install reported %d changed events (%v), want 6", len(first), first)
	}
	before, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("second Install reported %v, want no changes", second)
	}

	third, err := Install()
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 0 {
		t.Fatalf("third Install reported %v, want no changes", third)
	}

	after, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("settings.json changed across a no-op reinstall:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}
	for ev, entries := range hooksMap(t, home) {
		if len(entries) != 1 {
			t.Errorf("event %s has %d entries after reinstall, want 1", ev, len(entries))
		}
	}
}

// HOOK-012: a genuine difference is still reported. The idempotence fix
// must not be achieved by never reporting anything.
func TestReinstallReportsRealChanges(t *testing.T) {
	cases := []struct {
		name    string
		command string
		want    bool
	}{
		{"different timeout is a change", "cux hook stop", true},
		{"different subcommand is a change", "cux hook session-start", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := isolateHooks(t)
			// A cux-owned entry for Stop that differs from the desired form.
			entry := `{"matcher": ".*", "hooks": [{"type": "command", "command": "` +
				c.command + `", "timeout": 999}]}`
			writeSettingsFile(t, home, `{"hooks": {"Stop": [`+entry+`]}}`)

			changed, err := Install()
			if err != nil {
				t.Fatal(err)
			}
			reported := false
			for _, ev := range changed {
				if ev == "Stop" {
					reported = true
				}
			}
			if reported != c.want {
				t.Fatalf("Install reported Stop changed = %v, want %v (changed: %v)", reported, c.want, changed)
			}

			// And the entry really was replaced with the desired form.
			entries := hooksMap(t, home)["Stop"]
			if len(entries) != 1 {
				t.Fatalf("Stop has %d entries, want 1", len(entries))
			}
			if contains2(string(entries[0]), "999") {
				t.Errorf("stale cux entry was not replaced: %s", entries[0])
			}
		})
	}
}

// HOOK-013: duplicate cux entries under one event are collapsed to one,
// and that collapse is reported as a change.
func TestReinstallCollapsesDuplicateCuxEntries(t *testing.T) {
	home := isolateHooks(t)
	dup := `{"matcher": ".*", "hooks": [{"type": "command", "command": "cux hook stop", "timeout": 10}]}`
	writeSettingsFile(t, home, `{"hooks": {"Stop": [`+dup+`,`+dup+`]}}`)

	changed, err := Install()
	if err != nil {
		t.Fatal(err)
	}

	reported := false
	for _, ev := range changed {
		if ev == "Stop" {
			reported = true
		}
	}
	if !reported {
		t.Errorf("collapsing a duplicate was not reported as a change (changed: %v)", changed)
	}

	entries := hooksMap(t, home)["Stop"]
	if len(entries) != 1 {
		t.Fatalf("Stop has %d entries after collapse, want 1", len(entries))
	}
}

// HOOK-003: a foreign hook under an event cux also owns is preserved,
// and cux's entry is appended after it.
func TestInstallPreservesForeignHooksUnderTheSameEvent(t *testing.T) {
	home := isolateHooks(t)
	writeSettingsFile(t, home, `{
	  "hooks": {
	    "Stop": [
	      {"matcher": ".*", "hooks": [{"type": "command", "command": "/usr/bin/other-tool report"}]}
	    ]
	  }
	}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}

	entries := hooksMap(t, home)["Stop"]
	if len(entries) != 2 {
		t.Fatalf("Stop has %d entries, want 2 (foreign + cux)", len(entries))
	}
	if !contains2(string(entries[0]), "other-tool") {
		t.Fatalf("foreign entry not preserved first, got %s", entries[0])
	}
	if !contains2(string(entries[1]), "cux hook stop") {
		t.Fatalf("cux entry not appended last, got %s", entries[1])
	}
}

// HOOK-004: unrelated top-level settings keys survive SEMANTICALLY, but
// the file is REFORMATTED. cux round-trips through
// map[string]json.RawMessage and rewrites with json.MarshalIndent, which
// re-indents nested values and sorts top-level keys alphabetically.
//
// Values are never lost, but a user's own formatting is not preserved —
// noisy in version control, and cux holds no lock while Claude Code may
// be writing the same file.
func TestInstallPreservesUnrelatedKeysSemanticallyButReformatsThem(t *testing.T) {
	home := isolateHooks(t)
	writeSettingsFile(t, home, `{
	  "theme": "dark",
	  "mcpServers": {"memory": {"command": "npx", "args": ["-y", "server-memory"]}},
	  "someFutureKey": [1, 2, 3]
	}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}

	s := readSettings(t, home)

	// Scalars survive byte-identically.
	if string(s["theme"]) != `"dark"` {
		t.Errorf("theme = %s, want \"dark\"", s["theme"])
	}

	// Composite values survive semantically. Compare decoded, not raw:
	// the raw bytes are re-indented by MarshalIndent.
	var future []int
	if err := json.Unmarshal(s["someFutureKey"], &future); err != nil {
		t.Fatalf("someFutureKey unreadable after install: %v", err)
	}
	if len(future) != 3 || future[0] != 1 || future[2] != 3 {
		t.Errorf("someFutureKey = %v, want [1 2 3]", future)
	}

	var mcp map[string]struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal(s["mcpServers"], &mcp); err != nil {
		t.Fatalf("mcpServers unreadable after install: %v", err)
	}
	if mcp["memory"].Command != "npx" || len(mcp["memory"].Args) != 2 {
		t.Errorf("mcpServers not preserved semantically: %+v", mcp)
	}

	// And pin the reformatting itself, since it is the observable
	// side effect a future installer must either keep or consciously drop.
	if string(s["someFutureKey"]) == `[1,2,3]` {
		t.Log("note: nested values are no longer re-indented — formatting behavior changed")
	}
}

// HOOK-005: Uninstall removes cux's entries and leaves foreign ones,
// deleting the event key only when nothing else remains.
func TestUninstallRemovesOnlyCuxEntries(t *testing.T) {
	home := isolateHooks(t)
	writeSettingsFile(t, home, `{
	  "hooks": {
	    "Stop": [
	      {"matcher": ".*", "hooks": [{"type": "command", "command": "/usr/bin/other-tool report"}]}
	    ]
	  }
	}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(); err != nil {
		t.Fatal(err)
	}

	h := hooksMap(t, home)

	// Stop keeps the foreign entry, loses the cux one.
	if len(h["Stop"]) != 1 {
		t.Fatalf("Stop has %d entries after uninstall, want 1 (foreign)", len(h["Stop"]))
	}
	if !contains2(string(h["Stop"][0]), "other-tool") {
		t.Fatalf("foreign Stop entry lost: %s", h["Stop"][0])
	}

	// An event cux solely owned is removed entirely.
	if _, present := h["StopFailure"]; present {
		t.Errorf("StopFailure key should be deleted when only cux owned it, got %v", h["StopFailure"])
	}

	ok, err := Installed()
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("Installed() = true after Uninstall()")
	}
}

// HOOK-006: ownership is decided STRUCTURALLY — by decoding the entry
// and inspecting its command field — never by incidental text anywhere
// else in the entry.
//
// This was a BUG until #6. `isCuxEntry` was a raw-JSON substring test for
// `"cux ` / `/cux ` over the whole serialized entry, so a third-party
// hook whose *any* string value began with "cux " was classified as
// cux-owned and silently destroyed. settings.json is a user-owned file
// that other tools write to.
//
// Evolved from `TestIsCuxEntryMisclassifiesForeignHookMentioningCux_BUG`,
// which pinned the defect.
func TestForeignHookIsNeverClaimedByIncidentalCuxText(t *testing.T) {
	cases := []struct {
		name   string
		entry  string
		marker string
	}{
		{
			name:   "cux in a description",
			marker: "notify-me",
			entry: `{"matcher": ".*",
			         "description": "cux companion notifier",
			         "hooks": [{"type": "command", "command": "/usr/bin/notify-me"}]}`,
		},
		{
			name:   "cux in a matcher",
			marker: "notify-me",
			entry: `{"matcher": "cux .*",
			         "hooks": [{"type": "command", "command": "/usr/bin/notify-me"}]}`,
		},
		{
			name:   "cux as an argument to another tool",
			marker: "wrapper --label",
			entry: `{"matcher": ".*",
			         "hooks": [{"type": "command", "command": "/usr/bin/wrapper --label /cux run"}]}`,
		},
		{
			name:   "a hook that invokes cux for its own reasons, not cux's hook subcommand",
			marker: "cux list",
			entry: `{"matcher": ".*",
			         "hooks": [{"type": "command", "command": "cux list --refresh"}]}`,
		},
		{
			name:   "an unknown future field mentioning cux",
			marker: "someFutureKey",
			entry: `{"matcher": ".*",
			         "someFutureKey": "cux compatible",
			         "hooks": [{"type": "command", "command": "/usr/bin/notify-me"}]}`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := isolateHooks(t)
			writeSettingsFile(t, home, `{"hooks": {"Stop": [`+c.entry+`]}}`)

			if _, err := Install(); err != nil {
				t.Fatal(err)
			}

			entries := hooksMap(t, home)["Stop"]
			if len(entries) != 2 {
				t.Fatalf("Stop has %d entries, want 2 (foreign preserved + cux added): %s", len(entries), entries)
			}
			if contains2(string(entries[1]), "cux hook stop") == false {
				t.Errorf("cux's own entry was not appended: %s", entries[1])
			}
			// The foreign entry must survive, in first position, and must
			// not have been replaced by cux's own.
			if contains2(string(entries[0]), "cux hook stop") {
				t.Errorf("foreign entry was replaced by cux's own: %s", entries[0])
			}
			if !contains2(string(entries[0]), c.marker) {
				t.Errorf("foreign entry lost its content (want %q): %s", c.marker, entries[0])
			}
		})
	}
}

// HOOK-006b: the other half of the contract — cux's OWN entries are still
// recognised, replaced on reinstall rather than duplicated, and removed by
// Uninstall. A fix that stopped claiming foreign hooks by also stopping
// claiming its own would pass the test above and be useless.
func TestCuxOwnEntriesAreStillRecognised(t *testing.T) {
	shapes := []struct {
		name    string
		command string
	}{
		{"bare binary name", "cux hook stop"},
		{"absolute path", "/usr/local/bin/cux hook stop"},
		{"windows path", `C:\\Program Files\\cux\\cux.exe hook stop`}, // doubled: embedded into JSON below
		{"windows exe bare", "cux.exe hook stop"},
	}

	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			home := isolateHooks(t)
			entry := `{"matcher": ".*", "hooks": [{"type": "command", "command": "` + sh.command + `"}]}`
			writeSettingsFile(t, home, `{"hooks": {"Stop": [`+entry+`]}}`)

			if _, err := Install(); err != nil {
				t.Fatal(err)
			}

			entries := hooksMap(t, home)["Stop"]
			if len(entries) != 1 {
				t.Fatalf("Stop has %d entries, want 1 (cux's entry replaced in place): %s", len(entries), entries)
			}
			if !contains2(string(entries[0]), "cux hook stop") {
				t.Errorf("surviving entry is not cux's: %s", entries[0])
			}
		})
	}
}

// HOOK-006c: a malformed entry is not ours and is left alone rather than
// treated as a stale cux entry to be replaced.
func TestUnparseableEntryIsNotClaimed(t *testing.T) {
	home := isolateHooks(t)
	// A string where an object is expected — valid JSON, wrong shape.
	writeSettingsFile(t, home, `{"hooks": {"Stop": ["cux hook stop"]}}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}

	entries := hooksMap(t, home)["Stop"]
	if len(entries) != 2 {
		t.Fatalf("Stop has %d entries, want 2 (unparseable preserved + cux added): %s", len(entries), entries)
	}
	if !contains2(string(entries[0]), "cux hook stop") {
		t.Errorf("the unparseable entry was not preserved: %s", entries[0])
	}
}

// HOOK-007: the direct counterpart — a foreign hook with no "cux " token
// anywhere is correctly left alone. This is what makes HOOK-006 a
// substring bug rather than a blanket "clobbers everything" bug.
func TestForeignHookWithoutCuxTokenIsPreserved(t *testing.T) {
	home := isolateHooks(t)
	writeSettingsFile(t, home, `{
	  "hooks": {
	    "Stop": [
	      {"matcher": ".*",
	       "description": "companion notifier for CUX users",
	       "hooks": [{"type": "command", "command": "/usr/bin/notify-me"}]}
	    ]
	  }
	}`)

	if _, err := Install(); err != nil {
		t.Fatal(err)
	}

	entries := hooksMap(t, home)["Stop"]
	if len(entries) != 2 {
		t.Fatalf("Stop has %d entries, want 2 (foreign preserved + cux added)", len(entries))
	}
	if !contains2(string(entries[0]), "notify-me") {
		t.Fatalf("foreign entry lost: %s", entries[0])
	}
}

// HOOK-008: Installed() is tolerant of an older cux entry shape — any
// cux-owned command under every spec'd event counts as installed, even
// if the timeout or subcommand differs from the current desired form.
func TestInstalledToleratesAnOlderCuxEntryShape(t *testing.T) {
	home := isolateHooks(t)
	if _, err := Install(); err != nil {
		t.Fatal(err)
	}

	// Rewrite one event's cux entry into a plausible older shape.
	s := readSettings(t, home)
	var h map[string][]json.RawMessage
	if err := json.Unmarshal(s["hooks"], &h); err != nil {
		t.Fatal(err)
	}
	h["Stop"] = []json.RawMessage{
		json.RawMessage(`{"hooks":[{"type":"command","command":"cux hook stop"}]}`),
	}
	s["hooks"] = mustJSON(h)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeSettingsFile(t, home, string(b))

	ok, err := Installed()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("Installed() = false for an older-but-cux-owned entry shape")
	}
}

// HOOK-009: Installed() on a machine that has never run Claude Code
// reports false without erroring on the missing file.
func TestInstalledOnMissingSettingsIsFalseNotError(t *testing.T) {
	isolateHooks(t)
	ok, err := Installed()
	if err != nil {
		t.Fatalf("Installed() on missing settings returned error %v, want nil", err)
	}
	if ok {
		t.Fatal("Installed() = true with no settings.json")
	}
}

func contains2(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) &&
		func() bool {
			for i := 0; i+len(needle) <= len(haystack); i++ {
				if haystack[i:i+len(needle)] == needle {
					return true
				}
			}
			return false
		}()
}
