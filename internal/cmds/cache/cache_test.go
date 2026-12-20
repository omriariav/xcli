package cache

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

var t0 = time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)

// newEnv is an App with a movable clock and no credentials or client at
// all: building either fails the test.
func newEnv(t *testing.T) (*apptest.Env, *time.Time) {
	t.Helper()
	now := new(time.Time)
	*now = t0
	env := apptest.NewApp(t, func(a *app.App) {
		a.Now = func() time.Time { return *now }
		a.NewClient = func() (xapi.Requester, error) {
			t.Error("the cache commands built an API client")
			return nil, xerr.Authf("no credentials")
		}
		a.NewStore = func() (auth.Store, error) {
			t.Error("the cache commands opened the credential store")
			return nil, xerr.Authf("no credentials")
		}
	})
	return env, now
}

func run(env *apptest.Env, args ...string) error {
	root := &cobra.Command{Use: "xcli", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(Commands(env.App)...)
	root.SetArgs(args)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	return root.ExecuteContext(context.Background())
}

func post(id string) map[string]any {
	return map[string]any{"id": id, "text": "t", "author_id": "9"}
}

// seed writes a read entry (20) at t0 and two list entries (21, 22) at
// t0+1h, all on 2026-12-20. It then counts 3 same-day hits on 20 (no saved
// read), and on 2026-12-21 a hit on 20, a hit on 21 (one saved read each)
// and another hit on 20 (none): 6 hits, 2 saved reads, plus 2 misses.
func seed(t *testing.T, env *apptest.Env, now *time.Time) {
	t.Helper()
	pc := env.App.PostCache()
	if pc == nil {
		t.Fatal("no cache")
	}
	pc.PutRead("20", map[string]any{"data": post("20"), "includes": map[string]any{"users": []any{map[string]any{"id": "9"}}}})
	*now = t0.Add(time.Hour)
	pc.PutList("bookmarks", map[string]any{"data": []any{post("21"), post("22")}, "includes": map[string]any{"users": []any{map[string]any{"id": "9"}}}})
	for i := 0; i < 3; i++ {
		if _, ok := pc.Lookup("20"); !ok {
			t.Fatal("miss")
		}
	}
	*now = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"20", "21", "20"} {
		if _, ok := pc.Lookup(id); !ok {
			t.Fatalf("miss on %s", id)
		}
	}
	pc.Lookup("1")
	pc.Lookup("2")
}

func TestStatsJSON(t *testing.T) {
	env, now := newEnv(t)
	seed(t, env, now)
	*now = t0.Add(7*24*time.Hour + 30*time.Minute) // 20 has expired, 21 and 22 not
	env.App.Opts.JSON = true
	if err := run(env, "cache", "stats"); err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(env.Out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"path": filepath.Join(env.Home, "cache"), "enabled": true, "entries": 3.0, "expired": 1.0,
		"oldest_fetched_at": "2026-12-20T10:30:00Z", "newest_fetched_at": "2026-12-20T11:30:00Z",
		"read_hits": 6.0, "saved_reads": 2.0, "read_misses": 2.0, "writes": 3.0, "since": "2026-12-20T10:30:00Z",
		"ttl": "7d", "max_entries": 5000.0, "estimated_saved_usd": 0.038, "read_measured_usd": 0.019, "measured_on": "2026-12-20",
	}
	for k, v := range want {
		if s[k] != v {
			t.Errorf("%s = %v, want %v", k, s[k], v)
		}
	}
	if bs := s["by_shape"].(map[string]any); bs["read"] != 1.0 || bs["list"] != 2.0 {
		t.Errorf("by_shape = %v", bs)
	}
	if b, _ := s["bytes"].(float64); b <= 0 {
		t.Errorf("bytes = %v", s["bytes"])
	}
	if n, _ := s["note"].(string); !strings.Contains(n, "one measurement") || !strings.Contains(n, "once per UTC day") {
		t.Errorf("note = %q", n)
	}
}

func TestStatsMarkdown(t *testing.T) {
	env, now := newEnv(t)
	seed(t, env, now)
	// Another process, with settings (NewApp clears them, so set after).
	env2 := apptest.NewApp(t, func(a *app.App) { a.Now = func() time.Time { return *now } })
	t.Setenv("XCLI_CACHE_TTL", "3d")
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "100")
	env2.App.Home = env.Home
	if err := run(env2, "cache", "stats"); err != nil {
		t.Fatal(err)
	}
	out := env2.Out.String()
	for _, s := range []string{
		"# Post cache\n",
		"- **Path:** " + filepath.Join(env.Home, "cache") + "\n",
		"- **Entries:** 3 (",
		" · read 1, list 2 · expired 0\n",
		"- **Fetched:** oldest 2026-12-20T10:30:00Z, newest 2026-12-20T11:30:00Z\n",
		"- **Reads:** 6 hits (2 on a later UTC day than the post's last charge), 2 misses since 2026-12-20T10:30:00Z · 3 writes\n",
		"- **Lifetime:** 3d · **Bound:** 100 entries\n",
		"- **Estimated saved:** $0.038 (2 saved reads x $0.019, measured 2026-12-20)\n",
		"one measurement from balance differences",
		"same-day repeats would have cost nothing",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in:\n%s", s, out)
		}
	}
	if env2.Fake.Calls() != 0 {
		t.Error("request sent")
	}
}

func TestStatsEmptyAndOff(t *testing.T) {
	env, _ := newEnv(t)
	t.Setenv("XCLI_CACHE", "off")
	if err := run(env, "cache", "stats"); err != nil {
		t.Fatal(err)
	}
	out := env.Out.String()
	if !strings.Contains(out, "- **Entries:** 0 (0 bytes)") || !strings.Contains(out, "XCLI_CACHE=off") || strings.Contains(out, "Fetched:") {
		t.Errorf("out:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(env.Home, "cache")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("stats created the cache directory")
	}
}

// An invalid setting never stops stats or clear: one warning, then the
// default is used.
func TestInvalidSettingUsesDefaults(t *testing.T) {
	env, now := newEnv(t)
	seed(t, env, now)
	env2, _ := newEnv(t) // another process; clears the variables
	env2.App.Home = env.Home
	*now = t0.Add(7*24*time.Hour + 30*time.Minute) // 20 expired under the default 7d
	env2.App.Now = func() time.Time { return *now }
	t.Setenv("XCLI_CACHE_TTL", "forever")
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "lots")
	if err := run(env2, "cache", "stats"); err != nil {
		t.Fatalf("stats: %v", err)
	}
	if out := env2.Out.String(); !strings.Contains(out, "- **Lifetime:** 7d · **Bound:** 5000 entries\n") || !strings.Contains(out, "expired 1") {
		t.Errorf("stats with defaults:\n%s", out)
	}
	if err := run(env2, "cache", "clear", "--expired"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if !strings.Contains(env2.Out.String(), "Removed 1 expired cached post.") {
		t.Errorf("clear --expired: %s", env2.Out.String())
	}
	if err := run(env2, "cache", "clear"); err != nil || !strings.Contains(env2.Out.String(), "Removed 2 cached posts.") {
		t.Errorf("clear: %v %s", err, env2.Out.String())
	}
	errOut := env2.ErrOut.String()
	if strings.Count(errOut, "warning:") != 1 || !strings.Contains(errOut, `XCLI_CACHE_TTL="forever" is not valid`) || !strings.Contains(errOut, `XCLI_CACHE_MAX_ENTRIES="lots" is not valid`) || !strings.Contains(errOut, "using the default") {
		t.Errorf("warnings:\n%s", errOut)
	}
}

func TestClear(t *testing.T) {
	env, now := newEnv(t)
	seed(t, env, now)
	dir := filepath.Join(env.Home, "cache")

	env.App.Opts.DryRun = true
	if err := run(env, "cache", "clear"); err != nil {
		t.Fatal(err)
	}
	if got := env.Out.String(); got != "Dry run: would remove 3 cached posts.\n" {
		t.Errorf("dry run: %q", got)
	}
	env.App.Opts.DryRun = false

	*now = t0.Add(7*24*time.Hour + 30*time.Minute)
	env.Out.Reset()
	if err := run(env, "cache", "clear", "--expired"); err != nil {
		t.Fatal(err)
	}
	if got := env.Out.String(); got != "Removed 1 expired cached post.\n" {
		t.Errorf("--expired: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "posts", "20.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("expired entry kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "posts", "21.json")); err != nil {
		t.Error("fresh entry removed by --expired")
	}
	if _, err := os.Stat(filepath.Join(dir, "stats.json")); err != nil {
		t.Error("--expired removed the counters")
	}

	env.Out.Reset()
	env.App.Opts.JSON = true
	if err := run(env, "cache", "clear"); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(env.Out.Bytes(), &m); err != nil || m["removed"] != 2.0 || m["expired_only"] != false {
		t.Errorf("json: %v %s", err, env.Out.String())
	}
	des, _ := os.ReadDir(filepath.Join(dir, "posts"))
	if len(des) != 0 {
		t.Errorf("left %d files", len(des))
	}
	if _, err := os.Stat(filepath.Join(dir, "stats.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("clear kept the counters")
	}

	env.Out.Reset()
	env.App.Opts.JSON = false
	if err := run(env, "cache", "clear"); err != nil {
		t.Fatal(err)
	}
	if got := env.Out.String(); got != "Removed 0 cached posts.\n" {
		t.Errorf("empty: %q", got)
	}
	if env.Fake.Calls() != 0 {
		t.Error("request sent")
	}
}

func TestUsage(t *testing.T) {
	env, _ := newEnv(t)
	for _, args := range [][]string{{"cache", "bogus"}, {"cache", "stats", "x"}, {"cache", "clear", "all"}} {
		if err := run(env, args...); xerr.ExitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := run(env, "cache"); err != nil {
		t.Errorf("bare cache: %v", err)
	}
	for _, c := range Commands(env.App) {
		for _, sub := range append([]*cobra.Command{c}, c.Commands()...) {
			if sub.Annotations[app.PreviewAnnotation] != "false" {
				t.Errorf("%s is previewable: it changes or reads only local data", sub.CommandPath())
			}
		}
	}
}
