package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/yatishgoel/cux/internal/codexstore"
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
	// Only the fact itself may produce the strong word.
	owned := codexstore.Custody{Captured: true, IdentityVerified: true, RefreshOwned: true}
	if got := custodyCell(owned); got != "owned" {
		t.Errorf("established ownership reads %q", got)
	}
}
