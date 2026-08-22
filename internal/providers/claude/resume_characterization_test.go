package claude

import (
	"testing"

	"github.com/yatishgoel/cux/internal/provider"
)

// Characterization tests for cross-function invariants in Claude's argv
// grammar.
//
// relaunch_test.go and session_test.go cover each helper in isolation.
// What is NOT covered there is how they agree (or fail to agree) with
// each other on the same input — which is exactly what a move behind a
// seam is most likely to break, because each half keeps passing.
//
// Moved here from internal/wrapper in #62, with the grammar they pin.

// ---------------------------------------------------------------------
// RESUME-001 — every resume flag form behaves identically
// ---------------------------------------------------------------------

// No cux behavior may depend on which syntactic form the user typed.
//
// This was a BUG until #9. `relaunchFlags` understood `--resume=<id>` but
// the presence and id helpers matched the exact tokens only, so
// `cux --resume=abc123` silently
// skipped the hard-limit preflight and lost the resumable-session
// fallback.
//
// Evolved from
// `TestResumeEqualsFormIsInvisibleToIsResumeArgvAndPreflight_BUG`.
func TestEveryResumeFlagFormIsTreatedIdentically(t *testing.T) {
	forms := []struct {
		name string
		argv []string
	}{
		{"long separated", []string{"--resume", "abc123"}},
		{"long inline", []string{"--resume=abc123"}},
		{"short separated", []string{"-r", "abc123"}},
		{"short inline", []string{"-r=abc123"}},
	}

	for _, f := range forms {
		t.Run(f.name, func(t *testing.T) {
			s := NewSessions()
			// NamesSession is what the hard-limit preflight consults, so
			// this covers shouldPreflightHardLimit's input too — the
			// supervisor no longer reads these tokens itself.
			if !s.NamesSession(f.argv) {
				t.Errorf("NamesSession(%v) = false", f.argv)
			}
			ref, usable := s.NamedSession(f.argv)
			if ref.ID != "abc123" {
				t.Errorf("NamedSession(%v) = %q, want abc123", f.argv, ref.ID)
			}
			// And usable, which is what makes the resume argv itself
			// evidence that a transcript exists when no turn completed.
			if !usable {
				t.Errorf("NamedSession(%v) reported an unusable id", f.argv)
			}
			if got := relaunchFlags(f.argv); len(got) != 0 {
				t.Errorf("relaunchFlags(%v) = %v, want empty", f.argv, got)
			}
		})
	}
}

// RESUME-002: a non-resume argv is not mistaken for one, in any helper.
func TestNonResumeArgvIsNotTreatedAsResume(t *testing.T) {
	notResume := [][]string{
		{"--model", "sonnet"},
		{"--resumed"},          // prefix of the flag, not the flag
		{"--resume-session"},   // ditto
		{"-rf"},                // not -r
		{"--verbose", "hello"}, // ordinary
		{},
	}

	s := NewSessions()
	for _, argv := range notResume {
		if s.NamesSession(argv) {
			t.Errorf("NamesSession(%v) = true", argv)
		}
		if ref, _ := s.NamedSession(argv); ref.ID != "" {
			t.Errorf("NamedSession(%v) = %q, want empty", argv, ref.ID)
		}
	}
}

// RESUME-003 is the auto_resume gate, which is cux policy rather than
// Claude grammar. It stays with resumableSession in internal/wrapper —
// see TestResumableSession's "auto_resume off never resumes" case.

// RESUME-004: a bare `--resume` with no id must not be re-emitted on
// relaunch — it would open Claude Code's interactive session picker with
// nobody there to answer.
//
// Note where the safety actually lives. NamedSession returns the next
// token as written even when it is a flag; the `-` prefix check is its
// SECOND return value, not a filter on the first. A caller that takes
// the ref and ignores usable inherits the hazard — which is why the two
// are one call rather than two helpers, one of them safe.
func TestBareResumeIsNeverReEmittedButTheGuardIsInTheCaller(t *testing.T) {
	argv := []string{"--resume", "--dangerously-skip-permissions"}

	// relaunchFlags strips the bare resume and keeps the user's flag.
	got := relaunchFlags(argv)
	for _, a := range got {
		if a == "--resume" || a == "-r" {
			t.Fatalf("relaunchFlags kept a bare resume: %v", got)
		}
	}
	if len(got) != 1 || got[0] != "--dangerously-skip-permissions" {
		t.Fatalf("relaunchFlags = %v, want the boolean flag preserved", got)
	}

	// The value is unguarded: the following FLAG comes back as if it
	// were a session id, and only the second return value says it is
	// not usable.
	ref, usable := NewSessions().NamedSession(argv)
	if usable {
		t.Fatalf("a flag was reported as a usable session id — " +
			"see docs/behavior-inventory.md (RESUME-004)")
	}
	if id := ref.ID; id != "--dangerously-skip-permissions" {
		t.Fatalf("NamedSession = %q; the unguarded behavior changed — "+
			"see docs/behavior-inventory.md (RESUME-004)", id)
	}

	// The composed behavior is safe because the supervisor's policy asks
	// for `usable`, not for the raw value — see
	// internal/wrapper.TestResumableSession, whose table states exactly
	// this argv's seam answers.
}

// RESUME-005: the leading-dash guard applies only to a SEPARATED value,
// which is ambiguous between "an id" and "the next flag". An inline value
// is unambiguous by construction, so `--resume=-weird-id` is an id.
func TestInlineValueIsNotSubjectToTheLeadingDashGuard(t *testing.T) {
	s := NewSessions()
	// Separated: "-x" is the next flag, not an id.
	if ref, usable := s.NamedSession([]string{"--resume", "-x"}); usable {
		t.Errorf("separated form accepted a flag as an id: %q", ref.ID)
	}
	// Inline: the user said explicitly that this is the value.
	if ref, usable := s.NamedSession([]string{"--resume=-x"}); !usable || ref.ID != "-x" {
		t.Errorf("inline form = (%q,%v), want (-x,true)", ref.ID, usable)
	}
}

// Claude's grammar produces exactly the seam answers the policy table is
// written against, for every shared case.
//
// This is one half of the resume split (#62). The other half —
// internal/wrapper.TestResumableSessionOverTheSharedCases — asserts what
// the policy does with those answers. Both read the same file, so a case
// added to it obliges both packages; neither can drift into asserting
// something the other never sees.
//
// It covers all four syntactic forms of the resume flag, which is what
// RESUME-001 is for: before #9, --resume=abc123 silently skipped the
// hard-limit preflight and lost the resumable-session fallback, and no
// cux behavior may depend on which form the user typed.
func TestClaudeGrammarProducesTheSharedSeamAnswers(t *testing.T) {
	s := NewSessions()
	for _, c := range loadResumeCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			if got := s.NamesSession(c.Argv); got != c.Seam.Names {
				t.Errorf("NamesSession(%v) = %v, want %v", c.Argv, got, c.Seam.Names)
			}
			ref, usable := s.NamedSession(c.Argv)
			if ref.ID != c.Seam.Named {
				t.Errorf("NamedSession(%v) = %q, want %q", c.Argv, ref.ID, c.Seam.Named)
			}
			if usable != c.Seam.Usable {
				t.Errorf("NamedSession(%v) usable = %v, want %v", c.Argv, usable, c.Seam.Usable)
			}
			if ref.ID != "" && ref.Provider != provider.Claude {
				t.Errorf("NamedSession(%v) provider = %q, want claude", c.Argv, ref.Provider)
			}
		})
	}
}
