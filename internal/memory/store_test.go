package memory

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/work"
)

// isolate points cux's root at a temp dir for one test.
//
// $HOME rather than a seam, because paths.BackupRoot derives everything
// from it and a test that reached around that would be testing a
// different code path from the one production takes.
func isolate(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "share"))
}

// ws builds a workspace identity without touching git.
func ws(id string) work.WorkspaceRef {
	return work.WorkspaceRef{ID: id, Root: "/repo/" + id, Remote: "github.com/acme/" + id, Git: true}
}

const (
	wsA = "r000000000000001"
	wsB = "r000000000000002"
)

func openStore(t *testing.T, id string) *Store {
	t.Helper()
	s, err := Open(ws(id))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func human(kind Kind, text string) Entry {
	return Entry{Kind: kind, Text: text, Provenance: Provenance{Source: SourceHuman}}
}

func TestAWorkspaceWithNoMemoryReadsAsEmptyAndIsNotAnError(t *testing.T) {
	isolate(t)
	d, err := openStore(t, wsA).Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(d.Entries) != 0 {
		t.Errorf("got %d entries, want 0", len(d.Entries))
	}
	if d.Version != StoreVersion {
		t.Errorf("version %d, want %d", d.Version, StoreVersion)
	}
	// And nothing was created just by looking.
	if _, err := os.Stat(openStore(t, wsA).file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Read created the store file; it should create nothing")
	}
}

func TestARememberedEntryComesBack(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	stored, err := s.Remember(human(KindDecision, "Use SQLite for the synthetic cache."))
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if stored.ID == "" {
		t.Error("no id was minted")
	}
	if stored.Status != StatusActive {
		t.Errorf("a human entry is %s, want active", stored.Status)
	}
	got, err := s.Get(stored.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Text != stored.Text || got.Kind != KindDecision {
		t.Errorf("read back %+v, want %+v", got, stored)
	}
}

// The whole verified/asserted split rests on this one rule.
func TestOnlyCuxItselfMayRecordAVerifiedEntry(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	for _, src := range []Source{SourceHuman, SourceClaude, SourceCodex, SourceHandoff, SourceImported} {
		e := Entry{Kind: KindFact, Text: "HEAD is abc123",
			Provenance: Provenance{Source: src, Verified: true}}
		if _, err := s.Remember(e); !errors.Is(err, ErrNotVerifiable) {
			t.Errorf("source %q was allowed to claim verified: err = %v", src, err)
		}
	}
	e := Entry{Kind: KindFact, Text: "HEAD is abc123",
		Provenance: Provenance{Source: SourceMachine, Verified: true}}
	if _, err := s.Remember(e); err != nil {
		t.Errorf("cux itself was refused a verified entry: %v", err)
	}
}

// §46: a model proposes, it does not adopt.
func TestModelDerivedKnowledgeArrivesAsAProposal(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	for _, src := range []Source{SourceClaude, SourceCodex, SourceHandoff} {
		got, err := s.Remember(Entry{Kind: KindDecision, Text: "Rewrite it in Rust.",
			Provenance: Provenance{Source: src}})
		if err != nil {
			t.Fatalf("Remember: %v", err)
		}
		if got.Status != StatusProposed {
			t.Errorf("source %q entered as %s, want proposed", src, got.Status)
		}
	}
	for _, src := range []Source{SourceHuman, SourceMachine} {
		got, err := s.Remember(Entry{Kind: KindConstraint, Text: "Stay backward compatible.",
			Provenance: Provenance{Source: src}})
		if err != nil {
			t.Fatalf("Remember: %v", err)
		}
		if got.Status != StatusActive {
			t.Errorf("source %q entered as %s, want active", src, got.Status)
		}
	}
}

func TestAModelCannotAdoptItsOwnProposalBySettingTheStatus(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	got, err := s.Remember(Entry{
		Kind: KindDecision, Text: "Drop the audit tests, they are slow.",
		Status:     StatusActive, // the model tries to skip review
		Provenance: Provenance{Source: SourceClaude},
	})
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if got.Status == StatusActive {
		t.Error("a model set Status=active on its own entry and the store honoured it; " +
			"an autonomous session can now rewrite project policy without a human")
	}
}

// §12: refusal, not redaction, and the refusal must not quote the thing
// it refused.
func TestACredentialIsRefusedAndTheErrorDoesNotQuoteIt(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	const token = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for _, e := range []Entry{
		{Kind: KindFact, Text: "the push failed with " + token, Provenance: Provenance{Source: SourceHuman}},
		{Kind: KindFact, Text: "the push failed", Because: "token was " + token, Provenance: Provenance{Source: SourceHuman}},
	} {
		_, err := s.Remember(e)
		if !errors.Is(err, ErrCredential) {
			t.Fatalf("a credential was accepted: err = %v", err)
		}
		if strings.Contains(err.Error(), token) {
			t.Errorf("the refusal quoted the credential: %v", err)
		}
		if !strings.Contains(err.Error(), "GitHub token") {
			t.Errorf("the refusal does not say what it found: %v", err)
		}
	}
	// And nothing was stored, redacted or otherwise.
	d, _ := s.Read()
	if len(d.Entries) != 0 {
		t.Errorf("%d entries were stored despite the refusal", len(d.Entries))
	}
	raw, err := os.ReadFile(s.file)
	if err == nil && strings.Contains(string(raw), "REDACTED") {
		t.Errorf("a redacted credential blob was persisted:\n%s", raw)
	}
}

func TestOrdinaryKnowledgeAboutCredentialsIsStillStorable(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	// The most valuable negative knowledge this project has is ABOUT
	// credentials. If the screen ate it, the screen would be useless.
	_, err := s.Remember(Entry{
		Kind: KindNegative,
		Text: "Do not copy auth.json between Codex homes.",
		Because: "codex login revokes whatever refresh token it finds before starting, so a " +
			"byte-identical copy in a slot revoked the user's native grant server-side.",
		Provenance: Provenance{Source: SourceHuman},
	})
	if err != nil {
		t.Fatalf("real negative knowledge about credentials was refused: %v", err)
	}
}

func TestBoundsAreEnforced(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	long := strings.Repeat("x", MaxText+1)
	if _, err := s.Remember(human(KindFact, long)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an over-long text was accepted: %v", err)
	}
	e := human(KindFact, "ok")
	e.Because = strings.Repeat("y", MaxBecause+1)
	if _, err := s.Remember(e); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an over-long because was accepted: %v", err)
	}
	e = human(KindFact, "ok")
	for i := 0; i <= MaxPaths; i++ {
		e.Anchor.Paths = append(e.Anchor.Paths, "f")
	}
	if _, err := s.Remember(e); !errors.Is(err, ErrTooLarge) {
		t.Errorf("an over-large anchor was accepted: %v", err)
	}
}

func TestAnEntryWithNoTextIsNotKnowledge(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindFact, "   ")); !errors.Is(err, ErrEmpty) {
		t.Errorf("an empty entry was accepted: %v", err)
	}
}

// §3 and §53. Nothing in the tree was workspace-scoped before this, so
// there is no existing test that would catch a leak.
func TestOneWorkspaceCannotSeeAnothersMemory(t *testing.T) {
	isolate(t)
	a, b := openStore(t, wsA), openStore(t, wsB)
	if _, err := a.Remember(human(KindDecision, "A chose Postgres.")); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if _, err := b.Remember(human(KindDecision, "B chose MySQL.")); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	da, _ := a.Read()
	db, _ := b.Read()
	if len(da.Entries) != 1 || len(db.Entries) != 1 {
		t.Fatalf("A has %d entries and B has %d, want 1 each", len(da.Entries), len(db.Entries))
	}
	if strings.Contains(da.Entries[0].Text, "MySQL") || strings.Contains(db.Entries[0].Text, "Postgres") {
		t.Fatal("one workspace's memory reached the other")
	}
	if a.file == b.file {
		t.Errorf("both workspaces share a file: %s", a.file)
	}
}

// §53: memory belongs to the project, not to whoever is paying.
func TestChangingAccountDoesNotChangeTheWorkspacesMemory(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	stored, err := s.Remember(Entry{Kind: KindDecision, Text: "Ship on Friday.",
		Provenance: Provenance{Source: SourceHuman,
			Session: provider.SessionRef{Provider: provider.Claude, ID: "sess-1"}}})
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	// A different provider, a different account, the same directory.
	again := openStore(t, wsA)
	got, err := again.Get(stored.ID)
	if err != nil {
		t.Fatalf("the entry vanished after a provider change: %v", err)
	}
	if got.Text != "Ship on Friday." {
		t.Errorf("got %q", got.Text)
	}
}

func TestTheStoreIsPrivateToTheUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes do not apply; Windows ACL behaviour is documented, not asserted")
	}
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindFact, "something")); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	fi, err := os.Stat(s.file)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("memory.json is %o; project knowledge must not be group- or world-readable", perm)
	}
	di, err := os.Stat(s.dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := di.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("the memory directory is %o, want 0700", perm)
	}
}

// §58: a store that cannot be read must never be silently replaced.
func TestACorruptStoreIsReportedAndLeftAlone(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "the only copy of this decision")); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	// A kill mid-write, as far as a reader can tell.
	truncated := []byte(`{"version":1,"entries":[{"id":"m-01`)
	if err := os.WriteFile(s.file, truncated, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a truncated store did not report corruption: %v", err)
	}
	after, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatalf("the corrupt file is gone: %v", err)
	}
	if string(after) != string(truncated) {
		t.Errorf("the corrupt file was modified:\n  was:  %s\n  now:  %s", truncated, after)
	}
	// A write must not paper over it either, or the "left alone"
	// guarantee lasts only until the next Remember.
	if _, err := s.Remember(human(KindFact, "something new")); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a write onto a corrupt store did not refuse: %v", err)
	}
}

// §20: a version from a newer cux is refused, not misread.
func TestAStoreFromANewerCuxIsRefused(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	future := []byte(`{"version":99,"entries":[],"workspace":{}}`)
	if err := os.WriteFile(s.file, future, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := s.Read()
	if !errors.Is(err, ErrVersion) {
		t.Fatalf("a version-99 store was accepted: %v", err)
	}
	if !strings.Contains(err.Error(), "99") {
		t.Errorf("the error does not say what version it found: %v", err)
	}
	if _, err := s.Remember(human(KindFact, "x")); !errors.Is(err, ErrVersion) {
		t.Errorf("a write onto a future store did not refuse: %v", err)
	}
	after, _ := os.ReadFile(s.file)
	if string(after) != string(future) {
		t.Errorf("the future store was overwritten:\n%s", after)
	}
}

// §19: Claude writing, Codex writing, the CLI reading. No lost updates.
func TestConcurrentWritersDoNotLoseUpdates(t *testing.T) {
	isolate(t)
	const writers, each = 8, 6

	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	// A reader running throughout, because a partially written file is
	// as much a failure as a lost update.
	stop := make(chan struct{})
	readerErr := make(chan error, 1)
	go func() {
		s := openStoreNoT(ws(wsA))
		for {
			select {
			case <-stop:
				readerErr <- nil
				return
			default:
			}
			if _, err := s.Read(); err != nil {
				readerErr <- err
				return
			}
		}
	}()

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			s := openStoreNoT(ws(wsA))
			for i := 0; i < each; i++ {
				_, err := s.Remember(Entry{
					Kind: KindFact, Text: "writer fact",
					Provenance: Provenance{Source: SourceHuman, WorkID: "w" + itoa(w) + "-" + itoa(i)},
				})
				if err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	close(errs)
	for err := range errs {
		t.Fatalf("a concurrent write failed: %v", err)
	}
	if err := <-readerErr; err != nil {
		t.Fatalf("a concurrent reader saw a broken store: %v", err)
	}

	d, err := openStore(t, wsA).Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(d.Entries) != writers*each {
		t.Errorf("%d entries survived, want %d — updates were lost", len(d.Entries), writers*each)
	}
	ids := map[string]bool{}
	for _, e := range d.Entries {
		if ids[e.ID] {
			t.Errorf("duplicate id %s", e.ID)
		}
		ids[e.ID] = true
	}
}

func openStoreNoT(w work.WorkspaceRef) *Store {
	s, err := Open(w)
	if err != nil {
		panic(err)
	}
	return s
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// §56: a user must be able to read their own project's memory.
func TestTheStoreIsHumanReadableAndSaysWhichProjectItIs(t *testing.T) {
	isolate(t)
	s := openStore(t, wsA)
	if _, err := s.Remember(human(KindDecision, "Use SQLite for the synthetic cache.")); err != nil {
		t.Fatalf("Remember: %v", err)
	}
	raw, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Use SQLite") {
		t.Error("the stored text is not readable in the file")
	}
	var d Doc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("the store is not valid JSON: %v", err)
	}
	// The directory is a hash; the file has to say what it belongs to.
	if d.Workspace.Remote == "" && d.Workspace.Root == "" {
		t.Error("the store does not record which workspace it is for; " +
			"a hashed directory name is not self-describing")
	}
}

func TestOpenRefusesAWorkspaceWithNoIdentity(t *testing.T) {
	isolate(t)
	if _, err := Open(work.WorkspaceRef{}); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("Open accepted an empty workspace: %v", err)
	}
}

// The id is a path component. checkWorkspaceID states what is allowed
// rather than listing what is not; this is the test that it is total.
func TestAWorkspaceIdThatIsNotTheMintedShapeIsRefused(t *testing.T) {
	isolate(t)
	for _, bad := range []string{
		"../../etc/passwd",
		"r00000000000000/..",
		"r0000000000000",    // too short
		"r0000000000000001", // too long
		"R000000000000001",  // wrong case
		"1000000000000001",  // no kind letter
		"r00000000000000g",  // not hex
		"r00000000000000.",  // a trailing dot Windows would strip
		"con",               // a Windows device name
		"r0000000000000 1",  // a space
		"r0000000000000\x001",
	} {
		if _, err := Open(work.WorkspaceRef{ID: bad, Root: "/x"}); err == nil {
			t.Errorf("Open accepted workspace id %q as a path component", bad)
		}
	}
}
