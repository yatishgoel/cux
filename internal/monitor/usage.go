package monitor

import (
	"errors"
	"fmt"
	"reflect"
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
// Sources, one per provider.
//
// Phase 5 held exactly one, which was right when there was one provider
// and wrong the moment there were two: installing a second silently
// retargeted every in-flight refresh, so a pool holding Claude and Codex
// accounts would have polled both through whichever source was
// installed last. That is the same cross-provider credential leak the
// fail-closed dispatch exists to prevent, arriving through a global
// instead of a switch arm.
//
// A map keyed by provider, not a manager: registration and lookup, and
// nothing else. Unknown is an error, never a default — a monitor that
// fell back to Claude would poll Claude's endpoint with whatever
// credential it was handed.
//
// Package state for the reason it always was: RefreshAll and
// RefreshActive are called from nineteen sites across four packages,
// several deep in the supervisor loop where no source is in scope. What
// changed is only that the key exists.
//
// Guarded by a mutex because the read is not always on the installing
// goroutine — the supervisor launches a detached refresh
// (RefreshAllCoalesced) whose goroutine can outlive whatever installed
// the source.
var (
	sourceMu sync.RWMutex
	sources  = map[provider.ID]UsageSource{}
)

// SetUsageSource installs the source for one provider. Call at process
// start, before anything refreshes.
//
// A nil source removes the registration, and so does a source that is a
// TYPED nil — `var s *codex.UsageSource; SetUsageSource(id, s)` stores a
// non-nil interface holding a nil pointer, which passes a plain `s ==
// nil` check and then panics on first use. Today's sources are empty
// structs whose methods never touch the receiver, so the hazard is
// latent; the first source carrying an HTTP client panics, inside the
// detached RefreshAllCoalesced goroutine, which is unrecovered and takes
// the process with it during a background refresh.
func SetUsageSource(id provider.ID, s UsageSource) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	if isNil(s) {
		delete(sources, id)
		return
	}
	sources[id] = s
}

// RemoveUsageSource unregisters a provider's source, so "unregister" is
// something a caller can say rather than something it spells with a nil.
func RemoveUsageSource(id provider.ID) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	delete(sources, id)
}

// isNil reports whether an interface is nil OR holds a nil pointer.
func isNil(s UsageSource) bool {
	if s == nil {
		return true
	}
	switch v := reflect.ValueOf(s); v.Kind() {
	case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return v.IsNil()
	}
	return false
}

// InstalledUsageSource reports the source registered for a provider, so
// a caller can put back what it found rather than clearing the map.
func InstalledUsageSource(id provider.ID) UsageSource {
	sourceMu.RLock()
	defer sourceMu.RUnlock()
	return sources[id]
}

// errNoUsageSource is what a poll gets when nobody installed a source
// for the account's provider.
var errNoUsageSource = errors.New("monitor: no usage source installed for this provider")

func usageSourceFor(id provider.ID) (UsageSource, error) {
	if !id.Known() {
		// An account whose provider cux cannot name is not something to
		// poll with somebody else's source. Refused before the lookup,
		// so an unregistered provider and an unrecognised one produce
		// different messages — one is a wiring mistake, the other is
		// data cux does not understand.
		return nil, fmt.Errorf("monitor: unknown provider %q", id)
	}
	sourceMu.RLock()
	defer sourceMu.RUnlock()
	s, ok := sources[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", errNoUsageSource, id)
	}
	return s, nil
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
	// A conversion that lost a window is not a smaller reading, it is a
	// wrong one.
	//
	// This guard used to refuse a reading whose windows cux modelled
	// NONE of, because such a reading converted to an AccountUsage with
	// every field nil — and nil means "no information", which every
	// consumer reads as room, so a fully exhausted account reported
	// capacity with a fresh timestamp and no error.
	//
	// #82 removed that premise twice over: unmodelled windows are
	// preserved, and a known id with the wrong role or a duplicate goes
	// to Other rather than being dropped. So conversion is total and
	// nothing can currently make this fire — removing it changes no
	// test, which is stated here rather than discovered by someone
	// deleting it as dead.
	//
	// It stays because totality is a property of two functions in
	// another package, and the cost of checking it here is one integer
	// comparison on a path that then makes an HTTPS request.
	// TestConversionKeepsEveryWindow pins the property; this catches the
	// day it stops holding, in production rather than in a test.
	if got, want := converted.WindowCount(), len(snap.Windows); got != want {
		return usage.AccountUsage{}, fmt.Errorf(
			"monitor: the reading has %d window(s) and %d survived conversion; "+
				"a reading that loses windows would read as capacity it does not have", want, got)
	}
	return converted, nil
}
