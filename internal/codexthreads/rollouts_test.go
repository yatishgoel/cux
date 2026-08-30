package codexthreads

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeRollout(t *testing.T, home, day, name string, line any) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	var body []byte
	switch v := line.(type) {
	case string:
		body = []byte(v)
	default:
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		body = b
	}
	// A second line, so nothing can pass by reading the whole file.
	body = append(body, []byte("\n{\"type\":\"turn\",\"payload\":{}}\n")...)
	if err := os.WriteFile(p, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func meta(id, ts, cwd, originator string) map[string]any {
	return map[string]any{
		"timestamp": ts,
		"type":      "session_meta",
		"payload": map[string]any{
			"session_id": id, "id": id, "timestamp": ts,
			"cwd": cwd, "originator": originator, "cli_version": "0.146.0",
		},
	}
}

// Sessions are read off disk, newest first.
func TestRolloutsReadsSessionsFromDisk(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, "2026/01/02", "rollout-a.jsonl",
		meta("01a00000-0000-7000-8000-000000000001", "2026-01-02T10:00:00Z", "/w/one", "codex-tui"))
	writeRollout(t, home, "2026/03/04", "rollout-b.jsonl",
		meta("01a00000-0000-7000-8000-000000000002", "2026-03-04T10:00:00Z", "/w/two", "cux"))

	got, err := Rollouts(home)
	if err != nil {
		t.Fatalf("Rollouts: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("read %d sessions, want 2", len(got))
	}
	if got[0].ID != "01a00000-0000-7000-8000-000000000002" {
		t.Errorf("newest is %s; the list is not newest-first", got[0].ID)
	}
	if got[0].CWD != "/w/two" || got[0].Originator != "cux" || got[0].CLIVersion != "0.146.0" {
		t.Errorf("metadata was not carried: %+v", got[0])
	}
	if !got[0].Started.Equal(time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("start time = %v", got[0].Started)
	}
}

// A home with no sessions directory is empty, not an error.
//
// A freshly captured slot has never run Codex, and reporting a missing
// directory as a failure would make "no sessions yet" read as "cux
// could not look".
func TestAHomeWithNoSessionsIsEmptyNotAnError(t *testing.T) {
	got, err := Rollouts(t.TempDir())
	if err != nil {
		t.Fatalf("Rollouts on a fresh home: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("invented %d sessions", len(got))
	}
}

// The id comes from the metadata, never from the file name.
//
// The name carries a uuid too and they have agreed in every file
// examined -- but the metadata is the record and the name is a
// convenience. A renamed file must not become a different session.
func TestTheIdComesFromTheMetadataNotTheName(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, "2026/01/02", "rollout-2026-01-02T10-00-00-deadbeef-0000-7000-8000-000000000000.jsonl",
		meta("01a00000-0000-7000-8000-00000000000f", "2026-01-02T10:00:00Z", "/w", "codex-tui"))

	got, err := Rollouts(home)
	if err != nil {
		t.Fatalf("Rollouts: %v", err)
	}
	if len(got) != 1 || got[0].ID != "01a00000-0000-7000-8000-00000000000f" {
		t.Fatalf("id was taken from somewhere other than the metadata: %+v", got)
	}
}

// A rollout with no session id is dropped, not named after its file.
func TestARolloutWithNoSessionIdIsDropped(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, "2026/01/02", "rollout-x.jsonl",
		map[string]any{"type": "session_meta", "payload": map[string]any{"cwd": "/w"}})

	got, err := Rollouts(home)
	var partial *PartialError
	if !errors.As(err, &partial) {
		t.Fatalf("an unusable rollout was not reported: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("a rollout with no id became a session: %+v", got)
	}
}

// An unreadable file costs that file, and the answer says so.
//
// Returning nothing because one of four hundred rollouts is corrupt
// would make a partial answer impossible; returning a silent partial
// answer would have a caller report "eleven sessions" about a home with
// hundreds.
func TestAnUnreadableRolloutIsCountedNotFatal(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, "2026/01/02", "good.jsonl",
		meta("01a00000-0000-7000-8000-000000000001", "2026-01-02T10:00:00Z", "/w", "codex-tui"))
	writeRollout(t, home, "2026/01/02", "bad.jsonl", "{not json")

	got, err := Rollouts(home)
	if len(got) != 1 {
		t.Fatalf("read %d sessions, want the one good file", len(got))
	}
	var partial *PartialError
	if !errors.As(err, &partial) {
		t.Fatalf("a skipped file was not reported: %v", err)
	}
	if partial.Read != 1 || partial.Skipped != 1 {
		t.Errorf("partial answer = %+v", partial)
	}
	if !strings.Contains(partial.Error(), "1") {
		t.Errorf("the message does not say how many: %s", partial.Error())
	}
}

// A file whose first line is not session metadata is not a rollout.
//
// Reading further to look for metadata would mean reading turns, which
// is the content this command exists to avoid touching.
func TestAFileWhoseFirstLineIsNotMetadataIsNotARollout(t *testing.T) {
	home := t.TempDir()
	writeRollout(t, home, "2026/01/02", "x.jsonl",
		map[string]any{"type": "turn", "payload": map[string]any{"session_id": "01a00000-0000-7000-8000-000000000001"}})

	got, _ := Rollouts(home)
	if len(got) != 0 {
		t.Errorf("a turn line was read as session metadata: %+v", got)
	}
}
