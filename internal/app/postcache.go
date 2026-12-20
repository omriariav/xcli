package app

import (
	"path/filepath"

	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
)

// postCache builds the post cache once per process, from the environment
// (XCLI_CACHE, XCLI_CACHE_TTL, XCLI_CACHE_MAX_ENTRIES), under
// $XCLI_HOME/cache. An invalid variable keeps its default in the cache's
// settings and is returned as bad (a description for the warning).
func (a *App) postCache() (c *postcache.Cache, bad error) {
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	if !a.cacheSet {
		a.cacheSet = true
		s, err := postcache.SettingsFromEnv()
		a.cacheErr = err
		a.cache = postcache.New(filepath.Join(a.HomeDir(), "cache"), s, a.now, a.cacheFailed)
	}
	return a.cache, a.cacheErr
}

// PostCache returns the post cache for lookups and writes, or nil when it
// must do nothing: XCLI_CACHE=off, a dry run, or preview mode (no lookup,
// no write, no counter, so the printed request is the same as without a
// cache). An invalid XCLI_CACHE_TTL or XCLI_CACHE_MAX_ENTRIES is never an
// error: it warns once and the command runs as with XCLI_CACHE=off. In a
// dry run or preview the variables are not read at all.
func (a *App) PostCache() *postcache.Cache {
	if a.dryRun() {
		return nil
	}
	c, bad := a.postCache()
	if bad != nil {
		a.warnCache(bad, "running without the post cache")
		return nil
	}
	if !c.Settings().Enabled {
		return nil
	}
	return c
}

// PostCacheAdmin returns the post cache whether or not it is enabled, for
// `xcli cache stats` and `xcli cache clear`. An invalid variable warns
// once and its default is used, so both commands always work.
func (a *App) PostCacheAdmin() *postcache.Cache {
	c, bad := a.postCache()
	if bad != nil {
		a.warnCache(bad, "using the default")
	}
	return c
}

// warnCache prints the invalid-setting warning once per process.
func (a *App) warnCache(bad error, what string) {
	if a.cacheWarned.Swap(true) {
		return
	}
	a.Warn("%v; %s", bad, what)
}

// cacheFailed reports a cache write failure once per process, and only
// with --verbose: the command goes on without the cache.
func (a *App) cacheFailed(err error) {
	if !a.Opts.Verbose || a.cacheNoted.Swap(true) {
		return
	}
	printer.Note(a.errOut(), "post cache: %v (continuing without it)", err)
}
