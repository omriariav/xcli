package read

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

func run(env *apptest.Env, args ...string) error {
	root := &cobra.Command{Use: "xcli", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(Commands(env.App)...)
	root.SetArgs(args)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	return root.ExecuteContext(context.Background())
}

func pushMe(env *apptest.Env) {
	env.Fake.PushJSON(200, `{"data":{"id":"42","username":"me","name":"Me"}}`)
}

// pageJSON builds a page of posts by author 9 with an optional next token.
func pageJSON(next string, ids ...string) string {
	var items []string
	for _, id := range ids {
		items = append(items, fmt.Sprintf(`{"id":%q,"text":"text %s","author_id":"9"}`, id, id))
	}
	meta := fmt.Sprintf(`"meta":{"result_count":%d`, len(ids))
	if next != "" {
		meta += fmt.Sprintf(`,"next_token":%q`, next)
	}
	meta += "}"
	return `{"data":[` + strings.Join(items, ",") + `],"includes":{"users":[{"id":"9","username":"zed","name":"Zed"}]},` + meta + `}`
}

func seenIDs(t *testing.T, env *apptest.Env, key string) ([]string, bool) {
	t.Helper()
	var s []string
	ok := env.App.State().Get(key, &s)
	return s, ok
}

func TestReadQueryAndOutput(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"20","text":"just setting up my twttr","author_id":"12","created_at":"2006-03-21T20:50:14.000Z","conversation_id":"20"},
	 "includes":{"users":[{"id":"12","username":"jack","name":"jack"}]}}`)
	if err := run(env, "read", "https://x.com/jack/status/20"); err != nil {
		t.Fatal(err)
	}
	r := env.Fake.Last()
	if r.Path != "/2/tweets/20" || r.Method != "GET" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	for k, want := range map[string]string{
		"post.fields":  readPostFields,
		"expansions":   readExpansions,
		"user.fields":  readUserFields,
		"media.fields": readMediaFields,
	} {
		if got := r.Query.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	out := env.Out.String()
	for _, s := range []string{"# Tweet by jack (@jack)", "**URL:** https://x.com/jack/status/20", "> just setting up my twttr"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in:\n%s", s, out)
		}
	}
}

func TestReadJSONIsRaw(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, `{"data":{"id":"20","text":"x","edit_history_tweet_ids":["20"],"note_tweet":{"text":"n"}}}`)
	if err := run(env, "read", "20"); err != nil {
		t.Fatal(err)
	}
	m := env.JSON(t)
	d := m["data"].(map[string]any)
	if _, ok := d["note_tweet"]; !ok || d["id"] != "20" {
		t.Errorf("payload was reshaped: %v", m)
	}
}

func TestReadErrors(t *testing.T) {
	env := apptest.NewApp(t)
	if err := run(env, "read", "not a post"); xerr.ExitCode(err) != 2 {
		t.Errorf("bad ref exit = %d (%v)", xerr.ExitCode(err), err)
	}
	if env.Fake.Calls() != 0 {
		t.Error("request sent for a bad ref")
	}
	env.Fake.PushJSON(200, `{"errors":[{"detail":"Could not find tweet with id: [5]."}]}`)
	err := run(env, "read", "5")
	e, ok := xerr.As(err)
	if !ok || e.Status != 404 || !strings.Contains(e.Message, "Could not find") {
		t.Errorf("not found error = %v", err)
	}
	if err := run(env, "read"); xerr.ExitCode(err) != 2 {
		t.Errorf("no arg exit = %d", xerr.ExitCode(err))
	}
}

func TestReadDryRun(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	err := run(env, "read", "20", "--thread")
	if err != app.ErrDryRun {
		t.Fatalf("err = %v", err)
	}
	if env.Fake.Calls() != 0 || !strings.Contains(env.Out.String(), "/2/tweets/20") {
		t.Errorf("calls=%d out=%s", env.Fake.Calls(), env.Out.String())
	}
}

func TestReadThread(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"102","text":"two","author_id":"1","conversation_id":"100"},"includes":{"users":[{"id":"1","username":"alice","name":"Alice"}]}}`)
	env.Fake.PushJSON(200, `{"data":[
	 {"id":"103","text":"three","author_id":"1"},{"id":"102","text":"two","author_id":"1"},{"id":"100","text":"one","author_id":"1"}],
	 "includes":{"users":[{"id":"1","username":"alice"}]},"meta":{"result_count":3}}`)
	if err := run(env, "read", "102", "--thread"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 2 {
		t.Fatalf("calls = %d", env.Fake.Calls())
	}
	r := env.Fake.Last()
	if r.Path != "/2/tweets/search/recent" || r.Query.Get("query") != "conversation_id:100 from:alice" || r.Query.Get("max_results") != "21" {
		t.Errorf("thread request %s %v", r.Path, r.Query)
	}
	out := env.Out.String()
	i1, i3 := strings.Index(out, "> one"), strings.Index(out, "> three")
	if i1 < 0 || i3 < 0 || i1 > i3 {
		t.Errorf("thread not oldest first:\n%s", out)
	}
	if strings.Count(out, "> two") != 1 {
		t.Errorf("the post read must not repeat in the thread:\n%s", out)
	}
	if !strings.Contains(out, "only the last 7 days") {
		t.Errorf("missing 7-day note:\n%s", out)
	}
}

func TestReadThreadJSON(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, `{"data":{"id":"1","text":"a","author_id":"1"},"includes":{"users":[{"id":"1","username":"alice"}]}}`)
	env.Fake.PushJSON(200, `{"data":[{"id":"1","text":"a"}]}`)
	if err := run(env, "read", "1", "--thread"); err != nil {
		t.Fatal(err)
	}
	if _, ok := env.JSON(t)["thread"]; !ok {
		t.Error("no thread key in --json output")
	}
}

func TestLists(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		me     bool
		path   string
		extra  map[string]string
		title  string
		maxRes string
	}{
		{"home timeline", []string{"timeline", "--limit", "10", "--exclude", "replies,retweets", "--since-id", "55"}, true,
			"/2/users/42/timelines/reverse_chronological", map[string]string{"exclude": "replies,retweets", "since_id": "55"}, "# Home timeline (1)", "10"},
		{"user posts", []string{"timeline", "--user", "77", "--limit", "3"}, false,
			"/2/users/77/tweets", nil, "# Posts by user 77 (1)", "5"},
		{"mentions", []string{"mentions", "--since-id", "9"}, true,
			"/2/users/42/mentions", map[string]string{"since_id": "9"}, "# Mentions (1)", "20"},
		{"likes", []string{"likes", "--user", "77"}, false,
			"/2/users/77/liked_tweets", nil, "# Likes by user 77 (1)", "20"},
		{"search", []string{"search", "from:jack -is:retweet", "--sort", "relevancy", "--since", "2026-12-01", "--until", "2026-12-02T10:00:00Z"}, false,
			"/2/tweets/search/recent", map[string]string{"query": "from:jack -is:retweet", "sort_order": "relevancy", "start_time": "2026-12-01T00:00:00Z", "end_time": "2026-12-02T10:00:00Z"}, "# Search: from:jack -is:retweet (1)", "10"},
		{"archive search", []string{"search", "go", "--archive", "--limit", "50"}, false,
			"/2/tweets/search/all", map[string]string{"query": "go"}, "# Search: go (1)", "50"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := apptest.NewApp(t)
			if tt.me {
				pushMe(env)
			}
			env.Fake.PushJSON(200, pageJSON("", "5"))
			if err := run(env, tt.args...); err != nil {
				t.Fatal(err)
			}
			r := env.Fake.Last()
			if r.Path != tt.path {
				t.Errorf("path = %s, want %s", r.Path, tt.path)
			}
			if r.Query.Get("max_results") != tt.maxRes {
				t.Errorf("max_results = %q, want %s", r.Query.Get("max_results"), tt.maxRes)
			}
			for k, v := range tt.extra {
				if r.Query.Get(k) != v {
					t.Errorf("%s = %q, want %q", k, r.Query.Get(k), v)
				}
			}
			if r.Query.Get("post.fields") != listPostFields || r.Query.Get("expansions") != listExpansions || r.Query.Get("user.fields") != listUserFields {
				t.Errorf("fields = %v", r.Query)
			}
			out := env.Out.String()
			if !strings.HasPrefix(out, tt.title+"\n") || !strings.Contains(out, "1. @zed") {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

func TestListFetchesOnlyNeededPages(t *testing.T) {
	env := apptest.NewApp(t)
	pushMe(env)
	env.Fake.PushJSON(200, pageJSON("tok", "1", "2", "3", "4", "5"))
	if err := run(env, "mentions", "--limit", "5"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 2 { // getUsersMe + one page
		t.Errorf("calls = %d", env.Fake.Calls())
	}
	if !strings.Contains(env.Out.String(), "--pagination-token tok") {
		t.Errorf("no continuation hint:\n%s", env.Out.String())
	}
}

// The next-page token is announced once: in the markdown footer, or (with
// --json, which has no footer) by Paginate's stderr note.
func TestNextTokenAnnouncedOnce(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		json bool
	}{
		{"mentions", []string{"mentions", "--limit", "2"}, false},
		{"mentions --json", []string{"mentions", "--limit", "2"}, true},
		{"bookmarks", []string{"bookmarks", "--limit", "2"}, false},
		{"bookmarks --json", []string{"bookmarks", "--limit", "2"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := apptest.NewApp(t)
			env.App.Opts.JSON = tc.json
			pushMe(env)
			env.Fake.PushJSON(200, pageJSON("tok", "1", "2"))
			if err := run(env, tc.args...); err != nil {
				t.Fatal(err)
			}
			note := strings.Contains(env.ErrOut.String(), "tok")
			footer := strings.Contains(env.Out.String(), "--pagination-token tok")
			if tc.json {
				var m map[string]any
				if err := json.Unmarshal(env.Out.Bytes(), &m); err != nil || m["meta"].(map[string]any)["next_token"] != "tok" {
					t.Errorf("json payload lost meta.next_token: %v %s", err, env.Out.String())
				}
				if !note {
					t.Errorf("--json: no stderr note: %q", env.ErrOut.String())
				}
			} else if !footer || note {
				t.Errorf("markdown: footer=%v stderr note=%v (%q)", footer, note, env.ErrOut.String())
			}
		})
	}
}

func TestListUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"timeline", "--exclude", "likes"},
		{"timeline", "--limit", "0"},
		{"search"},
		{"search", "x", "--sort", "newest"},
		{"search", "x", "--since", "yesterday"},
		{"mentions", "extra"},
	} {
		env := apptest.NewApp(t)
		if err := run(env, args...); xerr.ExitCode(err) != 2 {
			t.Errorf("%v: exit %d (%v)", args, xerr.ExitCode(err), err)
		}
		if env.Fake.Calls() != 0 {
			t.Errorf("%v: request sent", args)
		}
	}
}

func TestListJSONIsMergedPayload(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, pageJSON("", "1", "2"))
	if err := run(env, "search", "x"); err != nil {
		t.Fatal(err)
	}
	m := env.JSON(t)
	if len(m["data"].([]any)) != 2 || m["meta"].(map[string]any)["pages"] == nil {
		t.Errorf("payload = %v", m)
	}
}

func TestUser(t *testing.T) {
	tests := []struct {
		arg, path string
	}{
		{"@jack", "/2/users/by/username/jack"},
		{"jack", "/2/users/by/username/jack"},
		{"12", "/2/users/12"},
		{"me", "/2/users/me"},
	}
	for _, tt := range tests {
		env := apptest.NewApp(t)
		env.Fake.PushJSON(200, `{"data":{"id":"12","name":"jack","username":"jack","public_metrics":{"followers_count":5}}}`)
		if err := run(env, "user", tt.arg); err != nil {
			t.Fatal(err)
		}
		r := env.Fake.Last()
		if r.Path != tt.path || r.Query.Get("user.fields") != profileUserFields {
			t.Errorf("%s: %s %v", tt.arg, r.Path, r.Query)
		}
		if !strings.Contains(env.Out.String(), "# jack (@jack)") || !strings.Contains(env.Out.String(), "5 followers") {
			t.Errorf("%s output:\n%s", tt.arg, env.Out.String())
		}
	}
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"errors":[{"detail":"Could not find user with username: [zzz]."}]}`)
	if e, ok := xerr.As(run(env, "user", "zzz")); !ok || e.Status != 404 {
		t.Errorf("not found: %v", e)
	}
	if err := run(env, "user", "bad handle!"); xerr.ExitCode(err) != 2 {
		t.Errorf("bad ref exit %d", xerr.ExitCode(err))
	}
}

func TestWhoamiRefreshesCache(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"42","name":"Me","username":"meh"}}`)
	if err := run(env, "whoami"); err != nil {
		t.Fatal(err)
	}
	if got := env.Out.String(); got != "**@meh** · Me · id 42\n" {
		t.Errorf("out = %q", got)
	}
	before := env.Fake.Calls()
	id, name, err := env.App.Me(context.Background())
	if err != nil || id != "42" || name != "meh" || env.Fake.Calls() != before {
		t.Errorf("Me = %s %s %v, calls %d -> %d (cache not refreshed)", id, name, err, before, env.Fake.Calls())
	}
	// A second whoami must call the API again (it bypasses the cache).
	env.Fake.PushJSON(200, `{"data":{"id":"42","name":"Me","username":"renamed"}}`)
	if err := run(env, "whoami"); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := env.App.Me(context.Background()); n != "renamed" {
		t.Errorf("cache after refresh = %q", n)
	}
}

func TestBookmarksPlain(t *testing.T) {
	env := apptest.NewApp(t)
	pushMe(env)
	env.Fake.PushJSON(200, pageJSON("", "1", "2"))
	if err := run(env, "bookmarks", "--limit", "5"); err != nil {
		t.Fatal(err)
	}
	r := env.Fake.Last()
	if r.Path != "/2/users/42/bookmarks" || r.Query.Get("max_results") != "5" || r.Query.Get("post.fields") != listPostFields {
		t.Errorf("request %s %v", r.Path, r.Query)
	}
	if _, ok := seenIDs(t, env, seenKey); ok {
		t.Error("plain bookmarks must not touch the seen set")
	}
	if err := run(env, "bookmarks", "--peek"); xerr.ExitCode(err) != 2 {
		t.Errorf("--peek alone exit %d", xerr.ExitCode(err))
	}
	if err := run(env, "bookmarks", "--new", "--pagination-token", "x"); xerr.ExitCode(err) != 2 {
		t.Errorf("--new with token exit %d", xerr.ExitCode(err))
	}
}

func TestBookmarksFolder(t *testing.T) {
	env := apptest.NewApp(t)
	pushMe(env)
	env.Fake.PushJSON(200, `{"data":[{"id":"7"},{"id":"8"}]}`)
	if err := run(env, "bookmarks", "--folder", "f1", "--limit", "5"); err != nil {
		t.Fatal(err)
	}
	r := env.Fake.Last()
	if r.Path != "/2/users/42/bookmarks/folders/f1" || r.Query.Get("post.fields") != "" || r.Query.Get("expansions") != "" {
		t.Errorf("folder request %s %v", r.Path, r.Query)
	}
	if !strings.Contains(env.Out.String(), "1. post 7\n   https://x.com/i/status/7") {
		t.Errorf("out:\n%s", env.Out.String())
	}
}

func TestBookmarksNew(t *testing.T) {
	type step struct {
		pages   []string // replies after getUsersMe
		args    []string
		seen    []string // state before; nil = no state
		want    []string // ids shown, in order
		after   []string // state after
		calls   int      // page requests
		contain string
	}
	tests := []struct {
		name string
		step step
	}{
		{"first run records baseline", step{pages: []string{pageJSON("", "c", "b", "a")}, args: []string{"--limit", "3"},
			want: []string{"c", "b", "a"}, after: []string{"c", "b", "a"}, calls: 1, contain: "First --new run"}},
		{"first run peek records nothing", step{pages: []string{pageJSON("", "c")}, args: []string{"--peek"},
			want: []string{"c"}, after: nil, calls: 1, contain: "nothing recorded"}},
		{"nothing new", step{pages: []string{pageJSON("t", "c", "b")}, seen: []string{"c", "b", "a"},
			want: nil, after: []string{"c", "b", "a"}, calls: 1, contain: "nothing new"}},
		{"some new", step{pages: []string{pageJSON("t", "n2", "n1", "c", "b")}, seen: []string{"c", "b", "a"},
			want: []string{"n2", "n1"}, after: []string{"n2", "n1", "c", "b", "a"}, calls: 1, contain: "2 new"}},
		{"seen bookmark removed", step{pages: []string{pageJSON("t", "n1", "b", "a")}, seen: []string{"c", "b", "a"},
			want: []string{"n1"}, after: []string{"n1", "c", "b", "a"}, calls: 1}},
		{"peek leaves state", step{pages: []string{pageJSON("t", "n1", "c")}, args: []string{"--peek"}, seen: []string{"c"},
			want: []string{"n1"}, after: []string{"c"}, calls: 1, contain: "--peek"}},
		{"more than one page", step{pages: []string{
			pageJSON("p2", "n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9", "n10"),
			pageJSON("p3", "n11", "n12", "c", "b")}, args: []string{"--limit", "30"}, seen: []string{"c", "b"},
			want:  []string{"n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9", "n10", "n11", "n12"},
			after: []string{"n1", "n2", "n3", "n4", "n5", "n6", "n7", "n8", "n9", "n10", "n11", "n12", "c", "b"}, calls: 2}},
		{"limit reached before a seen id", step{pages: []string{pageJSON("p2", "n1", "n2", "n3")}, args: []string{"--limit", "3"}, seen: []string{"c"},
			want: []string{"n1", "n2", "n3"}, after: []string{"c"}, calls: 1, contain: "State NOT updated"}},
		{"page larger than limit", step{pages: []string{pageJSON("", "n1", "n2", "n3", "c")}, args: []string{"--limit", "2"}, seen: []string{"c"},
			want: []string{"n1", "n2"}, after: []string{"c"}, calls: 1, contain: "State NOT updated"}},
		{"every seen bookmark removed, end of list", step{pages: []string{pageJSON("", "n1", "n2")}, seen: []string{"gone"},
			want: []string{"n1", "n2"}, after: []string{"n1", "n2", "gone"}, calls: 1}},
		{"empty baseline", step{pages: []string{pageJSON("", "n1")}, seen: []string{},
			want: []string{"n1"}, after: []string{"n1"}, calls: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := tt.step
			env := apptest.NewApp(t)
			if s.seen != nil {
				if err := env.App.State().Set(seenKey, s.seen); err != nil {
					t.Fatal(err)
				}
			}
			pushMe(env)
			for _, p := range s.pages {
				env.Fake.PushJSON(200, p)
			}
			if err := run(env, append([]string{"bookmarks", "--new"}, s.args...)...); err != nil {
				t.Fatal(err)
			}
			if got := env.Fake.Calls() - 1; got != s.calls {
				t.Errorf("page requests = %d, want %d", got, s.calls)
			}
			out := env.Out.String()
			for _, id := range s.want {
				if !strings.Contains(out, "https://x.com/zed/status/"+id+"\n") {
					t.Errorf("%s not shown:\n%s", id, out)
				}
			}
			if n := strings.Count(out, "https://x.com/zed/status/"); n != len(s.want) {
				t.Errorf("shown %d posts, want %d:\n%s", n, len(s.want), out)
			}
			if s.contain != "" && !strings.Contains(out, s.contain) {
				t.Errorf("missing %q:\n%s", s.contain, out)
			}
			got, ok := seenIDs(t, env, seenKey)
			if s.after == nil {
				if ok {
					t.Errorf("state written: %v", got)
				}
			} else if strings.Join(got, ",") != strings.Join(s.after, ",") {
				t.Errorf("state = %v, want %v", got, s.after)
			}
			first := env.Fake.Requests[1]
			wantSize := "10"
			if len(s.args) == 2 && s.args[0] == "--limit" && s.seen != nil {
				if n := s.args[1]; n == "2" || n == "3" {
					wantSize = n
				}
			}
			if s.seen != nil && first.Query.Get("max_results") != wantSize {
				t.Errorf("page size = %q, want %s", first.Query.Get("max_results"), wantSize)
			}
			if s.calls == 2 && env.Fake.Requests[2].Query.Get("pagination_token") != "p2" {
				t.Errorf("second page token = %q", env.Fake.Requests[2].Query.Get("pagination_token"))
			}
		})
	}
}

func TestBookmarksNewJSONAndCap(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	if err := env.App.State().Set(seenKey, []string{"c"}); err != nil {
		t.Fatal(err)
	}
	pushMe(env)
	env.Fake.PushJSON(200, pageJSON("", "n1", "c"))
	if err := run(env, "bookmarks", "--new"); err != nil {
		t.Fatal(err)
	}
	m := env.JSON(t)
	if len(m["data"].([]any)) != 1 || m["includes"].(map[string]any)["users"] == nil || m["meta"].(map[string]any)["new"] != true {
		t.Errorf("payload = %v", m)
	}

	big := make([]string, 0, 600)
	for i := 0; i < 600; i++ {
		big = append(big, fmt.Sprint("old", i))
	}
	if got := mergeSeen([]string{"n"}, big); len(got) != seenCap || got[0] != "n" {
		t.Errorf("cap: len %d first %s", len(got), got[0])
	}
	if got := mergeSeen(nil, nil); got == nil {
		t.Error("mergeSeen must not return nil")
	}
}

func TestBookmarksNewFolderUsesOwnKey(t *testing.T) {
	env := apptest.NewApp(t)
	pushMe(env)
	env.Fake.PushJSON(200, `{"data":[{"id":"7"}]}`)
	if err := run(env, "bookmarks", "--new", "--folder", "f1"); err != nil {
		t.Fatal(err)
	}
	if got, ok := seenIDs(t, env, seenKey+".f1"); !ok || len(got) != 1 {
		t.Errorf("folder state = %v %v", got, ok)
	}
	if _, ok := seenIDs(t, env, seenKey); ok {
		t.Error("folder run touched the main seen set")
	}
}

func TestBookmarksNewDryRun(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	_ = env.App.State().Set(seenKey, []string{"c"})
	err := run(env, "bookmarks", "--new")
	if err != app.ErrDryRun || env.Fake.Calls() != 0 {
		t.Errorf("err=%v calls=%d", err, env.Fake.Calls())
	}
	var s []string
	env.App.State().Get(seenKey, &s)
	if len(s) != 1 {
		t.Errorf("state changed: %v", s)
	}
}

func TestEveryCommandDryRunSendsNothing(t *testing.T) {
	for _, args := range [][]string{
		{"read", "20"}, {"timeline"}, {"timeline", "--user", "@jack"}, {"mentions"}, {"search", "x"},
		{"search", "x", "--archive"}, {"user", "@jack"}, {"whoami"}, {"bookmarks"}, {"likes"},
	} {
		env := apptest.NewApp(t, apptest.WithDryRun())
		if err := run(env, args...); err != app.ErrDryRun {
			t.Errorf("%v: err = %v", args, err)
		}
		if env.Fake.Calls() != 0 {
			t.Errorf("%v: %d requests in a dry run", args, env.Fake.Calls())
		}
		var v map[string]any
		if json.Unmarshal(env.Out.Bytes(), &v) != nil || v["dry_run"] != true {
			t.Errorf("%v: no preview: %s", args, env.Out.String())
		}
	}
}

func TestRepostFooterInLists(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"2","text":"RT @c: cut…","author_id":"9","referenced_posts":[{"type":"reposted","id":"70"}]}],"includes":{"users":[{"id":"9","username":"zed"}]}}`)
	if err := run(env, "search", "x"); err != nil {
		t.Fatal(err)
	}
	out := env.Out.String()
	if !strings.Contains(out, "[repost]") || !strings.Contains(out, "xcli read <id>") {
		t.Errorf("out:\n%s", out)
	}
	if got := env.Fake.Last().Query.Get("expansions"); got != listExpansions || strings.Contains(got, "referenced") {
		t.Errorf("lists must not expand referenced posts: %q", got)
	}
}

func TestReadExpansionsIncludeRefAuthors(t *testing.T) {
	if readExpansions != "author_id,referenced_posts.id,referenced_posts.id.author_id,in_reply_to_user_id,attachments.media_keys" {
		t.Errorf("readExpansions = %q", readExpansions)
	}
}
