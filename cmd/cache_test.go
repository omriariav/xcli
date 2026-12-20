package cmd

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/xapi"
)

func cacheTestEnv(t *testing.T) *testEnv {
	t.Helper()
	e := newEnv(t)
	t.Setenv("XCLI_CACHE", "")
	t.Setenv("XCLI_CACHE_TTL", "")
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "")
	return e
}

// `xcli preview read` and `read --dry-run` print the same request as
// without a cache, even with a fresh cached copy of the post, and touch
// nothing in the cache.
func TestCachePreviewAndDryRunUnchanged(t *testing.T) {
	e := cacheTestEnv(t)
	e.fake.PushJSON(200, `{"data":{"id":"20","text":"hi","author_id":"12"},"includes":{"users":[{"id":"12","username":"jack","name":"jack"}]}}`)
	if r := e.run("", "read", "20"); r.code != 0 {
		t.Fatalf("read: %d %s", r.code, r.errOut)
	}
	if r := e.run("", "read", "20"); r.code != 0 || e.fake.Calls() != 1 || !strings.Contains(r.out, "Cached copy") {
		t.Fatalf("second read not cached: calls %d %s", e.fake.Calls(), r.out)
	}
	entry := filepath.Join(e.home, "cache", "posts", "20.json")
	statsFile := filepath.Join(e.home, "cache", "stats.json")
	before, _ := os.Stat(entry)
	statsBefore, _ := os.ReadFile(statsFile)

	prev := e.run("", "preview", "read", "20")
	dry := e.run("", "read", "20", "--dry-run")
	t.Setenv("XCLI_CACHE", "off")
	ref := e.run("", "read", "20", "--dry-run")
	for name, r := range map[string]result{"preview": prev, "dry-run": dry, "cache off": ref} {
		if r.code != 0 || !strings.Contains(r.out, "/2/tweets/20") {
			t.Errorf("%s: exit %d out %s err %s", name, r.code, r.out, r.errOut)
		}
	}
	if prev.out != ref.out || dry.out != ref.out {
		t.Errorf("previews differ:\npreview:\n%s\ndry-run:\n%s\nno cache:\n%s", prev.out, dry.out, ref.out)
	}
	if e.fake.Calls() != 1 {
		t.Errorf("calls = %d", e.fake.Calls())
	}
	after, _ := os.Stat(entry)
	statsAfter, _ := os.ReadFile(statsFile)
	if !after.ModTime().Equal(before.ModTime()) || string(statsAfter) != string(statsBefore) {
		t.Error("preview or dry run touched the cache")
	}
}

// A fresh home: preview and dry run of every curated read create no cache.
func TestCachePreviewWritesNothing(t *testing.T) {
	e := newPreviewEnv(t)
	t.Setenv("XCLI_CACHE", "")
	for _, args := range [][]string{{"read", "20"}, {"read", "20", "--thread"}, {"bookmarks"}, {"search", "x"}, {"timeline"}} {
		if r := e.run(append([]string{"preview"}, args...)...); r.code != 0 {
			t.Errorf("preview %v: %d %s", args, r.code, r.errOut)
		}
		if r := e.run(append(args, "--dry-run")...); r.code != 0 {
			t.Errorf("%v --dry-run: %d %s", args, r.code, r.errOut)
		}
	}
	e.checkNothing(t, "preview and dry run")
	for _, args := range [][]string{{"cache", "stats"}, {"cache", "clear"}} {
		r := e.run(append([]string{"preview"}, args...)...)
		if r.code != 2 || !strings.Contains(r.errOut, "has no request to preview") {
			t.Errorf("preview %v: %d %s", args, r.code, r.errOut)
		}
	}
}

// 13. The cache commands run with no credentials and no client.
func TestCacheCommandsNeedNoCredentials(t *testing.T) {
	e := cacheTestEnv(t)
	e.d.newClient = func(*app.App) (xapi.Requester, error) {
		t.Error("a cache command built the API client")
		return nil, errors.New("no client")
	}
	r := e.run("", "cache", "stats")
	if r.code != 0 || !strings.Contains(r.out, "# Post cache") || !strings.Contains(r.out, filepath.Join(e.home, "cache")) {
		t.Errorf("stats: %d %s %s", r.code, r.out, r.errOut)
	}
	r = e.run("", "cache", "stats", "--json")
	if m := r.json(t); m["entries"] != 0.0 || m["estimated_saved_usd"] != 0.0 {
		t.Errorf("stats --json: %v", m)
	}
	if r := e.run("", "cache", "clear"); r.code != 0 || r.out != "Removed 0 cached posts.\n" {
		t.Errorf("clear: %d %q %s", r.code, r.out, r.errOut)
	}
	if r := e.run("", "cache", "clear", "--expired", "--json"); r.code != 0 || r.json(t)["removed"] != 0.0 {
		t.Errorf("clear --expired: %d %s", r.code, r.out)
	}
	if _, err := os.Stat(filepath.Join(e.home, "cache")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cache commands created the directory: %v", err)
	}
	if r := e.run("", "cache", "nope"); r.code != 2 {
		t.Errorf("unknown subcommand: %d", r.code)
	}
	if r := e.run("", "help", "read"); r.code != 0 || !strings.Contains(r.out, "--no-cache") || !strings.Contains(r.out, "XCLI_CACHE_TTL") {
		t.Errorf("read help: %s", r.out)
	}
}
