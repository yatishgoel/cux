package integrate

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// Verification: what cux RAN, and what happened.
//
// # The distinction this type exists to hold
//
// §10. An agent saying "tests passed" is ASSERTED. cux running
// `go test ./...` and observing exit code 0 is VERIFIED. They are not
// the same claim and they are never the same field.
//
// The 15A audit found the old shape had already lost that: task.Result
// carried a Verified boolean the caller set. A Verification cannot be
// hand-constructed with a passing result, because Run is the only thing
// that fills ExitCode and it gets it from a process.
//
// # Why no stdout
//
// §9. A verification record is evidence that something ran and how it
// ended, not a transcript. Storing megabytes of test output would put
// the same content in a durable store that every other part of cux
// refuses to keep -- and the useful part, for a human, is the command,
// the exit code, and the first failing line.

// Importance says what a failure means.
type Importance string

const (
	// Required: a failure blocks integration. No amount of review
	// approval erases it (§12).
	Required Importance = "required"

	// Optional: a failure is worth seeing and does not block.
	Optional Importance = "optional"

	// Informational: recorded, never judged.
	Informational Importance = "informational"
)

func (i Importance) Valid() bool {
	return i == Required || i == Optional || i == Informational
}

// Check is one thing to run.
//
// # Why the command is data
//
// §11: the architecture has to work for repositories that are not this
// one. A hardcoded `go test ./...` would make cux a Go-project tool,
// and the policy that picks checks is a different concern from the
// machinery that runs them and binds results to a SHA.
type Check struct {
	// Name is what a human sees. Stable, because results are compared
	// by it across candidates.
	Name string `json:"name"`

	// Argv is the command, already split. Not a shell string: passing
	// one to `sh -c` would make every check an injection point for
	// whatever ends up in a config file.
	Argv []string `json:"argv"`

	Importance Importance `json:"importance"`

	// Timeout bounds one run. Zero means DefaultTimeout.
	Timeout time.Duration `json:"timeout,omitempty"`
}

// DefaultTimeout bounds a check that does not set one.
const DefaultTimeout = 15 * time.Minute

// MaxOutputExcerpt is how much of a failing command's output is kept.
//
// Enough to see what broke, far too little to be a transcript. Taken
// from the END of the output, because a test runner's verdict is at the
// bottom and its progress chatter is at the top.
const MaxOutputExcerpt = 2000

// Verification is one run of one check against one commit.
type Verification struct {
	// CandidateID and Head bind this result to an exact commit.
	//
	// Both, deliberately. The id is what other records reference; the
	// head is what a human checks by eye, and it means a result whose
	// candidate was somehow re-pointed still says which commit it was
	// really about.
	CandidateID string `json:"candidateId"`
	Head        string `json:"head"`

	Name       string     `json:"name"`
	Argv       []string   `json:"argv"`
	Importance Importance `json:"importance"`

	// ExitCode is the process's own answer. Set only by Run.
	ExitCode int `json:"exitCode"`

	// Passed is ExitCode == 0, stored so a reader does not have to know
	// that convention.
	Passed bool `json:"passed"`

	// TimedOut says the check was killed rather than finishing.
	// Distinct from failing: a timeout says nothing about the code.
	TimedOut bool `json:"timedOut,omitempty"`

	// Excerpt is the tail of the output when the check failed. Empty on
	// success -- nobody needs the tail of a passing test run.
	Excerpt string `json:"excerpt,omitempty"`

	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`

	// Platform is where it ran, when that matters to the result.
	Platform string `json:"platform,omitempty"`
}

// Duration is how long the check took.
func (v Verification) Duration() time.Duration { return v.FinishedAt.Sub(v.StartedAt) }

// Describe renders one result for a human.
func (v Verification) Describe() string {
	mark := "✗"
	if v.Passed {
		mark = "✓"
	}
	s := fmt.Sprintf("%s %-24s %s", mark, v.Name, v.Duration().Round(time.Millisecond))
	if v.TimedOut {
		s += " (timed out)"
	}
	if v.Importance != Required {
		s += " (" + string(v.Importance) + ")"
	}
	return s
}

// ErrNoCommand means a check has nothing to run.
var ErrNoCommand = errors.New("integrate: a check with no command verifies nothing")

// Run executes one check in a directory and records what happened.
//
// # Why this returns a result rather than an error for a failing check
//
// A check that fails is not an error -- it is the answer. Returning an
// error would make a caller's `if err != nil` treat "the tests found a
// bug" and "cux could not run the tests" as one thing, and only the
// second is a problem with cux.
//
// An error here means the run could not happen at all.
func Run(ctx context.Context, dir string, c Check, candidateID, head string) (Verification, error) {
	if len(c.Argv) == 0 {
		return Verification{}, fmt.Errorf("%w: %s", ErrNoCommand, c.Name)
	}
	if candidateID == "" || head == "" {
		// A result that does not know which commit it is about is worse
		// than no result: it is one that can be attached to any.
		return Verification{}, errors.New("integrate: a verification must name the " +
			"candidate and commit it ran against")
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	v := Verification{
		CandidateID: candidateID, Head: head,
		Name: c.Name, Argv: append([]string(nil), c.Argv...),
		Importance: c.Importance, StartedAt: time.Now().UTC(),
	}
	cmd := exec.CommandContext(runCtx, c.Argv[0], c.Argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	v.FinishedAt = time.Now().UTC()

	if runCtx.Err() == context.DeadlineExceeded {
		v.TimedOut = true
		v.ExitCode = -1
		v.Excerpt = tail(string(out), MaxOutputExcerpt)
		return v, nil
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			v.ExitCode = ee.ExitCode()
		} else {
			// The command could not be started at all -- a missing
			// binary, a bad directory. That IS an error: cux failed to
			// ask the question, rather than getting an unwelcome answer.
			return Verification{}, fmt.Errorf("integrate: running %s: %w", c.Name, err)
		}
	}
	v.Passed = v.ExitCode == 0
	if !v.Passed {
		v.Excerpt = tail(string(out), MaxOutputExcerpt)
	}
	return v, nil
}

// tail keeps the last n bytes, on a line boundary where it can.
func tail(s string, n int) string {
	if len(s) <= n {
		return strings.TrimSpace(s)
	}
	cut := s[len(s)-n:]
	if i := strings.IndexByte(cut, '\n'); i >= 0 && i < len(cut)-1 {
		cut = cut[i+1:]
	}
	return "…\n" + strings.TrimSpace(cut)
}

// VerificationState summarises what is known about a candidate's checks.
type VerificationState struct {
	// Fresh are results that ran against the candidate's current head.
	Fresh []Verification

	// Stale are results from a different commit. Kept and shown, never
	// counted -- §13.
	Stale []Verification

	// MissingRequired are required checks with no fresh result.
	MissingRequired []string

	// FailedRequired are required checks whose fresh result failed.
	//
	// This includes checks the POLICY does not name. See Verified.
	FailedRequired []string
}

// Passed counts fresh results that actually passed.
//
// Not len(Fresh). The first version of Decision.Describe printed
// "checks: N passed" from the length of Fresh, which counts failures
// too -- so a run with one failing test rendered as "1 passed". A
// summary line that reports the opposite of what happened is worse than
// no summary line.
func (s VerificationState) Passed() int {
	n := 0
	for _, v := range s.Fresh {
		if v.Passed {
			n++
		}
	}
	return n
}

// Failed counts fresh results that failed, at any importance.
func (s VerificationState) Failed() int { return len(s.Fresh) - s.Passed() }

// Satisfied reports whether every required check has a fresh pass and
// none has failed.
func (s VerificationState) Satisfied() bool {
	return len(s.MissingRequired) == 0 && len(s.FailedRequired) == 0
}

// Verified summarises a candidate's checks against a policy.
//
// # Freshness is structural, not a rule
//
// A Verification carries the head it ran against. This compares that to
// the candidate's head, so a result from an earlier commit cannot count
// -- there is no path where a caller forgets to check, because the
// comparison is the only way results are read.
func (c Candidate) Verified(required []Check) VerificationState {
	var st VerificationState
	seen := map[string]bool{}
	for _, v := range c.Verifications {
		if v.Head == c.Facts.Head && v.Head != "" {
			st.Fresh = append(st.Fresh, v)
			seen[v.Name] = true
		} else {
			st.Stale = append(st.Stale, v)
		}
	}
	byName := map[string]Verification{}
	for _, v := range st.Fresh {
		// Latest wins: re-running a check after a fix is the ordinary
		// case, and the old failure stays in the list for history.
		if prev, ok := byName[v.Name]; !ok || v.FinishedAt.After(prev.FinishedAt) {
			byName[v.Name] = v
		}
	}
	named := map[string]bool{}
	for _, c := range required {
		named[c.Name] = true
		if c.Importance != Required {
			continue
		}
		v, ok := byName[c.Name]
		if !ok {
			st.MissingRequired = append(st.MissingRequired, c.Name)
			continue
		}
		if !v.Passed {
			st.FailedRequired = append(st.FailedRequired, c.Name)
		}
	}

	// A recorded failure blocks whether or not the policy names it.
	//
	// Found by running the command. `cux review verify` attaches a
	// result marked Required, the project had no configured policy, and
	// Decide consulted only the policy's list -- so a candidate whose
	// tests demonstrably failed was declared ready to propose.
	//
	// The policy says what MUST RUN. It does not get to un-know a
	// failure that already happened, and §12 is explicit that one
	// required failure means the candidate cannot be ready. So the
	// results themselves are consulted too: importance is recorded on
	// the result at the moment it ran, which is where it belongs.
	for name, v := range byName {
		if named[name] || v.Passed || v.Importance != Required {
			continue
		}
		st.FailedRequired = append(st.FailedRequired, name)
	}
	sort.Strings(st.MissingRequired)
	sort.Strings(st.FailedRequired)
	return st
}
