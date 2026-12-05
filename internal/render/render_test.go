package render

import (
	"encoding/json"
	"strings"
	"testing"
)

// decode mimics app.Decode: numbers stay json.Number.
func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// tweetPayload builds the same post in the two key spellings X answers
// with, depending on whether post.fields or tweet.fields was sent.
func tweetPayload(t *testing.T, legacy bool) map[string]any {
	note, refs, posts, rt := "note_post", "referenced_posts", "posts", "reposted"
	if legacy {
		note, refs, posts, rt = "note_tweet", "referenced_tweets", "tweets", "retweeted"
	}
	return decode(t, `{
	 "data": {"id":"100","text":"short...","author_id":"1","created_at":"2026-12-05T10:00:00.000Z",
	   "`+note+`":{"text":"the long body https://t.co/aaa","entities":{"urls":[{"url":"https://t.co/aaa","expanded_url":"https://example.com/x"}]}},
	   "public_metrics":{"like_count":12,"retweet_count":3,"reply_count":1,"quote_count":0},
	   "`+refs+`":[{"type":"replied_to","id":"90"},{"type":"quoted","id":"80"},{"type":"`+rt+`","id":"70"}],
	   "in_reply_to_user_id":"2",
	   "attachments":{"media_keys":["m1","m2","m3"]}},
	 "includes": {"users":[{"id":"1","username":"alice","name":"Alice"},{"id":"2","username":"bob","name":"Bob"},{"id":"3","username":"carol","name":"Carol"}],
	   "`+posts+`":[{"id":"90","text":"parent text","author_id":"2"},{"id":"80","text":"quoted\nsecond line","author_id":"3"}],
	   "media":[{"media_key":"m1","type":"photo","url":"https://pbs/1.jpg","alt_text":"a cat"},{"media_key":"m2","type":"video","preview_image_url":"https://pbs/2.jpg"}]}}`)
}

func TestPostBothSpellings(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "post names"
		if legacy {
			name = "tweet names"
		}
		t.Run(name, func(t *testing.T) {
			p := tweetPayload(t, legacy)
			got := Post(p["data"].(map[string]any), NewIndex(p))
			want := `# Tweet by Alice (@alice)

**URL:** https://x.com/alice/status/100
**Posted:** 2026-12-05T10:00:00.000Z
**Metrics:** 12 likes · 3 reposts · 1 replies · 0 quotes

## Text

> the long body https://example.com/x

## Replying to @bob

**URL:** https://x.com/bob/status/90

> parent text

## Quoting @carol

**URL:** https://x.com/carol/status/80

> quoted
> second line

## Reposting post 70

**URL:** https://x.com/i/status/70

## Media

- photo: https://pbs/1.jpg — alt: a cat
- video: https://pbs/2.jpg
`
			if got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestPostRepostAuthor(t *testing.T) {
	p := decode(t, `{"data":{"id":"1","text":"RT @carol: cut…","author_id":"1","referenced_posts":[{"type":"reposted","id":"70"}]},
	 "includes":{"users":[{"id":"1","username":"alice","name":"Alice"},{"id":"3","username":"carol","name":"Carol"}],
	  "posts":[{"id":"70","text":"the full original","author_id":"3"}]}}`)
	got := Post(p["data"].(map[string]any), NewIndex(p))
	for _, s := range []string{"## Reposting @carol", "**URL:** https://x.com/carol/status/70", "> the full original"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in:\n%s", s, got)
		}
	}
	// Author absent from includes (deleted or protected account).
	delete(p["includes"].(map[string]any), "users")
	p["includes"].(map[string]any)["users"] = []any{map[string]any{"id": "1", "username": "alice", "name": "Alice"}}
	got = Post(p["data"].(map[string]any), NewIndex(p))
	for _, s := range []string{"## Reposting post 70", "**URL:** https://x.com/i/status/70", "> the full original"} {
		if !strings.Contains(got, s) {
			t.Errorf("fallback missing %q in:\n%s", s, got)
		}
	}
}

func TestRepostTagInList(t *testing.T) {
	for _, typ := range []string{"reposted", "retweeted"} {
		p := decode(t, `{"data":[{"id":"2","text":"RT @c: cut…","author_id":"1","referenced_posts":[{"type":"`+typ+`","id":"70"}]}],"includes":{"users":[{"id":"1","username":"a"}]}}`)
		if got := PostList(Posts(p), NewIndex(p), ListOptions{}); !strings.Contains(got, "· [repost]") {
			t.Errorf("%s: no [repost] tag:\n%s", typ, got)
		}
	}
}

func TestPostArticle(t *testing.T) {
	base := func(extra string) map[string]any {
		return decode(t, `{"data":{"id":"5","text":"https://t.co/zz","author_id":"1","article":{"title":"Big Idea"},`+extra+`},
		 "includes":{"users":[{"id":"1","username":"alice","name":"Alice"}]}}`)
	}
	tests := []struct {
		name  string
		extra string
		has   []string
		not   []string
	}{
		{"url, no body", `"entities":{"urls":[{"url":"https://t.co/zz","expanded_url":"https://x.com/i/article/999"}]}`,
			[]string{"# Article by Alice (@alice)", "**Article URL:** https://x.com/i/article/999", "## Article: Big Idea", "Open the Article URL above", "### Wrapping tweet text", "> https://t.co/zz"},
			[]string{"does not include the article's expanded URL"}},
		{"no url, no body", `"created_at":"2026-12-05T10:00:00Z"`,
			[]string{"## Article: Big Idea", "does not include the article's expanded URL", "https://x.com/alice/status/5 on the web"},
			[]string{"**Article URL:**"}},
		{"body present", `"note_post":{"text":"full article body"}`,
			[]string{"## Article: Big Idea", "full article body"},
			[]string{"not exposed"}},
		{"legacy note", `"note_tweet":{"text":"legacy body"}`,
			[]string{"legacy body"}, []string{"not exposed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := base(tt.extra)
			got := Post(p["data"].(map[string]any), NewIndex(p))
			for _, s := range tt.has {
				if !strings.Contains(got, s) {
					t.Errorf("missing %q in:\n%s", s, got)
				}
			}
			for _, s := range tt.not {
				if strings.Contains(got, s) {
					t.Errorf("unexpected %q in:\n%s", s, got)
				}
			}
		})
	}
}

func TestPostUnknownAuthor(t *testing.T) {
	p := decode(t, `{"data":{"id":"7","text":"hi"}}`)
	got := Post(p["data"].(map[string]any), nil)
	for _, s := range []string{"# Tweet by unknown (@unknown)", "**URL:** https://x.com/i/status/7", "> hi"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in:\n%s", s, got)
		}
	}
	if strings.Contains(got, "**Metrics:**") || strings.Contains(got, "**Posted:**") {
		t.Errorf("absent fields must not render:\n%s", got)
	}
}

func TestPostList(t *testing.T) {
	long := strings.Repeat("x", 50)
	for _, legacy := range []bool{false, true} {
		refs := "referenced_posts"
		if legacy {
			refs = "referenced_tweets"
		}
		p := decode(t, `{"data":[
		 {"id":"2","text":"reply text\nline2","author_id":"1","created_at":"2026-12-05T10:00:00.000Z","public_metrics":{"like_count":1,"retweet_count":0,"reply_count":0,"quote_count":0},"`+refs+`":[{"type":"replied_to","id":"1"}]},
		 {"id":"3","text":"`+long+` https://t.co/q","author_id":"9","entities":{"urls":[{"url":"https://t.co/q","expanded_url":"https://e.com"}]}}],
		 "includes":{"users":[{"id":"1","username":"alice"}]}}`)
		got := PostList(Posts(p), NewIndex(p), ListOptions{MaxText: 55})
		want := "1. @alice · 2026-12-05 10:00Z · [reply] · 1 likes · 0 reposts · 0 replies · 0 quotes\n" +
			"   > reply text\n   > line2\n" +
			"   https://x.com/alice/status/2\n" +
			"2. post 3\n" +
			"   > " + long + " http…\n" +
			"   https://x.com/i/status/3\n"
		if got != want {
			t.Errorf("legacy=%v got:\n%s\nwant:\n%s", legacy, got, want)
		}
	}
	if got := PostList(nil, nil, ListOptions{}); got != "_No posts._\n" {
		t.Errorf("empty list = %q", got)
	}
	ids := decode(t, `{"data":[{"id":"11"},{"id":"12"}]}`)
	if got := PostList(Posts(ids), NewIndex(ids), ListOptions{}); got != "1. post 11\n   https://x.com/i/status/11\n2. post 12\n   https://x.com/i/status/12\n" {
		t.Errorf("id-only list = %q", got)
	}
}

func TestIncludedPostsEitherKey(t *testing.T) {
	for _, key := range []string{"posts", "tweets"} {
		p := decode(t, `{"includes":{"`+key+`":[{"id":"1"}]}}`)
		if len(IncludedPosts(p)) != 1 || NewIndex(p).Posts["1"] == nil {
			t.Errorf("includes.%s not indexed", key)
		}
	}
}

func TestUserCard(t *testing.T) {
	for _, pin := range []string{"pinned_tweet_id", "pinned_post_id"} {
		u := decode(t, `{"id":"12","name":"jack","username":"jack","description":"hi https://t.co/d\nsecond","location":"SF",
		 "url":"https://t.co/u","entities":{"url":{"urls":[{"url":"https://t.co/u","expanded_url":"https://jack.com"}]},"description":{"urls":[{"url":"https://t.co/d","expanded_url":"https://d.com"}]}},
		 "created_at":"2006-03-21T20:50:14.000Z","verified":true,"verified_type":"blue","protected":false,
		 "public_metrics":{"followers_count":1234567,"following_count":5,"tweet_count":30000,"listed_count":2},"`+pin+`":"20"}`)
		want := `# jack (@jack)

- **ID:** 12
- **Profile:** https://x.com/jack
- **Bio:** hi https://d.com second
- **Location:** SF
- **URL:** https://jack.com
- **Created:** 2006-03-21T20:50:14.000Z
- **Verified:** yes (blue)
- **Counts:** 1,234,567 followers · 5 following · 30,000 posts · 2 listed
- **Pinned post:** 20
`
		if got := User(u); got != want {
			t.Errorf("%s got:\n%s\nwant:\n%s", pin, got, want)
		}
	}
	minimal := User(decode(t, `{"id":"1","username":"a"}`))
	if minimal != "# a (@a)\n\n- **ID:** 1\n- **Profile:** https://x.com/a\n" {
		t.Errorf("minimal card = %q", minimal)
	}
}

func TestUserList(t *testing.T) {
	p := decode(t, `{"data":[{"id":"1","name":"A","username":"a","description":"bio\nx","public_metrics":{"followers_count":1000}},{"id":"2","name":"B","username":"b"}]}`)
	want := "1. A (@a) · 1 · 1,000 followers\n   bio x\n2. B (@b) · 2\n"
	if got := UserList(p["data"].([]any)); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if UserList(nil) != "_No users._\n" {
		t.Error("empty user list")
	}
}

func TestHelpers(t *testing.T) {
	if got := Time("2026-12-05T10:00:00.000Z"); got != "2026-12-05 10:00Z" {
		t.Errorf("Time = %q", got)
	}
	if got := Time("2026-12-05T12:00:00+02:00"); got != "2026-12-05 10:00Z" {
		t.Errorf("Time offset = %q", got)
	}
	if got := Time("garbage"); got != "garbage" {
		t.Errorf("Time passthrough = %q", got)
	}
	for in, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -1500: "-1,500"} {
		if got := Count(in); got != want {
			t.Errorf("Count(%d) = %q", in, got)
		}
	}
	m := map[string]any{"a": json.Number("7"), "b": float64(8), "c": int(9), "d": "10", "e": json.Number("1.5e1")}
	for k, want := range map[string]int64{"a": 7, "b": 8, "c": 9, "d": 10, "e": 15} {
		if got, ok := Int(m, k); !ok || got != want {
			t.Errorf("Int(%s) = %d,%v", k, got, ok)
		}
	}
	if _, ok := Int(m, "zzz"); ok {
		t.Error("Int on a missing key")
	}
	if got := Truncate("héllo wörld", 5); got != "héllo…" {
		t.Errorf("Truncate = %q", got)
	}
	if got := Truncate("short", 0); got != "short" {
		t.Errorf("Truncate no limit = %q", got)
	}
	if got := Quote("a\r\n\nb\n", " "); got != " > a\n >\n > b" {
		t.Errorf("Quote = %q", got)
	}
}
