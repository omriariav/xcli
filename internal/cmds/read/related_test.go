package read

import (
	"fmt"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/render"
	"github.com/omriariav/xcli/internal/xerr"
)

const replyPage = `{"data":[
 {"id":"21","author_id":"13","created_at":"2026-01-01T01:02:00Z","public_metrics":{"like_count":7},"text":"hello\n## not a heading","referenced_posts":[{"type":"replied_to","id":"20"}]},
 {"id":"22","author_id":"12","text":"own reply"},
 {"id":"23","author_id":"14","text":"nested","referenced_tweets":[{"type":"replied_to","id":"21"}]}],
 "includes":{"users":[{"id":"13","username":"lee","public_metrics":{"followers_count":1234}},{"id":"14","username":"kim","public_metrics":{"followers_count":0}}]}}`

func TestReadRelated(t *testing.T) {
	env, _ := cacheEnv(t)
	env.Fake.PushJSON(200, readJSON)
	env.Fake.PushJSON(200, pageJSON("", "29"))
	env.Fake.PushJSON(200, replyPage)
	env.Fake.PushJSON(200, pageJSON("", "31"))
	if err := run(env, "read", "https://x.com/jack/status/20", "--quotes", "--thread", "--replies"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 4 {
		t.Fatalf("requests = %d", env.Fake.Calls())
	}
	r, q := env.Fake.Requests[2], env.Fake.Requests[3]
	if r.Path != "/2/tweets/search/recent" || r.Query.Get("query") != "conversation_id:20 is:reply -from:jack" || q.Path != "/2/tweets/20/quote_tweets" || q.Query.Has("query") {
		t.Fatalf("replies %s %v, quotes %s %v", r.Path, r.Query, q.Path, q.Query)
	}
	for _, req := range env.Fake.Requests[2:] {
		if req.Method != "GET" || req.Query.Get("expansions") != "author_id" || req.Query.Get("user.fields") != listUserFields+",public_metrics" || req.Query.Get("post.fields") != listPostFields || req.Query.Get("max_results") != "20" {
			t.Errorf("unexpected list request %s %v", req.Method, req.Query)
		}
	}
	out := env.Out.String()
	for _, s := range []string{"## Thread", "## Replies", "## Quotes", "@lee", "1,234 followers", "0 followers", "7 likes", "2026-01-01 01:02Z", "https://x.com/lee/status/21", "   > hello\n   > ## not a heading", "> nested", "older than 7 days", "https://x.com/zed/status/31"} {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in %s", s, out)
		}
	}
	if strings.Contains(out, "own reply") || strings.Index(out, "## Replies") > strings.Index(out, "## Quotes") {
		t.Errorf("wrong replies or order: %s", out)
	}
	if entry(t, env, "21")["source"] != "replies" || entry(t, env, "31")["source"] != "quotes" || hasEntry(env, "22") {
		t.Fatal("unexpected cached posts")
	}
	if strings.Contains(fmt.Sprint(entry(t, env, "21")), "followers_count") {
		t.Error("extra user metrics leaked into a cached read")
	}
	// The root is cached, the lists are live.
	env.Out.Reset()
	env.Fake.PushJSON(200, pageJSON(""))
	env.Fake.PushJSON(200, pageJSON(""))
	if err := run(env, "read", "20", "--replies", "--quotes"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 6 || env.Fake.Requests[4].Path != r.Path || env.Fake.Last().Path != q.Path || !strings.Contains(env.Out.String(), "Cached copy") || strings.Count(env.Out.String(), "_No posts._") != 2 {
		t.Fatalf("cached root: %s", env.Out.String())
	}
}

func TestReadDirectReplies(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, strings.Replace(readJSON, `"conversation_id":"20"`, `"conversation_id":"10","referenced_tweets":[{"type":"replied_to","id":"10"}]`, 1))
	env.Fake.PushJSON(200, replyPage)
	if err := run(env, "read", "20", "--replies"); err != nil {
		t.Fatal(err)
	}
	if q := env.Fake.Last().Query.Get("query"); q != "in_reply_to_tweet_id:20 -from:jack" {
		t.Fatalf("query = %s", q)
	}
	p := render.Obj(env.JSON(t), "replies")
	items := render.Posts(p)
	if len(items) != 1 || render.Str(items[0].(map[string]any), "id") != "21" || !strings.Contains(render.Str(render.Obj(p, "meta"), "coverage"), "7 days") {
		t.Fatalf("replies = %v", p)
	}
}

func TestReadRelatedPagination(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, readJSON)
	for _, prefix := range []string{"r", "q"} {
		env.Fake.PushJSON(200, pageJSON(prefix+"2", "31"))
		env.Fake.PushJSON(200, pageJSON(prefix+"3", "32", "33"))
	}
	if err := run(env, "read", "20", "--quotes", "--replies", "--limit", "2"); err != nil {
		t.Fatal(err)
	}
	m := env.JSON(t)
	if env.Fake.Calls() != 5 {
		t.Fatalf("calls = %d", env.Fake.Calls())
	}
	for i, name := range []string{"replies", "quotes"} {
		p := render.Obj(m, name)
		meta := render.Obj(p, "meta")
		if len(render.Posts(p)) != 2 || !render.Bool(meta, "more") || render.Str(meta, "next_token") != name[:1]+"3" || len(render.List(render.Obj(p, "includes"), "users")) != 1 {
			t.Errorf("%s: %v", name, p)
		}
		first, second := env.Fake.Requests[1+2*i], env.Fake.Requests[2+2*i]
		if first.Query.Get("max_results") != "10" || first.Query.Has("pagination_token") || second.Query.Get("pagination_token") != name[:1]+"2" || first.Path != second.Path {
			t.Errorf("pages: %v %v", first.Query, second.Query)
		}
	}
}

func TestReadRelatedCompleteness(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, readJSON)
	env.Fake.PushJSON(200, pageJSON("", "21", "22")) // trimmed locally, no next_token
	env.Fake.PushJSON(200, `{"data":[{"id":"30","text":"quote"}],"errors":[{"detail":"unavailable author"}],"meta":{"next_token":"next"}}`)
	if err := run(env, "read", "20", "--replies", "--quotes", "--limit", "1"); err != nil {
		t.Fatal(err)
	}
	out := env.Out.String()
	if strings.Count(out, "More results") != 2 || strings.Contains(out, "text 22") || !strings.Contains(out, "unavailable author") || strings.Contains(out, "--pagination-token") || env.Fake.Calls() != 3 {
		t.Errorf("incomplete list: %s", out)
	}
}

func TestReadRelatedDryRunAndLimits(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	if err := run(env, "read", "20", "--replies", "--quotes"); err != app.ErrDryRun || env.Fake.Calls() != 0 || !strings.Contains(env.Out.String(), "/2/tweets/20") {
		t.Fatalf("dry run: %v %s", err, env.Out.String())
	}
	noCacheDir(t, env, "dry-run")
	for _, n := range []string{"0", "1001"} {
		if err := run(env, "read", "20", "--quotes", "--limit", n); xerr.ExitCode(err) != 2 || env.Fake.Calls() != 0 {
			t.Fatalf("limit %s: %v", n, err)
		}
	}
}

func TestReadRelatedMissingDetails(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"20","author_id":"12","conversation_id":"10"}}`)
	env.Fake.PushJSON(200, `{"data":[
		{"id":"21","author_id":"12","text":"own reply","referenced_posts":[{"type":"replied_to","id":"20"}]},
		{"id":"22","author_id":"13","text":"no parent"},
		{"id":"23","author_id":"14","text":"direct","referenced_tweets":[{"type":"replied_to","id":"20"}]}]}`)
	if err := run(env, "read", "20", "--replies"); err != nil {
		t.Fatal(err)
	}
	out := env.Out.String()
	if env.Fake.Last().Query.Get("query") != "in_reply_to_tweet_id:20" || strings.Contains(out, "own reply") || strings.Contains(out, "no parent") ||
		!strings.Contains(out, "> direct") || !strings.Contains(out, "omitted") {
		t.Fatalf("missing author expansion or parent ID: %s", out)
	}
	env.Out.Reset()
	env.Fake.PushJSON(200, `{"data":{"id":"50","text":"missing author"}}`)
	env.Fake.PushJSON(200, pageJSON("", "51"))
	if err := run(env, "read", "50", "--replies", "--quotes"); err != nil {
		t.Fatal(err)
	}
	if env.Fake.Calls() != 4 || env.Fake.Last().Path != "/2/tweets/50/quote_tweets" || !strings.Contains(env.Out.String(), "search skipped") {
		t.Fatalf("unavailable author: %s", env.Out.String())
	}
}

func TestReadRelatedLastPage(t *testing.T) {
	env := apptest.NewApp(t, func(a *app.App) { a.Opts.JSON = true })
	env.Fake.PushJSON(200, readJSON)
	var ids []string
	for i := 100; i < 200; i++ {
		ids = append(ids, fmt.Sprint(i))
	}
	env.Fake.PushJSON(200, pageJSON("again", ids...))
	env.Fake.PushJSON(200, pageJSON("", "200", "201"))
	if err := run(env, "read", "20", "--quotes", "--limit", "101"); err != nil {
		t.Fatal(err)
	}
	p := render.Obj(env.JSON(t), "quotes")
	if env.Fake.Calls() != 3 || env.Fake.Requests[1].Query.Get("max_results") != "100" || env.Fake.Last().Query.Get("max_results") != "10" ||
		len(render.Posts(p)) != 101 || !render.Bool(render.Obj(p, "meta"), "more") || hasEntry(env, "201") {
		t.Fatalf("wrong page sizes, truncation or cache: %v", p["meta"])
	}
}
