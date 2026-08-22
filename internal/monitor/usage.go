package monitor

import (
	"errors"
	"fmt"
	"sync"

	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/usage"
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
	// Poll reads current usage for one credential.
	//
	// The request is a struct, and that is the point of it: arity is the
	// assumption, not the type. A provider whose endpoint wants an
	// account id alongside the credential has nowhere to put it
	// otherwise, and both workarounds are silent-corruption shapes —
	// packing a second value into a string documented as opaque, or
	// holding it in the source at construction, which breaks the moment
	// one process serves two accounts.
	Poll(provider.UsageRequest) (provider.UsageSnapshot, error)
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
// Exactly one source may be live per process, and installing a second
// silently retargets every in-flight refresh. That is a Phase 6
// constraint, not a detail: two providers in one process is the shape
// this cannot express.
//
// Guarded by a mutex because the read is not always on the installing
// goroutine — the supervisor launches a detached refresh
// (RefreshAllCoalesced) whose goroutine can outlive whatever installed
// the source. The env-var mechanism this replaced was accidentally safe,
// since os.Getenv locks internally; a bare package variable is not.
var (
	sourceMu sync.RWMutex
	source   UsageSource
)

// SetUsageSource installs the source monitor polls through. Call once,
// at process start, before anything refreshes.
func SetUsageSource(s UsageSource) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	source = s
}

// errNoUsageSource is what a poll gets when nobody installed a source.
var errNoUsageSource = errors.New("monitor: no usage source installed for this provider")

func usageSource() (UsageSource, error) {
	sourceMu.RLock()
	defer sourceMu.RUnlock()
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
func poll(src UsageSource, req provider.UsageRequest) (usage.AccountUsage, error) {
	snap, err := src.Poll(req)
	converted := usage.FromSnapshot(snap)
	if err != nil {
		return converted, err
	}
	// A reading whose windows cux cannot model is not an empty reading.
	//
	// FromSnapshot drops a window whose id it does not know, silently and
	// correctly — that is how Claude tolerates Anthropic adding windows.
	// But a provider whose windows are none of Claude's four converts to
	// an AccountUsage with every window nil, and nil means "no
	// information", which every consumer reads as room. With a stamped
	// PolledAt the reading looks fresh, so a fully exhausted account
	// would report capacity with no error and no log line.
	//
	// This cannot fire for Claude: its source builds the snapshot from
	// the same table FromSnapshot reads. It fires for the second provider
	// on its first poll, which is where the answer is cheap.
	if len(snap.Windows) > 0 && !converted.HasAnyWindow() {
		return usage.AccountUsage{}, fmt.Errorf(
			"monitor: the reading has %d window(s) and cux models none of them; "+
				"a provider's windows must map onto the usage cache before it can be polled", len(snap.Windows))
	}
	return converted, nil
}
