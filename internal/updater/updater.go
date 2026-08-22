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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yatishgoel/cux/internal/atomicfile"
	"github.com/yatishgoel/cux/internal/paths"
)

const (
	defaultRepo    = "yatishgoel/cux"
	envRepo        = "CUX_RELEASE_REPO"
	releasesAPIFmt = "https://api.github.com/repos/%s/releases/latest"
	cacheFileName  = "update-cache.json"
	httpTimeout    = 5 * time.Second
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

// fetchLatest makes the HTTP call. Exported only via CachedCheck so the
// cache discipline can't be bypassed accidentally.
func fetchLatest(current string) (Result, error) {
	repo := os.Getenv(envRepo)
	if repo == "" {
		repo = defaultRepo
	}
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf(releasesAPIFmt, repo), nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "cux/"+stripV(current))

	client := &http.Client{Timeout: httpTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// A 404 here is not a network problem, and reporting it as one
		// sends the user looking at their connection. It means the
		// configured repository has no releases — which is exactly what
		// a fresh fork looks like before its first release is cut.
		return Result{}, fmt.Errorf("updater: no releases found for %s; "+
			"set CUX_RELEASE_REPO to point at a repository that has them", repo)
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("updater: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return Result{}, err
	}
	var raw struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Result{}, err
	}
	return Result{
		Current: stripV(current),
		Latest:  stripV(raw.TagName),
		HTMLURL: raw.HTMLURL,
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

// IsNewer reports whether a is a newer semver than b. Pre-release and
// build metadata are ignored — sufficient for cux's release policy
// (we ship plain MAJOR.MINOR.PATCH tags). Bad input falls back to
// string comparison.
func IsNewer(a, b string) bool {
	an, aOK := splitNums(a)
	bn, bOK := splitNums(b)
	if !aOK || !bOK {
		return strings.Compare(a, b) > 0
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
