package app

import (
	"path/filepath"

	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
)

// postCache builds the post cache once per process, from the environment
// (XCLI_CACHE, XCLI_CACHE_TTL, XCLI_CACHE_MAX_ENTRIES), under
// $XCLI_HOME/cache. An invalid variable is returned as a usage error.
func (a *App) postCache() (*postcache.Cache, error) {
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	if !a.cacheSet {
		a.cacheSet = true
		s, err := postcache.SettingsFromEnv()
		if err != nil {
			a.cacheErr = err
		} else {
			a.cache = postcache.New(filepath.Join(a.HomeDir(), "cache"), s, a.now, a.cacheFailed)
		}
	}
	return a.cache, a.cacheErr
}

// PostCache returns the post cache for lookups and writes, or nil when it
// must do nothing: XCLI_CACHE=off, a dry run, or preview mode (no lookup,
// no write, no counter, so the printed request is the same as without a
// cache).
func (a *App) PostCache() (*postcache.Cache, error) {
	if a.dryRun() {
		return nil, nil
	}
	c, err := a.postCache()
	if err != nil || !c.Settings().Enabled {
		return nil, err
	}
	return c, nil
}

// PostCacheAdmin returns the post cache whether or not it is enabled, for
// `xcli cache stats` and `xcli cache clear`.
func (a *App) PostCacheAdmin() (*postcache.Cache, error) { return a.postCache() }

// cacheFailed reports a cache write failure once per process, and only
// with --verbose: the command goes on without the cache.
func (a *App) cacheFailed(err error) {
	if !a.Opts.Verbose || a.cacheNoted.Swap(true) {
		return
	}
	printer.Note(a.errOut(), "post cache: %v (continuing without it)", err)
}
