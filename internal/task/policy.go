package task

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Deciding who SHOULD take a task -- and stopping there.
//
// # Decision is not execution
//
// §21 and §57. Nothing in this file starts a session, opens a runtime,
// spends quota or writes ownership. It reads facts and returns a
// Decision, and something else acts on it.
//
// That separation is the whole design. A policy layer that could start
// providers would be the "one enormous Coordinator that owns every
// provider concern" §57 rules out, and it would make every scheduling
// question a question about credentials and app-servers at the same
// time. Keeping them apart means a decision can be printed, reviewed
// and argued with before anything happens.
//
// # A suggestion is not ownership
//
// §20. Decide returns a recommendation; Store.Suggest records it in its
// own field; only Claim writes an owner. A user reading "cux suggests
// Codex" must not find that cux has already started one.
//
// # No hidden model intuition
//
// §22. Every input here is a fact somebody can check: an explicit pin,
// a quota reading, whether a provider is configured, whether a
// dependency is done. There is no call into a model to ask what it
// thinks, and a scheduler whose reasoning cannot be printed is one
// nobody can debug at three in the morning.

// Candidate is one account a task could run on.
type Candidate struct {
	Provider provider.ID
	Account  provider.AccountRef

	// Available says the provider is configured and reachable enough to
	// be worth suggesting.
	Available bool

	// Remaining is the fraction of quota left, 0..1, when known.
	// Negative means unknown -- distinct from zero, which means empty.
	Remaining float64

	// Note is why this candidate looks the way it does.
	Note string
}

// Inputs are the facts a decision is made from.
//
// A struct rather than a set of arguments so the reason string can name
// what was actually considered, and so a caller cannot pass them in the
// wrong order.
type Inputs struct {
	// Task is what needs doing.
	Task Task

	// Candidates are the accounts that could take it.
	Candidates []Candidate

	// PinnedProvider is an explicit user preference for this task.
	// Beats everything else.
	PinnedProvider provider.ID

	// Tasks is the rest of the project, for dependency and workspace
	// questions.
	Tasks []Task

	// Workspaces are the execution-workspace leases currently held.
	Workspaces []WorkspaceLease

	// CrossProviderApproved says the user has already approved sending
	// this task's context to a different vendor.
	//
	// FALSE by default, and §49 is why: "assign this to Codex" is not
	// "send everything Claude knows to Codex". A decision that needs
	// egress and does not have approval is returned with
	// RequiresApproval set, never quietly acted on.
	CrossProviderApproved bool
}

// Decision is what policy concluded, and why.
//
// Inspectable on purpose (§23): a user asking "why did cux choose
// Codex?" gets the candidates it considered and the sentence that
// decided it, not a number. No credentials -- the type has nowhere to
// put one.
type Decision struct {
	TaskID string

	// Provider and Account are the recommendation. Empty when policy
	// declines to recommend anybody.
	Provider provider.ID
	Account  provider.AccountRef

	// Reason is one sentence a human can argue with.
	Reason string

	// RequiresApproval says a person must agree before this is acted
	// on. Set for cross-provider moves without prior approval, and for
	// anything that would displace a live owner.
	RequiresApproval bool

	// Blocked says the task cannot run at all yet, and why.
	Blocked bool
	Blocker Blocker

	// Considered is every candidate that was weighed, in the order
	// policy ranked them.
	Considered []Candidate

	At time.Time
}

// Recommends reports whether the decision names somebody.
func (d Decision) Recommends() bool {
	return d.Account.AccountID != "" || d.Provider != provider.Unknown
}

// Describe renders a decision for a human.
func (d Decision) Describe() string {
	var b strings.Builder
	if d.Blocked {
		fmt.Fprintf(&b, "%s cannot run: %s", d.TaskID, d.Blocker.Describe())
		if d.Reason != "" {
			fmt.Fprintf(&b, " — %s", d.Reason)
		}
		return b.String()
	}
	if !d.Recommends() {
		fmt.Fprintf(&b, "%s: no candidate — %s", d.TaskID, d.Reason)
		return b.String()
	}
	fmt.Fprintf(&b, "%s → %s", d.TaskID, d.Provider)
	if d.Account.Email != "" {
		fmt.Fprintf(&b, " (%s)", d.Account.Email)
	}
	fmt.Fprintf(&b, "\n  because %s", d.Reason)
	if d.RequiresApproval {
		b.WriteString("\n  needs your approval before anything is sent or started")
	}
	if len(d.Considered) > 1 {
		b.WriteString("\n  considered:")
		for _, c := range d.Considered {
			fmt.Fprintf(&b, "\n    %-7s", c.Provider)
			if c.Account.Email != "" {
				fmt.Fprintf(&b, " %-28s", c.Account.Email)
			}
			if c.Remaining >= 0 {
				fmt.Fprintf(&b, " %3.0f%% left", c.Remaining*100)
			} else {
				fmt.Fprintf(&b, " quota unknown")
			}
			if !c.Available {
				b.WriteString(" — unavailable")
			}
			if c.Note != "" {
				fmt.Fprintf(&b, " — %s", c.Note)
			}
		}
	}
	return b.String()
}

// Decide recommends who should take a task.
//
// Never writes anything. Never starts anything.
func Decide(in Inputs) Decision {
	d := Decision{TaskID: in.Task.ID, At: time.Now().UTC()}

	// An owned task is not up for assignment. §24: quota trouble does
	// not silently move active work, so policy declines rather than
	// producing a recommendation somebody might act on.
	if in.Task.Owner.Held() && in.Task.State.Owned() {
		d.Reason = fmt.Sprintf("%s already holds it; an active task is not reassigned "+
			"automatically", in.Task.Owner.Describe())
		return d
	}
	if in.Task.State.Terminal() {
		d.Reason = fmt.Sprintf("the task is %s", in.Task.State)
		return d
	}

	if dep, blocked := unmetDependency(in); blocked {
		d.Blocked, d.Blocker = true, BlockDependency
		d.Reason = fmt.Sprintf("it depends on %s, which is not done", dep)
		return d
	}
	if ws, holder, busy := workspaceBusy(in); busy {
		d.Blocked, d.Blocker = true, BlockWorkspace
		d.Reason = fmt.Sprintf("task %s is writing in %s", holder, ws)
		return d
	}

	ranked := rank(in)
	d.Considered = ranked
	if len(ranked) == 0 {
		d.Blocked, d.Blocker = true, BlockProvider
		d.Reason = "no provider is configured for this project"
		return d
	}

	// An explicit pin wins, and says so.
	if in.PinnedProvider != provider.Unknown {
		for _, c := range ranked {
			if c.Provider == in.PinnedProvider && c.Available {
				d.Provider, d.Account = c.Provider, c.Account
				d.Reason = fmt.Sprintf("this task is pinned to %s", c.Provider)
				d.RequiresApproval = needsApproval(in, c)
				return d
			}
		}
		d.Blocked, d.Blocker = true, BlockProvider
		d.Reason = fmt.Sprintf("this task is pinned to %s, which has no available account",
			in.PinnedProvider)
		return d
	}

	best := ranked[0]
	if !best.Available {
		d.Blocked, d.Blocker = true, BlockProvider
		d.Reason = "no candidate is available"
		return d
	}
	if best.Remaining == 0 {
		d.Blocked, d.Blocker = true, BlockQuota
		d.Reason = "every candidate is out of quota"
		return d
	}
	d.Provider, d.Account = best.Provider, best.Account
	switch {
	case best.Remaining < 0:
		d.Reason = fmt.Sprintf("%s is available; no quota reading to compare", best.Provider)
	case len(ranked) == 1:
		d.Reason = fmt.Sprintf("%s is the only available account", best.Provider)
	default:
		d.Reason = fmt.Sprintf("%s has the most quota left (%.0f%%)", best.Provider, best.Remaining*100)
	}
	d.RequiresApproval = needsApproval(in, best)
	return d
}

// needsApproval decides whether a person must agree first.
//
// §49: assigning a task to another vendor is not approval to send that
// vendor the project's context. The two decisions are separate and this
// is where they stay separate.
//
// # Why the EVENT LOG and not the lineage
//
// The first version looked at Task.Lineage, and at the current owner's
// provider as a second check. Both were wrong, in different ways.
//
// The owner check was unreachable: an owned task returns early as
// not-for-reassignment, and a finished one returns early as finished,
// so by the time this runs the owner field is either empty or on a
// terminal task. Dead code that looks like a safety net is worse than
// none, because the next reader assumes the case is handled.
//
// The lineage check missed the common case. A transition is recorded
// for a transfer; a plain claim-then-release records none. So a task
// that Claude picked up, worked on and released had an empty lineage,
// and moving it to Codex would have been treated as brand new -- when
// Claude had in fact already been given the project's context for it.
//
// The event log does record every claim, with the session that made it,
// and a session carries its provider. That is the honest answer to
// "has this task's context been to another vendor before", and it is
// the question §49 is actually about.
func needsApproval(in Inputs, c Candidate) bool {
	if in.CrossProviderApproved {
		return false
	}
	for _, p := range providersSeen(in.Task) {
		if p != c.Provider {
			return true
		}
	}
	return false
}

// providersSeen is every vendor this task has already been handed to.
func providersSeen(t Task) []provider.ID {
	seen := map[provider.ID]bool{}
	add := func(p provider.ID) {
		if p != provider.Unknown {
			seen[p] = true
		}
	}
	for _, e := range t.Events {
		add(e.Session.Provider)
	}
	for _, tr := range t.Lineage {
		add(tr.From.Provider)
		add(tr.To.Provider)
	}
	add(t.Owner.Session.Provider)

	out := make([]provider.ID, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func unmetDependency(in Inputs) (string, bool) {
	for _, dep := range in.Task.DependsOn {
		for _, other := range in.Tasks {
			if other.ID == dep && other.State != StateDone {
				return dep, true
			}
		}
	}
	return "", false
}

func workspaceBusy(in Inputs) (path, holder string, busy bool) {
	if !in.Task.Intent.Writes() || in.Task.Workspace == "" {
		return "", "", false
	}
	for _, l := range in.Workspaces {
		if l.Path != in.Task.Workspace || l.TaskID == in.Task.ID {
			continue
		}
		for _, other := range in.Tasks {
			if other.ID == l.TaskID && other.State.Owned() {
				return l.Path, l.TaskID, true
			}
		}
	}
	return "", "", false
}

// rank orders candidates: available first, then most quota left.
//
// A total order, with the account key as the final tie-break, so the
// same inputs always produce the same recommendation. A scheduler whose
// answer flapped between two equal accounts would make its own reason
// string a lie.
func rank(in Inputs) []Candidate {
	out := append([]Candidate(nil), in.Candidates...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Available != b.Available {
			return a.Available
		}
		if a.Remaining != b.Remaining {
			return a.Remaining > b.Remaining
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Account.AccountID < b.Account.AccountID
	})
	return out
}
