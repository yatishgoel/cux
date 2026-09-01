package task

import (
	"errors"
	"fmt"
	"time"

	"github.com/yatishgoel/cux/internal/provider"
)

// Reconciling a recorded claim against what is actually running.
//
// # Why a lease is not enough on its own
//
// §43. A lease is a wall clock, and wall clocks jump: a laptop sleeps,
// an NTP correction lands, a container starts with a skewed clock. If
// expiry alone decided ownership, any of those would hand a live
// agent's task to somebody else -- and the two would then edit one
// checkout, which is the exact failure this package exists to prevent.
//
// So expiry is ONE SIGNAL. The authoritative question is whether the
// owning session is still there, and that is answered by live evidence
// the registry already carries.

// Health is what cux can honestly say about an owner right now.
type Health string

const (
	// OwnerHealthy: the session is live and progressing.
	OwnerHealthy Health = "healthy"

	// OwnerAwaitingHuman: the session is live and waiting on a person.
	//
	// §7, and it is load-bearing rather than cosmetic. A turn that
	// stops for an approval emits nothing, so a lease-only view sees it
	// as dead -- and reassigning a task because its owner is politely
	// waiting for the user is the worst possible reading of silence.
	//
	// Native, never inferred: registry.Live.AwaitingHuman comes from
	// the runtime's own flags, which Phase 10 established after finding
	// that absence of events is not absence of a human.
	OwnerAwaitingHuman Health = "awaiting-human"

	// OwnerLost: the session is gone.
	//
	// Reclaimable AFTER verification, not automatically (§5, §41). This
	// says cux believes nobody is there; it does not say the task is
	// free, because acting on that belief is a decision with
	// consequences and belongs to policy or a person.
	OwnerLost Health = "lost"

	// OwnerUnknown: cux cannot tell.
	//
	// A real answer, and the most important one. The registry keeps no
	// record of finished sessions, so "no entry" means either "dead" or
	// "this cux process cannot see it" -- a Codex thread on another
	// machine, a session started before the registry existed. Reporting
	// that as lost would be a confident guess; reporting it as unknown
	// is what it is.
	OwnerUnknown Health = "unknown"
)

// Stale reports whether this health means somebody should look.
func (h Health) Stale() bool { return h == OwnerLost || h == OwnerUnknown }

// Live reports whether the owner is definitely still there.
func (h Health) Live() bool { return h == OwnerHealthy || h == OwnerAwaitingHuman }

func (h Health) Describe() string {
	switch h {
	case OwnerHealthy:
		return "running"
	case OwnerAwaitingHuman:
		return "waiting for you"
	case OwnerLost:
		return "the owning session is gone"
	case OwnerUnknown:
		return "cux cannot see the owning session"
	}
	return "unknown"
}

// LiveSession is the evidence a coordinator consumes.
//
// Deliberately tiny and provider-neutral. §6: the coordinator learns
// that a session exists, whether a person is being asked something, and
// when it last did anything -- and learns nothing about app-servers,
// signal files, JSON-RPC or PIDs. A registry entry is mapped into this
// at the boundary and the provider details stop there.
type LiveSession struct {
	Session       provider.SessionRef
	AwaitingHuman bool
	LastProgress  time.Time

	// Unhealthy is the runtime's own watchdog classification, when it
	// publishes one. A classification, not a verdict: Phase 10 acts on
	// none of it and neither does this.
	Unhealthy bool
}

// Reality is what is running right now, as far as this process can see.
type Reality struct {
	// Sessions is every live session, keyed by SessionRef.
	Sessions map[provider.SessionRef]LiveSession

	// Complete says whether Sessions is an exhaustive answer.
	//
	// FALSE means "these are the sessions I can see", and every absent
	// owner is then OwnerUnknown rather than OwnerLost. The registry is
	// machine-local, so on a machine that is not the one that made the
	// claim, false is the honest value.
	//
	// The default zero value is false, which is the conservative one --
	// getting this backwards would turn every unseen session into a
	// confident "lost" and invite reassignment of live work.
	Complete bool

	// Now is the moment to judge leases against. Injected so a test can
	// describe a clock without waiting for one.
	Now time.Time
}

// OwnerHealth judges one task's owner against reality.
func (t Task) OwnerHealth(r Reality) Health {
	if !t.Owner.Held() {
		return OwnerUnknown
	}
	now := r.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if live, ok := r.Sessions[t.Owner.Session]; ok {
		if live.AwaitingHuman {
			return OwnerAwaitingHuman
		}
		// A live session's lease does not matter. It is there; the
		// lease is a proxy for exactly this question and the direct
		// answer beats the proxy.
		return OwnerHealthy
	}
	// Not in the live set. What that means depends on whether the set
	// is exhaustive.
	if !r.Complete {
		return OwnerUnknown
	}
	// Exhaustive and absent. The lease decides whether to say so yet:
	// a session that vanished a second ago may simply not have
	// registered, and a task whose lease is still good is not urgent.
	if !t.Owner.LeaseUntil.IsZero() && now.Before(t.Owner.LeaseUntil) {
		return OwnerUnknown
	}
	return OwnerLost
}

// Reconcile reports every task whose owner cux can no longer vouch for.
//
// It CHANGES NOTHING. §41: a stale claim is reported, and reassigning
// it is a decision for policy or a person. A function that both
// detected and reassigned would make "cux noticed my session blipped"
// and "cux gave my work away" the same event.
func Reconcile(tasks []Task, r Reality) []Stale {
	var out []Stale
	for _, t := range tasks {
		if !t.State.Owned() {
			continue
		}
		h := t.OwnerHealth(r)
		if h.Stale() {
			out = append(out, Stale{Task: t, Health: h})
		}
	}
	return out
}

// Stale is one task whose owner is not vouched for.
type Stale struct {
	Task   Task
	Health Health
}

// MarkLost records that cux believes an owner is gone.
//
// Separate from Reconcile on purpose, and it does NOT release the task:
// the owner stays recorded, the state stays owned, and an event says
// what cux observed. Whoever reclaims it does so through Reclaim, which
// is a decision with a name.
func (s *Store) MarkLost(id string, note string) (Task, error) {
	return s.mutate(id, 0, func(_ *Doc, t *Task) error {
		for i := len(t.Events) - 1; i >= 0; i-- {
			// Recorded once per loss, not once per poll: a coordinator
			// checking every ten seconds would otherwise fill the
			// bounded history with the same observation and push out
			// everything that actually happened.
			if t.Events[i].Kind == EventOwnerLost {
				return nil
			}
			if t.Events[i].Kind == EventClaimed || t.Events[i].Kind == EventTransferred {
				break
			}
		}
		t.record(EventOwnerLost, t.Owner.Session, note, time.Now().UTC())
		return nil
	})
}

// Reclaim takes a task whose owner cux believes is gone.
//
// # Why this is its own operation with its own argument
//
// Reclaiming is taking work away from a session that may still be
// running -- cux's evidence is absence, and absence is not proof. So it
// cannot be a side effect of a health check, and it cannot be the same
// call as Claim: a caller reaching for Claim wants a free task, and
// silently letting it take an owned one would make every claim a
// potential eviction.
//
// The caller must pass the health it observed, and only OwnerLost is
// accepted. OwnerUnknown is not enough: that is cux saying it cannot
// see, and taking work away on the strength of "I cannot see" is how a
// laptop that slept loses its session's task to another agent.
func (s *Store) Reclaim(id string, expect int, observed Health, by Owner) (Task, error) {
	if observed != OwnerLost {
		return Task{}, fmt.Errorf("task: refusing to reclaim %s: the owner is %q, and "+
			"only a lost owner may be displaced -- %q means cux cannot see the session, "+
			"which is not the same as it being gone",
			id, string(observed), string(observed))
	}
	if !by.Held() {
		return Task{}, errors.New("task: a reclaim needs a session")
	}
	now := time.Now().UTC()
	by.ClaimedAt, by.LastHeartbeat = now, now
	if by.LeaseUntil.IsZero() {
		by.LeaseUntil = now.Add(DefaultLease)
	}
	return s.mutate(id, expect, func(d *Doc, t *Task) error {
		if t.State.Terminal() {
			return fmt.Errorf("task: %s is %s", id, t.State)
		}
		previous := t.Owner.Session
		revokeWorkspace(d, t.ID)
		if t.Intent.Writes() {
			ws, err := executionWorkspace(t, by)
			if err != nil {
				return err
			}
			if ws != "" {
				if holder, taken := workspaceHolder(d, ws, id); taken {
					return fmt.Errorf("%w: %s is held by task %s", ErrOwned, ws, holder)
				}
				grantWorkspace(d, ws, id, by.Session, now)
			}
		}
		t.Owner = by
		t.State = StateClaimed
		t.Blocker, t.BlockerDetail = BlockNone, ""
		t.record(EventTransferred, by.Session, "reclaimed from "+shortSession(previous), now)
		return nil
	})
}
