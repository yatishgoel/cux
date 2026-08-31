package codexsupervisor

import (
	"os"
	"time"

	"github.com/yatishgoel/cux/internal/codexselect"
	"github.com/yatishgoel/cux/internal/codexslots"
	"github.com/yatishgoel/cux/internal/codexstore"
	"github.com/yatishgoel/cux/internal/ownership"
	"github.com/yatishgoel/cux/internal/paths"
	"github.com/yatishgoel/cux/internal/provider"
	"github.com/yatishgoel/cux/internal/usage"
)

// Candidates gathers every managed slot and what cux knows about it.
//
// The filesystem and the ownership registry are read HERE rather than
// inside codexselect, which stays pure so its rules can be tested
// without a machine. This is the part that needs one.
func Candidates() ([]codexselect.Candidate, error) {
	entries, err := codexslots.List()
	if err != nil {
		return nil, err
	}
	cache, _ := usage.LoadCache() // a missing cache is no readings, not an error

	// Which slots another cux root claims. Keyed by slot number, which
	// is unambiguous here because it is this store's own numbering.
	claims := map[int]string{}
	_ = ownership.WithDomain(func(sess *ownership.Session) error {
		for _, e := range entries {
			mine := ownership.ClaimFor(e.Slot.Ref(), paths.BackupRoot(), e.Slot.Slot)
			for _, held := range sess.Holder(mine) {
				if held.Root != paths.BackupRoot() {
					claims[e.Slot.Slot] = held.Root
				}
			}
		}
		return nil
	})

	out := make([]codexselect.Candidate, 0, len(entries))
	for _, e := range entries {
		ref := e.Slot.Ref()
		pool, _ := provider.PoolOf(ref)

		present := false
		if e.Home != "" {
			if fi, statErr := os.Lstat(e.Home); statErr == nil && fi.IsDir() {
				present = true
			}
		}
		_, claimedElsewhere := claims[e.Slot.Slot]
		owned := !claimedElsewhere

		out = append(out, codexselect.Candidate{
			Slot: e.Slot, Account: ref, Pool: pool,
			Usage:       usageFor(cache, e.Slot, pool),
			HomePresent: present, Owned: owned,
		})
	}
	return out, nil
}

// usageFor turns a cached reading into the selector's view.
//
// # Why cached readings are marked cached
//
// Because the selector must be able to refuse to act on them. §9 of the
// Phase 11 brief and the whole freshness rule: a stale reading is not
// zero usage, and "I could not measure it" must never outrank a known
// good account.
//
// There is deliberately NO live read here. Reading rate limits from the
// app-server means starting a Codex process against the slot, and §4
// forbids a quota probe becoming a second authenticated writer. A
// selector that started a runtime per candidate to decide which runtime
// to start would be absurd as well as unsafe.
func usageFor(cache usage.Cache, sl codexstore.Slot, pool provider.QuotaPoolRef) codexselect.Usage {
	u := codexselect.Usage{Pool: pool}
	if cache == nil {
		return u
	}
	entry, ok := cache[usage.CacheKeyFor(provider.Codex, sl.CacheKey())]
	if !ok {
		return u
	}
	u.PolledAt = entry.PolledAt
	if entry.TokenExpired {
		// An answer, and a different one from "no reading": the
		// provider refused the credential.
		u.AuthRejected = true
		return u
	}
	if entry.PolledAt.IsZero() {
		return u
	}
	u.Freshness = codexselect.FreshnessCached
	if time.Since(entry.PolledAt) > UsageMaxAge {
		u.Freshness = codexselect.FreshnessStale
	}
	u.Headroom = 100 - highestUtilisation(entry)
	if u.Headroom < 0 {
		u.Headroom = 0
	}
	return u
}

// UsageMaxAge is how old a cached reading may be and still drive a
// choice.
//
// Generous, because the alternative to acting on a slightly old
// reading is acting on none: with no live source (see usageFor), a
// short bound would make every slot quota-unknown and selection would
// refuse to choose anything. Ten minutes is well inside the shortest
// window Codex reports, which is five hours.
const UsageMaxAge = 10 * time.Minute

// highestUtilisation is the tightest window's utilisation, because
// headroom is limited by whichever window runs out first.
//
// Every window, including ones cux has no name for: a provider that
// adds a window cux does not recognise must not thereby appear to have
// more room than it does.
func highestUtilisation(u usage.AccountUsage) float64 {
	worst := 0.0
	consider := func(w *usage.Window) {
		if w != nil && w.Utilization > worst {
			worst = w.Utilization
		}
	}
	consider(u.FiveHour)
	consider(u.SevenDay)
	consider(u.SevenDaySonnet)
	consider(u.SevenDayOpus)
	for _, w := range u.Other {
		// Windows cux has no name for count too: a provider that adds
		// one must not thereby appear to have more room than it has.
		if w.Utilization > worst {
			worst = w.Utilization
		}
	}
	return worst
}
