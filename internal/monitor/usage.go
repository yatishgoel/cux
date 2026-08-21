package monitor

import (
	"errors"

	"github.com/inulute/cux/internal/provider"
	"github.com/inulute/cux/internal/usage"
)

// UsageSource reads how much capacity one credential has left.
//
// Defined here, at the consumer, and satisfied structurally so the
// adapter never imports the monitor — the same arrangement as the
// runtime and session seams.
//
// # What is deliberately not behind it
//
// Only the poll. Not the global lock, not credential custody, not the
// cache load/merge/save, not coalescing, and not the parallel fan-out.
//
// That line is worth stating because refreshOne does all of those around
// this call: it refreshes an expired token, writes the backup, syncs the
// live credential file, and on a 401 goes looking for another credential
// to try. A "poll usage" capability that could rewrite the credential
// store is not a poll, and a provider implementing one would be handed
// the ability to move a user's login as a side effect of a background
// refresh that runs at every session start, Stop signal and idle check.
//
// # The 401 contract
//
// A rejected token is not merely an error. Poll must return a snapshot
// with TokenExpired set AND a stamped PolledAt, alongside its error,
// because callers branch on TokenExpired on the error path — and because
// a zero PolledAt does not read as "unknown", it reads as "polled at the
// epoch", which is stale enough to open every staleness gate at once.
type UsageSource interface {
	// Poll reads current usage for the credential token identifies.
	//
	// token is an opaque credential, not necessarily an OAuth bearer:
	// what it is and how it is presented is the provider's business.
	Poll(token string) (provider.UsageSnapshot, error)
}

// The installed source, and why it is package state.
//
// monitor's three entry points are called from nineteen places across
// wrapper, hooks and cmd — several of them deep inside the supervisor
// loop, where no source is in scope and threading one would mean giving
// every caller a parameter it does not otherwise need. The provider does
// not change during a process's life, so it belongs where that is
// expressed. Same reasoning, and same shape, as registry.SetProvider.
//
// The difference that matters: unset is an error, not a default. A
// monitor that fell back to Claude when nobody installed a source would
// poll Claude's endpoint with whatever credential it was handed, which
// is the failure the fail-closed dispatch exists to prevent — arriving
// through an omission rather than a switch arm.
var source UsageSource

// SetUsageSource installs the source monitor polls through. Call once,
// at process start, before anything refreshes.
func SetUsageSource(s UsageSource) { source = s }

// errNoUsageSource is what a poll gets when nobody installed a source.
var errNoUsageSource = errors.New("monitor: no usage source installed for this provider")

func usageSource() (UsageSource, error) {
	if source == nil {
		return nil, errNoUsageSource
	}
	return source, nil
}

// poll asks the source for a reading and converts it into the cache's
// shape.
//
// The cache stays map[string]usage.AccountUsage keyed by
// store.Account.CacheKey(). Its on-disk format is a user-facing contract
// — `cux usage show` prints it — and provider.UsageSnapshot has no JSON
// tags, so writing snapshots through would decode an existing cache to
// empty ones with a zero PolledAt, which reads as *not stale* and opens
// every staleness gate at once. Separately, strategy indexes the cache
// raw in ten places; changing what it holds changes which entries
// strategy can see.
//
// So the neutral shape is produced at the boundary and converted back
// here. That is not a round trip for its own sake: Snapshot is what
// assigns each window its role, and FromSnapshot refuses to write a
// window whose role does not match the field it would land in — so a
// deprioritising model window cannot be laundered into a decisive one on
// the way through.
func poll(src UsageSource, token string) (usage.AccountUsage, error) {
	snap, err := src.Poll(token)
	return usage.FromSnapshot(snap), err
}
