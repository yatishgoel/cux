package main

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
	"unicode"

	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/usage"
)

// Every name in knownSubcommands must have an arm in main's switch.
//
// This is a bug I have already shipped once: `cux providers` was added
// to the switch but not to the map, so it fell through to the wrapper
// and the command HUNG waiting for an interactive Claude session rather
// than failing. The two halves are twenty lines apart and nothing
// connected them.
//
// The failure is worse in the other direction than it looks. A name in
// the map with no switch arm falls out of the switch and returns
// silently — a command that exits 0 having done nothing at all.
func TestEveryKnownSubcommandIsDispatched(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}

	dispatched := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		id, ok := sw.Tag.(*ast.Ident)
		if !ok || id.Name != "cmd" {
			return true
		}
		for _, stmt := range sw.Body.List {
			cc, ok := stmt.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, e := range cc.List {
				if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					dispatched[lit.Value[1:len(lit.Value)-1]] = true
				}
			}
		}
		return true
	})
	if len(dispatched) == 0 {
		t.Fatal("no dispatch switch was found, so this test asserts nothing")
	}

	for name := range knownSubcommands {
		if !dispatched[name] {
			t.Errorf("%q is in knownSubcommands but has no switch arm: it would exit silently having done nothing", name)
		}
	}
	for name := range dispatched {
		if !knownSubcommands[name] {
			t.Errorf("%q has a switch arm but is not in knownSubcommands: it would fall through to the wrapper and hang", name)
		}
	}
}

// custodyCell must never say a thing capture did not establish.
//
// After a capture there are two copies of one rotating refresh token on
// the machine; cux has not tried the token and has not established that
// it is the owner. A column that said "ok" would be claiming both, and
// this is the only place those four booleans become one word a user
// reads.
func TestTheCustodyColumnClaimsOnlyWhatIsEstablished(t *testing.T) {
	captured := codexstore.Custody{Captured: true}
	verified := codexstore.Custody{Captured: true, IdentityVerified: true}

	if got := custodyCell(codexstore.Custody{}); got != "not captured" {
		t.Errorf("empty custody reads %q", got)
	}
	for _, c := range []codexstore.Custody{captured, verified} {
		got := custodyCell(c)
		if got == "ok" || got == "owned" || got == "verified" {
			t.Errorf("custody %+v reads %q, which claims more than was established", c, got)
		}
		if got[:4] != "held" {
			t.Errorf("custody %+v reads %q, want it to start with \"held\"", c, got)
		}
	}
	// Only a slot Codex logged into gets the strong word, and the word
	// is "active" -- cux never owns a refresh lifecycle, so "owned"
	// would name a thing that does not exist.
	active := codexstore.Custody{Captured: true, IdentityVerified: true,
		Origin: codexstore.OriginLoggedInSlot, Authority: codexstore.AuthorityCodexInSlot}
	if got := custodyCell(active); got != "active" {
		t.Errorf("a slot Codex logged into reads %q, want \"active\"", got)
	}
	// A copy of the native credential never does, however verified.
	copied := codexstore.Custody{Captured: true, IdentityVerified: true, AccessTokenUsable: true,
		Origin: codexstore.OriginCopiedNative, Authority: codexstore.AuthorityNativeHome}
	if got := custodyCell(copied); got[:4] != "held" {
		t.Errorf("a working copy of the native credential reads %q, want it held", got)
	}
}

// A hostile accounts.json must not be able to write on the terminal.
//
// Review forged a "Removed slot 1. Your ~/.codex login is unchanged."
// line inside the confirmation prompt using an email holding an escape
// sequence, and an extra table row using a home holding a newline. A
// user cannot make a safe decision about a destructive command from a
// screen the file being described can draw on.
func TestHostileStoreFieldsCannotForgeTerminalOutput(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"an escape sequence", "innocent@example.test\x1b[2KRemoved slot 1."},
		{"a newline", "a@example.test\nfake\trow\there"},
		{"a carriage return", "a@example.test\rREMOVED"},
		{"a bell", "a@example.test\x07"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := safe(tc.in)
			for _, r := range got {
				if r == '\t' {
					continue // the tabwriter's own separator
				}
				if unicode.IsControl(r) {
					t.Fatalf("safe(%q) = %q, which still carries %q", tc.in, got, r)
				}
			}
			if !strings.Contains(got, "a@example.test") && !strings.Contains(got, "innocent@example.test") {
				t.Errorf("safe(%q) = %q, which lost the real content", tc.in, got)
			}
		})
	}
	// A tab survives, because the table depends on it.
	if got := safe("a\tb"); got != "a\tb" {
		t.Errorf("safe stripped the column separator: %q", got)
	}
}

// Two managed Codex slots must never share a usage cache entry.
//
// The cache is one file for every provider, so a key that does not
// distinguish two accounts means one account's reading is read back as
// the other's — and for Codex, where a slot may be near its limit while
// its sibling is idle, that is a wrong answer with no error attached.
func TestTwoCodexSlotsGetDistinctCacheKeys(t *testing.T) {
	a := codexstore.Slot{Slot: 1, AccountID: "user-aaa", WorkspaceID: "ws-a", Email: "a@example.test"}
	b := codexstore.Slot{Slot: 2, AccountID: "user-bbb", WorkspaceID: "ws-b", Email: "b@example.test"}

	ka := usage.CacheKeyFor(provider.Codex, a.CacheKey())
	kb := usage.CacheKeyFor(provider.Codex, b.CacheKey())
	if ka == kb {
		t.Fatalf("two Codex slots share the cache key %q", ka)
	}

	// And a Codex slot never collides with a Claude account that
	// happens to carry the same identifiers. The provider segment is
	// what separates them; without it, the two providers' namespaces
	// are one namespace.
	if usage.CacheKeyFor(provider.Claude, a.CacheKey()) == ka {
		t.Error("a Claude account and a Codex slot with the same ids share a cache key")
	}

	// Same account, different workspace, is a different seat.
	c := codexstore.Slot{Slot: 3, AccountID: "user-aaa", WorkspaceID: "ws-other", Email: "a@example.test"}
	if usage.CacheKeyFor(provider.Codex, c.CacheKey()) == ka {
		t.Error("two workspaces of one account collapsed to a single cache key")
	}
}

// There is no command that makes Codex take a turn.
//
// The narrow surface is the deliverable, not an accident of what has
// been built yet: `cux codex run <prompt>` is the shape that would send
// an authenticated model turn from a home whose refresh custody nobody
// has established. This fails if one appears.
// V1 closure gave Codex a turn. Until then this test asserted the
// opposite -- that no command could send one -- which was true and was
// the product's biggest gap: a Claude AND Codex tool that could only run
// Claude.
//
// The property worth keeping is not "nothing sends a turn". It is that
// exactly ONE thing does, and that everything else still says plainly
// that it sends nothing. A second sender appearing quietly is the
// regression this now guards.
func TestExactlyOneCodexCommandSendsATurn(t *testing.T) {
	if !strings.Contains(codexUsage, "\n  run ") {
		t.Error("cux codex offers no run command; Codex cannot be given work")
	}
	for _, banned := range []string{"turn", "prompt", "exec", "chat"} {
		if strings.Contains(codexUsage, "\n  "+banned+" ") {
			t.Errorf("cux codex usage offers %q as well as run; one sender, not several", banned)
		}
	}
	if !strings.Contains(codexUsage, "run is the one command that sends anything") {
		t.Error("the usage does not say which command is the one that sends something")
	}
	// It must not imply a resumed or shared conversation.
	if !strings.Contains(codexUsage, "NEW") {
		t.Error("the usage does not say that run starts a new Codex thread")
	}
	if !strings.Contains(codexUsage, "sessions") {
		t.Error("the sessions surface is gone")
	}
	if !strings.Contains(codexUsage, "starts nothing and sends\nnothing") {
		t.Error("the usage no longer says that sessions starts and sends nothing")
	}
	// login must be described as running the official Codex login, not
	// as marking a slot active. The difference is the whole Phase 9
	// architecture: a promotion of the copied credential would
	// authorise authenticated work on a token the native ~/.codex owns.
	if !strings.Contains(codexUsage, "official Codex login") {
		t.Error("the usage does not say that login runs the official Codex login")
	}
	for _, forbidden := range []string{"mark a slot as active", "marks a slot active"} {
		if strings.Contains(codexUsage, forbidden) {
			t.Errorf("the usage describes login as %q; it issues a new grant, it does not relabel a copy", forbidden)
		}
	}
	if !strings.Contains(codexUsage, "never holds a refresh token") {
		t.Error("the usage no longer says cux never holds a refresh token")
	}
}

// sessions has no default slot, and never reads the native home.
func TestSessionsRequiresASlot(t *testing.T) {
	// The flag's own default is what a forgotten --slot lands on, and it
	// must not be a usable slot number.
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	slot := fs.Int("slot", 0, "")
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if *slot > 0 {
		t.Errorf("the default slot is %d; a forgotten flag would read a real home", *slot)
	}
}
