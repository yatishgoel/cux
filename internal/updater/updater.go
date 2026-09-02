// Package updater is the update-check path. It is never invoked unless
// config.UpdateCheck.Enabled is true — which it is by default, so cux
// does check GitHub on startup unless the user turns it off. It was
// opt-in until 1b3da0c ("zero-prompt setup") flipped the default and
// made `cux setup` enable it unconditionally; this doc, the one on
// config.UpdateCheckConfig, and the README all still described the old
// behavior until #41.
//
// The check hits the GitHub Releases API for the yatishgoel/cux
// repo, compares the latest tag to the running binary's version, and
// returns either nothing or a Result describing the newer version.
// Results are cached on disk so we ping GitHub at most once per the
// configured cadence regardless of how often the user runs cux.
package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
)

const (
	defaultRepo   = "yatishgoel/cux"
	envRepo       = "CUX_RELEASE_REPO"
	cacheFileName = "update-cache.json"
	httpTimeout   = 5 * time.Second
)

// Result describes a newer release. Empty Latest means "no update".
type Result struct {
	Current string    // version cux was built as, no leading "v"
	Latest  string    // GitHub tag minus leading "v"
	HTMLURL string    // browser-friendly link to the release
	Polled  time.Time // when we last hit the API
}

// HasUpdate is true when Latest is set and semantically newer than Current.
func (r Result) HasUpdate() bool {
	return r.Latest != "" && IsNewer(stripV(r.Latest), stripV(r.Current))
}

// Cache is the on-disk shape persisted between runs.
type Cache struct {
	Polled  time.Time `json:"polled"`
	Latest  string    `json:"latest"`
	HTMLURL string    `json:"htmlUrl"`
}

// CachedResult returns the last cached release check without making a
// network call. The bool return is false when there is no usable cache.
func CachedResult(current string) (Result, bool) {
	cache, err := loadCache()
	if err != nil || cache == nil {
		return Result{}, false
	}
	return Result{
		Current: stripV(current),
		Latest:  stripV(cache.Latest),
		HTMLURL: cache.HTMLURL,
		Polled:  cache.Polled,
	}, true
}

// CachedCheck returns a Result for `current` using a recent cache when
// available, otherwise a fresh API call. The bool return is true iff a
// fresh API call was actually made (so callers can avoid double-fetching
// from a goroutine + a defer).
//
// Errors are deliberately conservative: a network blip yields the cached
// value (if any) rather than alarming the user. Only outright cache
// corruption surfaces as an error.
func CachedCheck(current string, cadence time.Duration) (Result, bool, error) {
	cache, _ := loadCache()
	if cache != nil && time.Since(cache.Polled) < cadence {
		return Result{
			Current: stripV(current),
			Latest:  stripV(cache.Latest),
			HTMLURL: cache.HTMLURL,
			Polled:  cache.Polled,
		}, false, nil
	}
	r, err := fetchLatest(current)
	if err != nil {
		// Stale cache is better than no cache: surface what we have.
		if cache != nil {
			return Result{
				Current: stripV(current),
				Latest:  stripV(cache.Latest),
				HTMLURL: cache.HTMLURL,
				Polled:  cache.Polled,
			}, false, nil
		}
		return Result{}, false, err
	}
	_ = saveCache(Cache{Polled: r.Polled, Latest: r.Latest, HTMLURL: r.HTMLURL})
	return r, true, nil
}

// fetchLatest resolves the newest release through the same resolver the
// upgrade path uses.
//
// It used to be a second, independent implementation: a bare anonymous
// GET of /releases/latest with no authenticated fallback and no way to
// tell "no releases" from "not visible". That made the startup notice
// structurally unable to fire on a private repository — `cux upgrade
// --check` would resolve a release through gh while the background check
// silently swallowed a 404 — and, once public, the two could still
// disagree about which release is latest.
func fetchLatest(current string) (Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), httpTimeout)
	defer cancel()

	r, err := latestRelease(ctx, releaseRepo())
	if err != nil {
		if errors.Is(err, ErrNoRelease) || errors.Is(err, ErrNotFound) {
			repo := releaseRepo()
			return Result{}, fmt.Errorf("updater: no releases found for %s; "+
				"set CUX_RELEASE_REPO to point at a repository that has them", repo)
		}
		return Result{}, err
	}
	return Result{
		Current: stripV(current),
		Latest:  r.Version,
		HTMLURL: r.HTMLURL,
		Polled:  time.Now().UTC(),
	}, nil
}

// CachePath returns the absolute path to the on-disk update cache file.
// Exported so callers (e.g. cmdUpgrade) can remove it after a successful
// upgrade to prevent a stale "update available" notice on the next run.
func CachePath() string {
	return filepath.Join(paths.RuntimeDir(), cacheFileName)
}

func cachePath() string { return CachePath() }

func loadCache() (*Cache, error) {
	b, err := os.ReadFile(cachePath())
	if err != nil {
		return nil, err
	}
	var c Cache
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func saveCache(c Cache) error {
	if err := os.MkdirAll(paths.RuntimeDir(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return atomicfile.Write(cachePath(), data, 0o600)
}

func stripV(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		return s[1:]
	}
	return s
}

// IsNewer reports whether a is a newer version than b.
//
// It FAILS CLOSED: input it cannot parse is not newer. That is the whole
// point. This used to fall back to strings.Compare, and every non-numeric
// tag sorts above every numeric one in ASCII — so a release tagged
// `vlatest`, `vnightly` or `vstable` compared as newer than any version
// whatsoever, and installed over it with no downgrade warning and no
// explicit request. The §31 guard rests on this comparison, so a
// comparison that returns true for input it could not read is no guard.
//
// Pre-release and build metadata are still ignored when comparing, which
// is sufficient because cux publishes plain MAJOR.MINOR.PATCH tags and
// releaseTag now refuses anything else before it can become a Plan.
func IsNewer(a, b string) bool {
	an, aOK := splitNums(a)
	bn, bOK := splitNums(b)
	if !aOK || !bOK {
		return false
	}
	for i := 0; i < 3; i++ {
		if an[i] != bn[i] {
			return an[i] > bn[i]
		}
	}
	return false
}

func splitNums(s string) ([3]int, bool) {
	// Drop any pre-release / build suffix (everything after the first '-' or '+')
	for i, r := range s {
		if r == '-' || r == '+' {
			s = s[:i]
			break
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}
