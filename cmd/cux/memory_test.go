package main

import (
	"flag"
	"testing"

	"github.com/yatishgoel/cux/internal/memory"
)

// The bug this test exists for was found by running the command, not by
// reading it: fs.Parse stops at the first positional, so
//
//	cux remember "we chose SQLite" --because "one file"
//
// stored an entry whose TEXT was `we chose SQLite --because one file`.
// Silently mangled, not refused.
func TestFlagsAreParsedWhereverTheUserPutsThem(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"flags first", []string{"--kind", "fact", "--because", "the reason", "the statement"}},
		{"flags last", []string{"the statement", "--kind", "fact", "--because", "the reason"}},
		{"flags around", []string{"--kind", "fact", "the statement", "--because", "the reason"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("remember", flag.ContinueOnError)
			kind := fs.String("kind", "decision", "")
			because := fs.String("because", "", "")
			rest := parseInterspersed(fs, tc.args)

			if got := join(rest); got != "the statement" {
				t.Errorf("text = %q, want %q", got, "the statement")
			}
			if *kind != "fact" {
				t.Errorf("kind = %q, want fact", *kind)
			}
			if *because != "the reason" {
				t.Errorf("because = %q, want %q", *because, "the reason")
			}
		})
	}
}

func join(in []string) string {
	out := ""
	for i, s := range in {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

func TestMultiWordTextSurvivesParsing(t *testing.T) {
	fs := flag.NewFlagSet("remember", flag.ContinueOnError)
	_ = fs.String("kind", "decision", "")
	rest := parseInterspersed(fs, []string{"we", "chose", "Postgres", "over", "MySQL"})
	if got := join(rest); got != "we chose Postgres over MySQL" {
		t.Errorf("text = %q", got)
	}
}

func TestEveryKindAUserMightTypeIsAccepted(t *testing.T) {
	for in, want := range map[string]memory.Kind{
		"decision": memory.KindDecision, "d": memory.KindDecision,
		"constraint": memory.KindConstraint, "c": memory.KindConstraint,
		"fact": memory.KindFact, "f": memory.KindFact,
		"negative": memory.KindNegative, "n": memory.KindNegative,
		"failed": memory.KindNegative, "negative-knowledge": memory.KindNegative,
		"question": memory.KindOpenQuestion, "q": memory.KindOpenQuestion,
		"action": memory.KindNextAction, "next": memory.KindNextAction,
		"DECISION": memory.KindDecision, "  fact  ": memory.KindFact,
	} {
		got, err := parseKind(in)
		if err != nil {
			t.Errorf("parseKind(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseKind(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := parseKind("thought"); err == nil {
		t.Error("parseKind accepted a kind cux does not store")
	}
}

// Every kind the store knows must be typeable, or a user can create
// entries through one path that they cannot through the other.
func TestEveryStoredKindCanBeTyped(t *testing.T) {
	reachable := map[memory.Kind]bool{}
	for _, name := range []string{"decision", "constraint", "fact", "negative", "question", "action"} {
		k, err := parseKind(name)
		if err != nil {
			t.Fatalf("parseKind(%q): %v", name, err)
		}
		reachable[k] = true
	}
	for _, k := range memory.Kinds {
		if !reachable[k] {
			t.Errorf("kind %q exists in the store but no name a user could type produces it", k)
		}
	}
}

// A literal "--" ends flag parsing.
//
// Found by running `cux review verify <cand> --name gofmt -- gofmt -l .`:
// the -l was consumed by the verify command instead of reaching gofmt.
// In a command whose job is to run somebody else's command line, that
// is not a small bug.
func TestADoubleDashEndsFlagParsing(t *testing.T) {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	name := fs.String("name", "", "")
	rest := parseInterspersed(fs, []string{"cand-abc", "--name", "gofmt", "--", "gofmt", "-l", "."})

	if *name != "gofmt" {
		t.Errorf("name = %q", *name)
	}
	want := []string{"cand-abc", "gofmt", "-l", "."}
	if join(rest) != join(want) {
		t.Fatalf("positional = %v, want %v. The command being run lost its own flags.", rest, want)
	}
}

func TestFlagsAfterADoubleDashAreNotOurs(t *testing.T) {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	name := fs.String("name", "unset", "")
	// --name appears AFTER the separator, so it belongs to the child.
	rest := parseInterspersed(fs, []string{"cand-abc", "--", "some-tool", "--name", "theirs"})
	if *name != "unset" {
		t.Errorf("a flag after -- was taken by cux: name = %q", *name)
	}
	if join(rest) != join([]string{"cand-abc", "some-tool", "--name", "theirs"}) {
		t.Errorf("positional = %v", rest)
	}
}
