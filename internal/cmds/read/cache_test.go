package read

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/xerr"
)

var t0 = time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)

// One plain post (no reference, no media) and its author, used the same
// way by a live read and by a list response.
const (
	plainPost = `{"id":"20","text":"just setting up my twttr https://t.co/x","author_id":"12","created_at":"2006-03-21T20:50:14.000Z",` +
		`"conversation_id":"20","edit_history_tweet_ids":["20"],"public_metrics":{"retweet_count":1,"reply_count":2,"like_count":3,"quote_count":4,"impression_count":5},` +
		`"entities":{"urls":[{"start":25,"end":39,"url":"https://t.co/x","expanded_url":"https://example.com/a","display_url":"example.com/a"}]}}`
	jack     = `{"id":"12","username":"jack","name":"Jack D","verified":true}`
	readJSON = `{"data":` + plainPost + `,"includes":{"users":[` + jack + `]}}`
	listJSON = `{"data":[` + plainPost + `],"includes":{"users":[` + jack + `]},"meta":{"result_count":1}}`
)

// cacheEnv is an apptest env whose clock the test moves.
func cacheEnv(t *testing.T, opts ...apptest.Option) (*apptest.Env, *time.Time) {
	t.Helper()
	now := new(time.Time)
	*now = t0
	env := apptest.NewApp(t, append([]apptest.Option{func(a *app.App) { a.Now = func() time.Time { return *now } }}, opts...)...)
	return env, now
}

func cacheDir(env *apptest.Env) string { return filepath.Join(env.Home, "cache") }

func entry(t *testing.T, env *apptest.Env, id string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cacheDir(env), "posts", id+".json"))
	if err != nil {
		t.Fatalf("entry %s: %v", id, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func hasEntry(env *apptest.Env, id string) bool {
	_, err := os.Stat(filepath.Join(cacheDir(env), "posts", id+".json"))
	return err == nil
}

func stats(t *testing.T, env *apptest.Env) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(cacheDir(env), "stats.json"))
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func noCacheDir(t *testing.T, env *apptest.Env, what string) {
	t.Helper()
	if _, err := os.Stat(cacheDir(env)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: cache directory created (%v)", what, err)
	}
}

func cached(at time.Time) string { return "\n" + cachedLine(at) + "\n" }

// liveRead is the output of a read of readJSON with no cache involved.
func liveRead(t *testing.T, args ...string) string {
	t.Helper()
	env := apptest.NewApp(t)
	t.Setenv("XCLI_CACHE", "off")
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, append([]string{"read", "20"}, args...)...); err != nil {
		t.Fatal(err)
	}
	return env.Out.String()
}

// 1. The second read of a post makes no request.
func TestCacheReadTwice(t *testing.T) {
	env, _ := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	first := env.Out.String()
	if strings.Contains(first, "Cached copy") {
		t.Errorf("live read marked cached:\n%s", first)
	}
	env.Out.Reset()
	env.App.Opts.Verbose = true
	if err := run(env, "read", "https://x.com/jack/status/20"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 1 {
		t.Errorf("calls = %d, want 1", env.Fake.Calls())
	}
	if got, want := env.Out.String(), first+cached(t0); got != want {
		t.Errorf("cached output:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(env.Out.String(), "_Cached copy fetched 2026-12-20 10:30Z; metrics are as of then. Pass --no-cache for a fresh read._\n") {
		t.Errorf("cached line: %q", env.Out.String())
	}
	if !strings.Contains(env.ErrOut.String(), "post 20 served from the local cache") {
		t.Errorf("no verbose note: %q", env.ErrOut.String())
	}
	if s := stats(t, env); s["read_hits"] != float64(1) || s["read_misses"] != float64(1) || s["writes"] != float64(1) {
		t.Errorf("stats = %v", s)
	}
}

func TestCacheReadTwiceJSON(t *testing.T) {
	env, _ := cacheEnv(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	live := env.JSON(t)
	if _, ok := live["cached"]; ok {
		t.Error("live payload has cached")
	}
	if _, ok := live["fetched_at"]; ok {
		t.Error("live payload has fetched_at")
	}
	// The live --json output is byte-identical to the uncached command.
	env2 := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	t.Setenv("XCLI_CACHE", "off")
	env2.Fake.PushJSON(200, readJSON)
	if err := run(env2, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if env.Out.String() != env2.Out.String() {
		t.Errorf("live --json differs from the uncached output:\n%s\n%s", env.Out.String(), env2.Out.String())
	}
	t.Setenv("XCLI_CACHE", "")
	env.Out.Reset()
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	m := env.JSON(t)
	if env.Fake.Calls() != 1 || m["cached"] != true || m["fetched_at"] != "2026-12-20T10:30:00Z" {
		t.Errorf("calls %d, payload %v", env.Fake.Calls(), m)
	}
	delete(m, "cached")
	delete(m, "fetched_at")
	a, _ := json.Marshal(m)
	b, _ := json.Marshal(live)
	if string(a) != string(b) {
		t.Errorf("cached payload differs:\n%s\n%s", a, b)
	}
}

// A read served across midnight UTC counts a saved read; the cached line
// and fetched_at still name the original fetch.
func TestCacheSavedReadAcrossMidnight(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		env, now := cacheEnv(t)
		env.App.Opts.JSON = asJSON
		fetched := time.Date(2026, 12, 20, 23, 50, 0, 0, time.UTC)
		*now = fetched
		env.Fake.PushJSON(200, readJSON)
		if err := run(env, "read", "20"); err != nil {
			t.Fatal(err)
		}
		live := env.Out.String()
		for i, when := range []time.Time{fetched.Add(5 * time.Minute), fetched.Add(20 * time.Minute), fetched.Add(25 * time.Minute)} {
			*now = when
			env.Out.Reset()
			if err := run(env, "read", "20"); err != nil {
				t.Fatal(err)
			}
			if asJSON {
				if m := env.JSON(t); m["fetched_at"] != "2026-12-20T23:50:00Z" {
					t.Errorf("hit %d: fetched_at = %v", i, m["fetched_at"])
				}
			} else if got := env.Out.String(); got != live+cached(fetched) {
				t.Errorf("hit %d:\n%s", i, got)
			}
		}
		if env.Fake.Calls() != 1 {
			t.Errorf("calls = %d", env.Fake.Calls())
		}
		// 23:55Z same day: none; 00:10Z next day: one; 00:15Z: none more.
		if s := stats(t, env); s["read_hits"] != 3.0 || s["saved_reads"] != 1.0 {
			t.Errorf("json=%v stats = %v", asJSON, s)
		}
		if e := entry(t, env, "20"); e["billed_day"] != "2026-12-21" || e["fetched_at"] != "2026-12-20T23:50:00Z" {
			t.Errorf("entry = %v %v", e["billed_day"], e["fetched_at"])
		}
	}
}

// A post read on day 1 and listed by bookmarks on day 2 was charged on
// day 2: a cached read that day saves nothing, one on day 3 saves one.
func TestCacheListOnLaterDayRebills(t *testing.T) {
	env, now := cacheEnv(t)
	*now = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	*now = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	pushMe(env)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "bookmarks"); err != nil {
		t.Fatal(err)
	}
	*now = time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if s := stats(t, env); s["read_hits"] != 1.0 || s["saved_reads"] != 0.0 {
		t.Errorf("day 2: %v", s)
	}
	*now = time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if s := stats(t, env); s["read_hits"] != 2.0 || s["saved_reads"] != 1.0 {
		t.Errorf("day 3: %v", s)
	}
	if env.Fake.Calls() != 3 { // read, getUsersMe, bookmarks
		t.Errorf("calls = %d", env.Fake.Calls())
	}
}

// TestCacheFieldSetsPinned ties the field sets to the cache entry version:
// cached entries hold what these sets returned, so changing one without
// bumping postcache.Version would keep serving old-shape entries.
func TestCacheFieldSetsPinned(t *testing.T) {
	const wantVersion = 1
	for name, c := range map[string]struct{ got, want string }{
		"readPostFields":  {readPostFields, "created_at,author_id,public_metrics,conversation_id,referenced_posts,entities,attachments,article,note_post"},
		"readExpansions":  {readExpansions, "author_id,referenced_posts.id,referenced_posts.id.author_id,in_reply_to_user_id,attachments.media_keys"},
		"readUserFields":  {readUserFields, "username,name,verified"},
		"readMediaFields": {readMediaFields, "type,url,preview_image_url,alt_text"},
		"listPostFields":  {listPostFields, "created_at,author_id,public_metrics,referenced_posts,note_post,entities,conversation_id,attachments,article"},
		"listExpansions":  {listExpansions, "author_id"},
		"listUserFields":  {listUserFields, "username,name,verified"},
	} {
		if c.got != c.want || postcache.Version != wantVersion {
			t.Errorf("%s = %q (postcache.Version %d): these field sets changed, so bump postcache.Version (old entries then read as misses) and update this test", name, c.got, postcache.Version)
		}
	}
}

// 2. --no-cache calls the API and refreshes the entry.
func TestCacheNoCache(t *testing.T) {
	env, now := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	*now = t0.Add(time.Hour)
	env.Fake.PushJSON(200, strings.Replace(readJSON, `"like_count":3`, `"like_count":99`, 1))
	env.Out.Reset()
	if err := run(env, "read", "20", "--no-cache"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 2 || strings.Contains(env.Out.String(), "Cached copy") || !strings.Contains(env.Out.String(), "99 likes") {
		t.Errorf("calls %d out:\n%s", env.Fake.Calls(), env.Out.String())
	}
	if e := entry(t, env, "20"); e["fetched_at"] != "2026-12-20T11:30:00Z" {
		t.Errorf("entry not refreshed: %v", e["fetched_at"])
	}
	env.Out.Reset()
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 2 || !strings.Contains(env.Out.String(), "99 likes") || !strings.Contains(env.Out.String(), "fetched 2026-12-20 11:30Z") {
		t.Errorf("calls %d out:\n%s", env.Fake.Calls(), env.Out.String())
	}
	// --no-cache is neither a hit nor a miss.
	if s := stats(t, env); s["read_hits"] != float64(1) || s["read_misses"] != float64(1) || s["writes"] != float64(2) {
		t.Errorf("stats = %v", s)
	}
}

// 3. Expiry, and XCLI_CACHE_TTL.
func TestCacheExpiry(t *testing.T) {
	for _, tc := range []struct {
		ttl        string
		fresh, old time.Duration
	}{
		{"", 7*24*time.Hour - time.Second, 7 * 24 * time.Hour},
		{"72h", 72*time.Hour - time.Second, 72 * time.Hour},
		{"1d", 23 * time.Hour, 25 * time.Hour},
	} {
		t.Run("ttl="+tc.ttl, func(t *testing.T) {
			env, now := cacheEnv(t)
			t.Setenv("XCLI_CACHE_TTL", tc.ttl)
			env.Fake.PushJSON(200, readJSON)
			if err := run(env, "read", "20"); err != nil {
				t.Fatal(err)
			}
			*now = t0.Add(tc.fresh)
			if err := run(env, "read", "20"); err != nil || env.Fake.Calls() != 1 {
				t.Fatalf("before expiry: calls %d err %v", env.Fake.Calls(), err)
			}
			*now = t0.Add(tc.old)
			env.Fake.PushJSON(200, readJSON)
			env.Out.Reset()
			if err := run(env, "read", "20"); err != nil || env.Fake.Calls() != 2 {
				t.Fatalf("after expiry: calls %d err %v", env.Fake.Calls(), err)
			}
			if strings.Contains(env.Out.String(), "Cached copy") {
				t.Error("expired entry served")
			}
			if e := entry(t, env, "20"); e["fetched_at"] != now.Format(time.RFC3339) {
				t.Errorf("expired entry not replaced: %v", e["fetched_at"])
			}
		})
	}
}

// An invalid XCLI_CACHE_TTL or XCLI_CACHE_MAX_ENTRIES never fails a
// command: one warning per process, then the command runs as with
// XCLI_CACHE=off (no lookup, no write, no counter).
func TestCacheInvalidSettingRunsWithoutCache(t *testing.T) {
	live := liveRead(t)
	for _, tc := range []struct{ name, value string }{
		{"XCLI_CACHE_TTL", "soon"}, {"XCLI_CACHE_TTL", "0"}, {"XCLI_CACHE_TTL", "-2h"}, {"XCLI_CACHE_TTL", "7days"},
		{"XCLI_CACHE_MAX_ENTRIES", "zero"}, {"XCLI_CACHE_MAX_ENTRIES", "-1"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			// A fresh copy of post 20 exists.
			seedEnv, _ := cacheEnv(t)
			seedEnv.Fake.PushJSON(200, readJSON)
			if err := run(seedEnv, "read", "20"); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(cacheDir(seedEnv), "posts", "20.json")
			entryBefore, _ := os.ReadFile(p)
			statsBefore, _ := os.ReadFile(filepath.Join(cacheDir(seedEnv), "stats.json"))

			env, _ := cacheEnv(t)
			env.App.Home = seedEnv.Home
			t.Setenv(tc.name, tc.value)
			env.Fake.PushJSON(200, readJSON)
			if err := run(env, "read", "20"); err != nil {
				t.Fatalf("read failed: %v", err)
			}
			if env.Fake.Calls() != 1 || env.Out.String() != live {
				t.Errorf("not run as with the cache off: calls %d\n%s", env.Fake.Calls(), env.Out.String())
			}
			env.Fake.PushJSON(200, `{"data":[`+strings.Replace(plainPost, `"id":"20"`, `"id":"21"`, 1)+`],"includes":{"users":[`+jack+`]}}`)
			if err := run(env, "search", "x"); err != nil {
				t.Fatal(err)
			}
			pushMe(env)
			env.Fake.PushJSON(200, listJSON)
			if err := run(env, "bookmarks"); err != nil {
				t.Fatal(err)
			}
			warn := `warning: ` + tc.name + `="` + tc.value + `" is not valid`
			if n := strings.Count(env.ErrOut.String(), warn); n != 1 || !strings.Contains(env.ErrOut.String(), "running without the post cache") {
				t.Errorf("%d warnings:\n%s", n, env.ErrOut.String())
			}
			if hasEntry(env, "21") {
				t.Error("list written with an invalid setting")
			}
			entryAfter, _ := os.ReadFile(p)
			statsAfter, _ := os.ReadFile(filepath.Join(cacheDir(seedEnv), "stats.json"))
			if string(entryAfter) != string(entryBefore) || string(statsAfter) != string(statsBefore) {
				t.Error("cache written or counted with an invalid setting")
			}
		})
	}
}

// 4. A plain post listed by bookmarks is read with no request, and renders
// exactly as a live read does (plus the cached line).
func TestCacheBookmarksThenReadPlain(t *testing.T) {
	live := liveRead(t)
	liveThread := ""
	{
		env := apptest.NewApp(t)
		t.Setenv("XCLI_CACHE", "off")
		env.Fake.PushJSON(200, readJSON)
		env.Fake.PushJSON(200, `{"data":[]}`)
		if err := run(env, "read", "20", "--thread"); err != nil {
			t.Fatal(err)
		}
		liveThread = env.Out.String()
	}
	t.Setenv("XCLI_CACHE", "")

	env, now := cacheEnv(t)
	pushMe(env)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "bookmarks", "--limit", "5"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(env.ErrOut.String(), "warning") {
		t.Errorf("list fields warn: %s", env.ErrOut.String())
	}
	if e := entry(t, env, "20"); e["shape"] != "list" || e["source"] != "bookmarks" {
		t.Errorf("entry = %v", e)
	}
	calls := env.Fake.Calls()
	*now = t0.Add(5 * time.Minute)
	env.Out.Reset()
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != calls {
		t.Errorf("read of a listed plain post made %d request(s)", env.Fake.Calls()-calls)
	}
	if got, want := env.Out.String(), live+cached(t0); got != want {
		t.Errorf("cached read:\n%s\nlive read + cached line:\n%s", got, want)
	}
	// --thread: the root comes from the cache, the search is live.
	env.Out.Reset()
	env.Fake.PushJSON(200, `{"data":[]}`)
	if err := run(env, "read", "20", "--thread"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != calls+1 || env.Fake.Last().Path != "/2/tweets/search/recent" {
		t.Errorf("thread requests: %d, last %s", env.Fake.Calls()-calls, env.Fake.Last().Path)
	}
	if got, want := env.Out.String(), liveThread+cached(t0); got != want {
		t.Errorf("cached thread read:\n%s\nwant:\n%s", got, want)
	}
}

// 5. A listed post with media, a quote or a reply is not complete: read
// calls the API and stores the full response as shape read.
func TestCacheIncompleteListEntry(t *testing.T) {
	for name, post := range map[string]string{
		"media": `{"id":"30","text":"pic","author_id":"12","attachments":{"media_keys":["3_1"]}}`,
		"quote": `{"id":"30","text":"look","author_id":"12","referenced_posts":[{"type":"quoted","id":"20"}]}`,
		"reply": `{"id":"30","text":"@x yes","author_id":"12","referenced_tweets":[{"type":"replied_to","id":"20"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := cacheEnv(t)
			pushMe(env)
			env.Fake.PushJSON(200, `{"data":[`+post+`],"includes":{"users":[`+jack+`]}}`)
			if err := run(env, "bookmarks"); err != nil {
				t.Fatal(err)
			}
			if e := entry(t, env, "30"); e["shape"] != "list" {
				t.Fatalf("entry = %v", e)
			}
			calls := env.Fake.Calls()
			env.Fake.PushJSON(200, `{"data":`+post+`,"includes":{"users":[`+jack+`]}}`)
			if err := run(env, "read", "30"); err != nil {
				t.Fatal(err)
			}
			if env.Fake.Calls() != calls+1 || env.Fake.Last().Path != "/2/tweets/30" {
				t.Errorf("read made %d requests", env.Fake.Calls()-calls)
			}
			if e := entry(t, env, "30"); e["shape"] != "read" || e["source"] != "read" {
				t.Errorf("entry after read = %v", e)
			}
			if s := stats(t, env); s["read_misses"] != float64(1) || s["read_hits"] != float64(0) {
				t.Errorf("stats = %v", s)
			}
		})
	}
	// A listed post whose author is missing is not complete either.
	env, _ := cacheEnv(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"31","text":"x","author_id":"77"}]}`)
	if err := run(env, "search", "x"); err != nil {
		t.Fatal(err)
	}
	env.Fake.PushJSON(200, `{"data":{"id":"31","text":"x","author_id":"77"}}`)
	if err := run(env, "read", "31"); err != nil || env.Fake.Calls() != 2 {
		t.Errorf("read without author: calls %d err %v", env.Fake.Calls(), err)
	}
}

// 6. A list write does not replace a fresh read entry.
func TestCacheListKeepsReadEntry(t *testing.T) {
	env, now := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	*now = t0.Add(time.Hour)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "search", "jack"); err != nil {
		t.Fatal(err)
	}
	if e := entry(t, env, "20"); e["shape"] != "read" || e["fetched_at"] != "2026-12-20T10:30:00Z" {
		t.Errorf("read entry replaced: %v", e)
	}
	// Once it has expired, a list write replaces it.
	*now = t0.Add(8 * 24 * time.Hour)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "timeline", "--user", "12"); err != nil {
		t.Fatal(err)
	}
	if e := entry(t, env, "20"); e["shape"] != "list" || e["source"] != "timeline" {
		t.Errorf("expired read entry kept: %v", e)
	}
}

// Every list command that prints full posts writes them, tagged with its
// name.
func TestCacheListSources(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		me     bool
		source string
	}{
		{[]string{"timeline"}, true, "timeline"},
		{[]string{"timeline", "--user", "12"}, false, "timeline"},
		{[]string{"mentions"}, true, "mentions"},
		{[]string{"likes", "--user", "12"}, false, "likes"},
		{[]string{"search", "x"}, false, "search"},
		{[]string{"search", "x", "--archive"}, false, "search"},
		{[]string{"bookmarks"}, true, "bookmarks"},
		{[]string{"bookmarks", "--new"}, true, "bookmarks"},
	} {
		env, _ := cacheEnv(t)
		if tc.me {
			pushMe(env)
		}
		env.Fake.PushJSON(200, listJSON)
		if err := run(env, tc.args...); err != nil {
			t.Fatal(err)
		}
		if e := entry(t, env, "20"); e["shape"] != "list" || e["source"] != tc.source {
			t.Errorf("%v: entry = %v", tc.args, e)
		}
	}
	// bookmarks --new after a baseline: only the new posts are shown and kept.
	env, _ := cacheEnv(t)
	if err := env.App.State().Set(seenKey, []string{"c"}); err != nil {
		t.Fatal(err)
	}
	pushMe(env)
	env.Fake.PushJSON(200, pageJSON("", "21", "c"))
	if err := run(env, "bookmarks", "--new"); err != nil {
		t.Fatal(err)
	}
	if !hasEntry(env, "21") {
		t.Error("new bookmark not cached")
	}
	// read --thread keeps the search results.
	env, _ = cacheEnv(t)
	env.Fake.PushJSON(200, `{"data":{"id":"102","text":"two","author_id":"1","conversation_id":"100"},"includes":{"users":[{"id":"1","username":"alice"}]}}`)
	env.Fake.PushJSON(200, `{"data":[{"id":"103","text":"three","author_id":"1"},{"id":"100","text":"one","author_id":"1"}],"includes":{"users":[{"id":"1","username":"alice"}]}}`)
	if err := run(env, "read", "102", "--thread"); err != nil {
		t.Fatal(err)
	}
	if e := entry(t, env, "103"); e["shape"] != "list" || e["source"] != "thread" {
		t.Errorf("thread entry = %v", e)
	}
	if e := entry(t, env, "102"); e["shape"] != "read" {
		t.Errorf("root entry = %v", e)
	}
}

// 7. --dry-run: no lookup, no write, no stats; the same preview as
// without a cache, even when a fresh entry exists.
func TestCacheDryRun(t *testing.T) {
	t.Setenv("XCLI_CACHE", "off")
	ref := apptest.NewApp(t, apptest.WithDryRun())
	if err := run(ref, "read", "20"); err != app.ErrDryRun {
		t.Fatal(err)
	}
	t.Setenv("XCLI_CACHE", "")

	env, _ := cacheEnv(t, apptest.WithDryRun())
	t.Setenv("XCLI_CACHE_TTL", "not a duration") // not even read in a dry run
	for _, args := range [][]string{{"read", "20"}, {"read", "20", "--thread"}, {"bookmarks"}, {"bookmarks", "--new"}, {"search", "x"}, {"timeline"}, {"mentions"}, {"likes"}} {
		if err := run(env, args...); err != app.ErrDryRun {
			t.Errorf("%v: %v", args, err)
		}
	}
	noCacheDir(t, env, "dry run")
	if strings.Contains(env.ErrOut.String(), "XCLI_CACHE_TTL") {
		t.Errorf("dry run warned about a cache variable: %s", env.ErrOut.String())
	}
	t.Setenv("XCLI_CACHE_TTL", "")

	// With a fresh entry present.
	env, _ = cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(cacheDir(env), "posts", "20.json")
	before, _ := os.Stat(p)
	statsBefore := stats(t, env)
	env.App.Opts.DryRun = true
	env.Out.Reset()
	if err := run(env, "read", "20"); err != app.ErrDryRun {
		t.Fatalf("err = %v", err)
	}
	if env.Out.String() != ref.Out.String() || !strings.Contains(env.Out.String(), "/2/tweets/20") {
		t.Errorf("dry-run output differs:\n%s\nwant:\n%s", env.Out.String(), ref.Out.String())
	}
	after, _ := os.Stat(p)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("dry run touched the entry")
	}
	if s := stats(t, env); s["read_hits"] != statsBefore["read_hits"] || s["read_misses"] != statsBefore["read_misses"] {
		t.Errorf("dry run counted: %v -> %v", statsBefore, s)
	}
}

// 8. XCLI_CACHE=off: nothing is read or written.
func TestCacheOff(t *testing.T) {
	env, _ := cacheEnv(t)
	t.Setenv("XCLI_CACHE", "off")
	t.Setenv("XCLI_CACHE_TTL", "garbage") // ignored when off
	for i := 0; i < 2; i++ {
		env.Fake.PushJSON(200, readJSON)
		if err := run(env, "read", "20"); err != nil {
			t.Fatal(err)
		}
	}
	pushMe(env)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "bookmarks"); err != nil {
		t.Fatal(err)
	}
	env.Fake.PushJSON(200, `{"errors":[{"detail":"Could not find tweet"}]}`)
	_ = run(env, "read", "20")
	if env.Fake.Calls() != 5 || strings.Contains(env.Out.String(), "Cached copy") {
		t.Errorf("calls = %d", env.Fake.Calls())
	}
	noCacheDir(t, env, "XCLI_CACHE=off")

	// A cache written earlier is not used either.
	t.Setenv("XCLI_CACHE", "")
	t.Setenv("XCLI_CACHE_TTL", "")
	env2, _ := cacheEnv(t)
	env2.Fake.PushJSON(200, readJSON)
	if err := run(env2, "read", "20"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XCLI_CACHE", "off")
	env3 := apptest.NewApp(t)
	env3.App.Home = env2.Home
	t.Setenv("XCLI_CACHE", "off")
	env3.Fake.PushJSON(200, readJSON)
	if err := run(env3, "read", "20"); err != nil || env3.Fake.Calls() != 1 {
		t.Errorf("off: calls %d err %v", env3.Fake.Calls(), err)
	}
}

// 9. A corrupt entry is a miss and is replaced.
func TestCacheCorruptEntry(t *testing.T) {
	env, _ := cacheEnv(t)
	dir := filepath.Join(cacheDir(env), "posts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20.json"), []byte(`{"v":1,"id":"20","shape":"read","payload":{tru`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir(env), "stats.json"), []byte(`garbage`), 0o600); err != nil {
		t.Fatal(err)
	}
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 1 || strings.Contains(env.Out.String(), "Cached copy") {
		t.Errorf("corrupt entry served: calls %d", env.Fake.Calls())
	}
	if e := entry(t, env, "20"); e["shape"] != "read" {
		t.Errorf("not replaced: %v", e)
	}
	if err := run(env, "read", "20"); err != nil || env.Fake.Calls() != 1 {
		t.Errorf("replaced entry not served: calls %d err %v", env.Fake.Calls(), err)
	}
}

// A cache that cannot be written never fails a command; --verbose says so
// once.
func TestCacheWriteFailureIsSilent(t *testing.T) {
	env, _ := cacheEnv(t)
	env.App.Opts.Verbose = true
	if err := os.WriteFile(cacheDir(env), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatalf("read failed because of the cache: %v", err)
	}
	pushMe(env)
	env.Fake.PushJSON(200, listJSON)
	if err := run(env, "bookmarks"); err != nil {
		t.Fatalf("bookmarks failed because of the cache: %v", err)
	}
	if n := strings.Count(env.ErrOut.String(), "post cache:"); n != 1 {
		t.Errorf("%d notes:\n%s", n, env.ErrOut.String())
	}
}

// 10. Eviction through the commands: a small bound keeps the most
// recently used posts.
func TestCacheEvictionBound(t *testing.T) {
	env, now := cacheEnv(t)
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "2")
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	*now = t0.Add(time.Minute)
	// A new process (App) per command: eviction runs once per process.
	env2 := apptest.NewApp(t, func(a *app.App) { a.Now = func() time.Time { return *now } })
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "2") // NewApp cleared it
	env2.App.Home = env.Home
	env2.Fake.PushJSON(200, pageJSON("", "1", "2", "3"))
	if err := run(env2, "search", "x"); err != nil {
		t.Fatal(err)
	}
	des, _ := os.ReadDir(filepath.Join(cacheDir(env), "posts"))
	var names []string
	for _, d := range des {
		names = append(names, d.Name())
	}
	// 20 is the least recently used; 1, 2, 3 share a time, so the lowest
	// id goes next.
	if strings.Join(names, ",") != "2.json,3.json" {
		t.Errorf("after eviction: %v", names)
	}
}

// 11. File and directory modes.
func TestCacheFileModes(t *testing.T) {
	env, _ := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{
		cacheDir(env):                                    0o700 | os.ModeDir,
		filepath.Join(cacheDir(env), "posts"):            0o700 | os.ModeDir,
		filepath.Join(cacheDir(env), "posts", "20.json"): 0o600,
		filepath.Join(cacheDir(env), "stats.json"):       0o600,
	} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s: %v, want %v", p, fi.Mode(), want)
		}
	}
}

// 12. A post that is not found (any longer) loses its entry.
func TestCacheNotFoundRemovesEntry(t *testing.T) {
	env, now := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	env.Fake.PushJSON(200, `{"errors":[{"detail":"Could not find tweet with id: [20]."}]}`)
	if e, ok := xerr.As(run(env, "read", "20", "--no-cache")); !ok || e.Status != 404 {
		t.Fatalf("err = %v", e)
	}
	if hasEntry(env, "20") {
		t.Error("entry kept after not found")
	}
	// An expired entry, then a 404 status.
	env.Fake.PushJSON(200, readJSON)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	*now = t0.Add(8 * 24 * time.Hour)
	env.Fake.PushError(&xerr.Error{Kind: xerr.KindAPI, Status: 404, Message: "Not Found"})
	if err := run(env, "read", "20"); xerr.ExitCode(err) != 5 {
		t.Fatalf("err = %v", err)
	}
	if hasEntry(env, "20") {
		t.Error("entry kept after 404")
	}
}

// 14. bookmarks --folder writes nothing, even if the API returned full
// objects there.
func TestCacheBookmarksFolderWritesNothing(t *testing.T) {
	for _, args := range [][]string{{"--folder", "f1"}, {"--folder", "f1", "--new"}} {
		env, _ := cacheEnv(t)
		pushMe(env)
		env.Fake.PushJSON(200, `{"data":[{"id":"7","text":"full","author_id":"12"},{"id":"8"}],"includes":{"users":[`+jack+`]}}`)
		if err := run(env, append([]string{"bookmarks"}, args...)...); err != nil {
			t.Fatal(err)
		}
		noCacheDir(t, env, strings.Join(args, " "))
	}
}

// List rendering is unchanged by the extra list fields: a post carrying
// conversation_id, attachments, article and a verified author renders as
// the same post without them.
func TestListRenderingIgnoresExtraFields(t *testing.T) {
	render := func(body string) string {
		env := apptest.NewApp(t)
		env.Fake.PushJSON(200, body)
		if err := run(env, "search", "x"); err != nil {
			t.Fatal(err)
		}
		return env.Out.String()
	}
	plain := render(`{"data":[{"id":"5","text":"hi","author_id":"9","created_at":"2026-12-05T14:03:00.000Z"}],"includes":{"users":[{"id":"9","username":"zed","name":"Zed"}]}}`)
	extra := render(`{"data":[{"id":"5","text":"hi","author_id":"9","created_at":"2026-12-05T14:03:00.000Z","conversation_id":"5","attachments":{"poll_ids":["1"]},"article":{"title":"T"}}],"includes":{"users":[{"id":"9","username":"zed","name":"Zed","verified":true}]}}`)
	if plain != extra {
		t.Errorf("list rendering changed:\n%s\n%s", plain, extra)
	}
}
