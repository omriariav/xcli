package publish

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

type testEnv struct {
	*apptest.Env
	e      *env
	sleeps []time.Duration
}

// newTest builds the package's env on an apptest App with a recording
// sleep and 10-byte upload segments.
func newTest(t *testing.T, opts ...apptest.Option) *testEnv {
	t.Helper()
	te := &testEnv{Env: apptest.NewApp(t, opts...)}
	te.e = newEnv(te.App)
	te.e.segment = 10
	te.e.sleep = func(_ context.Context, d time.Duration) error {
		te.sleeps = append(te.sleeps, d)
		return nil
	}
	return te
}

func (te *testEnv) run(args ...string) error {
	for _, c := range te.e.commands() {
		if c.Name() == args[0] {
			c.SetArgs(args[1:])
			c.SetOut(io.Discard)
			c.SetErr(io.Discard)
			c.SilenceErrors = true
			c.SilenceUsage = true
			return c.ExecuteContext(context.Background())
		}
	}
	panic("no command " + args[0])
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// pngData is 28 bytes that sniff as image/png: 3 segments of 10 bytes.
const pngData = "\x89PNG\r\n\x1a\n" + "01234567890123456789"

func longText() string { return strings.TrimSpace(strings.Repeat("Lorem ipsum dolor sit amet. ", 15)) }

func detailsOf(t *testing.T, err error) map[string]any {
	t.Helper()
	xe, ok := xerr.As(err)
	if !ok {
		t.Fatalf("not an xerr: %v", err)
	}
	b, _ := json.Marshal(xe)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestGuardSendsNothing: without --yes (and with --dry-run, with or
// without --yes) every command and flag combination sends no request, and
// a multi-request command previews all of them.
func TestGuardSendsNothing(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	vid := writeFile(t, "v.mp4", strings.Repeat("v", 25))
	thread3 := writeFile(t, "t.txt", "one\n---\ntwo\n---\nthree\n")
	thread1 := writeFile(t, "t1.txt", "only part\n")
	text := writeFile(t, "post.txt", "it's \"quoted\"\n")
	tests := []struct {
		name     string
		args     []string
		wait     bool
		requests int // 1 = left to App.Send's single preview
	}{
		{"post", []string{"post", "hello"}, false, 1},
		{"post from file", []string{"post", "--from-file", text}, false, 1},
		{"post reply quote settings community", []string{"post", "hi", "--reply-to", "https://x.com/a/status/11", "--quote", "12", "--reply-settings", "following", "--community", "13"}, false, 1},
		{"post media-id", []string{"post", "hi", "--media-id", "1,2"}, false, 1},
		{"post long", []string{"post", "--long", longText()}, false, 1},
		{"post thread", []string{"post", "--thread", longText()}, false, 2},
		{"post media", []string{"post", "hi", "--media", img}, false, 6},
		{"post media no text", []string{"post", "--media", img}, false, 6},
		{"post media alt", []string{"post", "hi", "--media", img, "--alt", "a cat"}, false, 7},
		{"post video alt", []string{"post", "hi", "--media", vid, "--alt", "clip"}, false, 8},
		{"post two media", []string{"post", "hi", "--media", img, "--media", img}, false, 11},
		{"post thread media", []string{"post", "--thread", "--media", img, longText()}, false, 7},
		{"thread", []string{"thread", "--from-file", thread3}, false, 3},
		{"thread reply", []string{"thread", "--from-file", thread3, "--reply-to", "5"}, false, 3},
		{"thread one part", []string{"thread", "--from-file", thread1}, false, 1},
		{"upload image", []string{"upload", img}, false, 5},
		{"upload image alt", []string{"upload", img, "--alt", "x"}, false, 6},
		{"upload video", []string{"upload", vid}, false, 5},
		{"upload video wait", []string{"upload", vid}, true, 6},
		{"upload category", []string{"upload", img, "--category", "dm_image"}, false, 5},
		{"delete", []string{"delete", "https://twitter.com/u/status/99"}, false, 1},
	}
	modes := []struct {
		name   string
		opts   app.Options
		dryRun bool
	}{
		{"no --yes", app.Options{}, false},
		{"--dry-run", app.Options{DryRun: true}, true},
		{"--dry-run --yes", app.Options{DryRun: true, Yes: true}, true},
	}
	for _, tt := range tests {
		for _, m := range modes {
			opts := m.opts
			opts.Wait = tt.wait
			te := newTest(t, apptest.WithOptions(opts))
			err := te.run(tt.args...)
			if n := te.Fake.Calls(); n != 0 {
				t.Errorf("%s (%s): %d requests sent, want 0", tt.name, m.name, n)
			}
			if m.dryRun {
				if !errors.Is(err, app.ErrDryRun) {
					t.Errorf("%s (%s): err = %v, want ErrDryRun", tt.name, m.name, err)
					continue
				}
				out := te.JSON(t)
				if tt.requests > 1 {
					if reqs, _ := out["requests"].([]any); len(reqs) != tt.requests {
						t.Errorf("%s (%s): %d previews, want %d", tt.name, m.name, len(reqs), tt.requests)
					}
				} else if out["method"] == nil {
					t.Errorf("%s (%s): no single preview: %v", tt.name, m.name, out)
				}
				continue
			}
			if xerr.ExitCode(err) != 3 {
				t.Errorf("%s: exit %d (%v), want 3", tt.name, xerr.ExitCode(err), err)
				continue
			}
			d := detailsOf(t, err)
			if tt.requests > 1 {
				if reqs, _ := d["requests"].([]any); len(reqs) != tt.requests {
					t.Errorf("%s: %d previews, want %d: %v", tt.name, len(reqs), tt.requests, d)
				}
			} else if d["request"] == nil {
				t.Errorf("%s: no request preview: %v", tt.name, d)
			}
		}
	}
}

func TestPreviewContent(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	te := newTest(t)
	err := te.run("post", "--thread", "--media", img, "--alt", "cat", "--reply-to", "77", longText())
	d := detailsOf(t, err)
	reqs := d["requests"].([]any)
	steps := []string{}
	for _, r := range reqs {
		steps = append(steps, r.(map[string]any)["step"].(string))
	}
	want := []string{
		"upload 1/1: initialize", "upload 1/1: append segment 1/3", "upload 1/1: append segment 2/3",
		"upload 1/1: append segment 3/3", "upload 1/1: finalize", "upload 1/1: alt text", "part 1/2", "part 2/2",
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("steps %v\nwant %v", steps, want)
	}
	app2 := reqs[2].(map[string]any)
	if app2["path"] != "/2/media/upload/{media_id of upload 1/1}/append" || app2["method"] != "POST" {
		t.Errorf("append preview: %v", app2)
	}
	p1 := reqs[6].(map[string]any)["body"].(map[string]any)
	if p1["reply"].(map[string]any)["in_reply_to_tweet_id"] != "77" ||
		!reflect.DeepEqual(p1["media"], map[string]any{"media_ids": []any{"{media_id of upload 1/1}"}}) {
		t.Errorf("part 1 body: %v", p1)
	}
	p2 := reqs[7].(map[string]any)["body"].(map[string]any)
	if p2["reply"].(map[string]any)["in_reply_to_tweet_id"] != "{id of part 1}" || p2["media"] != nil {
		t.Errorf("part 2 body: %v", p2)
	}
	if !strings.Contains(d["error"].(string), "sends 8 requests") {
		t.Errorf("message: %v", d["error"])
	}
}

func TestPostSingle(t *testing.T) {
	file := writeFile(t, "p.txt", "\uFEFFit's \"quoted\" — שלום\r\nline two\r\n\r\n")
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(201, `{"data":{"id":"1001","text":"x"}}`)
	if err := te.run("post", "--from-file", file, "--reply-to", "https://x.com/u/status/5", "--quote", "6",
		"--reply-settings", "mentionedUsers", "--community", "7", "--media-id", "8,9"); err != nil {
		t.Fatal(err)
	}
	req := te.Fake.Last()
	if req.Method != "POST" || req.Path != "/2/tweets" {
		t.Fatalf("request %s %s", req.Method, req.Path)
	}
	want := map[string]any{
		"text":           "it's \"quoted\" — שלום\nline two",
		"reply":          map[string]any{"in_reply_to_tweet_id": "5"},
		"quote_tweet_id": "6",
		"reply_settings": "mentionedUsers",
		"community_id":   "7",
		"media":          map[string]any{"media_ids": []string{"8", "9"}},
	}
	if !reflect.DeepEqual(req.JSONBody, want) {
		t.Errorf("body %#v\nwant %#v", req.JSONBody, want)
	}
	got := strings.TrimSpace(te.Out.String())
	if got != `{"id":"1001","url":"https://x.com/i/status/1001","text":"it's \"quoted\" — שלום\nline two","media_ids":["8","9"]}` {
		t.Errorf("output %s", got)
	}
}

func TestPostValidation(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"too long", []string{"post", strings.Repeat("a", 281)}, "281 weighted characters; the limit is 280"},
		{"too long cjk", []string{"post", strings.Repeat("日", 141)}, "282 weighted"},
		{"long over 25000", []string{"post", "--long", strings.Repeat("a ", 12501)}, "limit is 25000"},
		{"both text and file", []string{"post", "x", "--from-file", img}, "not both"},
		{"two args", []string{"post", "hello", "world"}, "expected one TEXT"},
		{"empty", []string{"post", "  "}, "empty"},
		{"no text", []string{"post"}, "empty"},
		{"thread and long", []string{"post", "--thread", "--long", longText()}, "cannot be combined"},
		{"thread fits", []string{"post", "--thread", "short"}, "fits in one post"},
		{"bad reply-to", []string{"post", "x", "--reply-to", "https://example.com/1"}, "--reply-to"},
		{"bad quote", []string{"post", "x", "--quote", "abc"}, "--quote"},
		{"bad media id", []string{"post", "x", "--media-id", "12a"}, "numeric media ids"},
		{"bad settings", []string{"post", "x", "--reply-settings", "everyone"}, "--reply-settings"},
		{"bad community", []string{"post", "x", "--community", "c1"}, "--community"},
		{"missing media", []string{"post", "x", "--media", "/nonexistent/x.png"}, "media file"},
		{"alt without media", []string{"post", "x", "--alt", "a"}, "1 --alt for 0 --media"},
		{"alt too long", []string{"post", "x", "--media", img, "--alt", strings.Repeat("a", 1001)}, "limit is 1000"},
		{"invalid character", []string{"post", "a￾b"}, "U+FFFE"},
		{"too many media", []string{"post", "x", "--media-id", strings.TrimSuffix(strings.Repeat("1,", 21), ",")}, "at most 20"},
	}
	for _, tt := range tests {
		te := newTest(t, apptest.WithYes())
		err := te.run(tt.args...)
		if xerr.ExitCode(err) != 2 || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v (exit %d), want usage error containing %q", tt.name, err, xerr.ExitCode(err), tt.want)
		}
		if te.Fake.Calls() != 0 {
			t.Errorf("%s: %d requests sent", tt.name, te.Fake.Calls())
		}
	}
}

func TestPostLongAndShellWarning(t *testing.T) {
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(201, `{"data":{"id":"5"}}`)
	text := "it'''s " + strings.Repeat("a", 400)
	if err := te.run("post", "--long", text); err != nil {
		t.Fatal(err)
	}
	if te.Fake.Calls() != 1 {
		t.Fatalf("calls %d", te.Fake.Calls())
	}
	if w := te.App.Warnings(); len(w) != 1 || !strings.Contains(w[0], "--from-file") {
		t.Errorf("warnings %v", w)
	}
}

func TestPostThread(t *testing.T) {
	te := newTest(t, apptest.WithYes())
	text := longText()
	parts, err := splitThread(text)
	if err != nil {
		t.Fatal(err)
	}
	for i := range parts {
		te.Fake.PushJSON(201, `{"data":{"id":"`+string(rune('1'+i))+`00"}}`)
	}
	if err := te.run("post", "--thread", "--reply-to", "42", "--reply-settings", "following", text); err != nil {
		t.Fatal(err)
	}
	if te.Fake.Calls() != len(parts) {
		t.Fatalf("%d calls for %d parts", te.Fake.Calls(), len(parts))
	}
	prev := "42"
	for i, req := range te.Fake.Requests {
		b := req.JSONBody.(map[string]any)
		if b["text"] != parts[i] || b["reply"].(map[string]any)["in_reply_to_tweet_id"] != prev || b["reply_settings"] != "following" {
			t.Errorf("part %d body %v", i+1, b)
		}
		prev = string(rune('1'+i)) + "00"
	}
	var out []postResult
	if err := json.Unmarshal(te.Out.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out) != len(parts) || out[1].Part != 2 || out[1].ID != "200" || out[1].URL != "https://x.com/i/status/200" {
		t.Errorf("output %+v", out)
	}
}

func TestThreadFailureReportsPublished(t *testing.T) {
	file := writeFile(t, "t.txt", "one\n\n---\n\ntwo\n---\nthree\n")
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(201, `{"data":{"id":"10"}}`)
	te.Fake.PushError(&xerr.Error{Kind: xerr.KindRateLimit, Status: 429, Message: "rate limited"})
	err := te.run("thread", "--from-file", file)
	if xerr.ExitCode(err) != 6 {
		t.Fatalf("err %v exit %d, want the rate-limit exit 6", err, xerr.ExitCode(err))
	}
	if te.Fake.Calls() != 2 {
		t.Errorf("calls %d, want 2 (stop at the failure)", te.Fake.Calls())
	}
	d := detailsOf(t, err)
	posted := d["posted"].([]any)
	if len(posted) != 1 || posted[0].(map[string]any)["id"] != "10" || posted[0].(map[string]any)["url"] != "https://x.com/i/status/10" {
		t.Errorf("posted %v", posted)
	}
	if d["failed_at_part"] != float64(2) || d["total_parts"] != float64(3) || d["continue_reply_to"] != "10" {
		t.Errorf("details %v", d)
	}
	if !reflect.DeepEqual(d["unposted_parts"], []any{"two", "three"}) {
		t.Errorf("unposted %v", d["unposted_parts"])
	}
	if !strings.Contains(d["error"].(string), "parts 1-1 are published") || d["status"] != float64(429) {
		t.Errorf("error %v", d)
	}
	// Part 2 replied to part 1.
	if b := te.Fake.Requests[1].JSONBody.(map[string]any); b["reply"].(map[string]any)["in_reply_to_tweet_id"] != "10" {
		t.Errorf("part 2 body %v", b)
	}
}

func TestThreadFirstPartFails(t *testing.T) {
	file := writeFile(t, "t.txt", "one\n---\ntwo")
	te := newTest(t, apptest.WithYes())
	te.Fake.PushError(&xerr.Error{Kind: xerr.KindAPI, Status: 403, Message: "forbidden"})
	err := te.run("thread", "--from-file", file)
	d := detailsOf(t, err)
	if xerr.ExitCode(err) != 5 || !strings.Contains(d["error"].(string), "nothing was published") || len(d["posted"].([]any)) != 0 {
		t.Errorf("err %v", d)
	}
}

func TestThreadCommand(t *testing.T) {
	file := writeFile(t, "t.txt", "First part,\nwith a line break.\n\n---\n  Second — שלום 🙂  \n---\nhttps://example.com/"+strings.Repeat("x", 300)+"\n")
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(201, `{"data":{"id":"1"}}`)
	te.Fake.PushJSON(201, `{"data":{"id":"2"}}`)
	te.Fake.PushJSON(201, `{"data":{"id":"3"}}`)
	if err := te.run("thread", "--from-file", file, "--reply-to", "https://x.com/i/web/status/9"); err != nil {
		t.Fatal(err)
	}
	texts := []string{"First part,\nwith a line break.", "Second — שלום 🙂", "https://example.com/" + strings.Repeat("x", 300)}
	replies := []string{"9", "1", "2"}
	for i, req := range te.Fake.Requests {
		b := req.JSONBody.(map[string]any)
		if b["text"] != texts[i] || b["reply"].(map[string]any)["in_reply_to_tweet_id"] != replies[i] {
			t.Errorf("part %d body %v", i+1, b)
		}
	}
	if !strings.HasPrefix(te.Out.String(), `[{"part":1,"id":"1"`) {
		t.Errorf("output %s", te.Out.String())
	}
}

func TestThreadValidatesEveryPart(t *testing.T) {
	file := writeFile(t, "t.txt", "ok\n---\n"+strings.Repeat("a", 281)+"\n---\n\n---\n"+strings.Repeat("日", 141))
	te := newTest(t, apptest.WithYes())
	err := te.run("thread", "--from-file", file)
	if xerr.ExitCode(err) != 2 || te.Fake.Calls() != 0 {
		t.Fatalf("err %v calls %d", err, te.Fake.Calls())
	}
	d := detailsOf(t, err)
	parts := d["parts"].([]any)
	if len(parts) != 3 {
		t.Fatalf("problems %v", parts)
	}
	for i, want := range []float64{2, 3, 4} {
		if parts[i].(map[string]any)["part"] != want {
			t.Errorf("problem %d: %v", i, parts[i])
		}
	}
	if parts[2].(map[string]any)["weighted_length"] != float64(282) {
		t.Errorf("cjk part weight %v", parts[2])
	}
	if err := newTest(t).run("thread"); xerr.ExitCode(err) != 2 {
		t.Errorf("thread without --from-file: %v", err)
	}
}

func TestPostWithMedia(t *testing.T) {
	img := writeFile(t, "cat.png", pngData)
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"id":"777","media_key":"3_777","expires_after_secs":86400}}`)
	for i := 0; i < 3; i++ {
		te.Fake.PushJSON(200, `{}`)
	}
	te.Fake.PushJSON(200, `{"data":{"id":"777","media_key":"3_777","size":28}}`)
	te.Fake.PushJSON(200, `{"data":{"id":"777"}}`)
	te.Fake.PushJSON(201, `{"data":{"id":"5000"}}`)
	if err := te.run("post", "look", "--media", img, "--alt", "a cat", "--media-id", "1"); err != nil {
		t.Fatal(err)
	}
	reqs := te.Fake.Requests
	if len(reqs) != 7 {
		t.Fatalf("%d requests", len(reqs))
	}
	init := reqs[0]
	if init.Path != "/2/media/upload/initialize" || !reflect.DeepEqual(init.JSONBody, map[string]any{
		"media_type": "image/png", "total_bytes": int64(28), "media_category": "tweet_image",
	}) {
		t.Errorf("initialize %s %#v", init.Path, init.JSONBody)
	}
	var data []byte
	for i := 1; i <= 3; i++ {
		r := reqs[i]
		if r.Path != "/2/media/upload/777/append" || len(r.Multipart) != 2 || r.JSONBody != nil {
			t.Fatalf("append %d: %s %+v", i, r.Path, r)
		}
		idx, media := r.Multipart[0], r.Multipart[1]
		if idx.Name != "segment_index" || string(idx.Data) != string(rune('0'+i-1)) {
			t.Errorf("segment_index part %+v", idx)
		}
		if media.Name != "media" || media.Filename != "cat.png" || media.ContentType != "application/octet-stream" {
			t.Errorf("media part %+v", media)
		}
		data = append(data, media.Data...)
	}
	if string(data) != pngData {
		t.Errorf("segments do not rebuild the file")
	}
	if reqs[4].Path != "/2/media/upload/777/finalize" || reqs[4].Method != "POST" {
		t.Errorf("finalize %s %s", reqs[4].Method, reqs[4].Path)
	}
	if reqs[5].Path != "/2/media/metadata" || !reflect.DeepEqual(reqs[5].JSONBody, map[string]any{
		"id": "777", "metadata": map[string]any{"alt_text": map[string]any{"text": "a cat"}},
	}) {
		t.Errorf("metadata %#v", reqs[5].JSONBody)
	}
	if b := reqs[6].JSONBody.(map[string]any); !reflect.DeepEqual(b["media"], map[string]any{"media_ids": []string{"1", "777"}}) || b["text"] != "look" {
		t.Errorf("post body %v", b)
	}
}

func TestPostMediaThenPostFails(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"id":"777","media_key":"3_777"}}`)
	for i := 0; i < 4; i++ {
		te.Fake.PushJSON(200, `{}`)
	}
	te.Fake.PushError(&xerr.Error{Kind: xerr.KindAPI, Status: 400, Message: "bad"})
	err := te.run("post", "--media", img)
	d := detailsOf(t, err)
	um, _ := d["uploaded_media"].([]any)
	if xerr.ExitCode(err) != 5 || len(um) != 1 || um[0].(map[string]any)["media_id"] != "777" {
		t.Errorf("err %v", d)
	}
	if b := te.Fake.Last().JSONBody.(map[string]any); b["text"] != nil {
		t.Errorf("media-only post sent text: %v", b)
	}
}

func TestPostUploadFailureSendsNoPost(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"id":"777"}}`)
	te.Fake.PushError(&xerr.Error{Kind: xerr.KindNetwork, Message: "reset"})
	err := te.run("post", "hi", "--media", img)
	d := detailsOf(t, err)
	if xerr.ExitCode(err) != 7 || d["media_id"] != "777" || !strings.Contains(d["error"].(string), "nothing was posted") {
		t.Errorf("err %v", d)
	}
	if te.Fake.Calls() != 2 {
		t.Errorf("calls %d", te.Fake.Calls())
	}
}

func TestUploadVideoPolls(t *testing.T) {
	vid := writeFile(t, "clip.mov", strings.Repeat("v", 15))
	te := newTest(t, apptest.WithOptions(app.Options{Yes: true, Wait: true}))
	te.Fake.PushJSON(200, `{"data":{"id":"9","media_key":"7_9"}}`)
	te.Fake.PushJSON(200, `{}`)
	te.Fake.PushJSON(200, `{}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","media_key":"7_9","processing_info":{"state":"pending","check_after_secs":5}}}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"in_progress","check_after_secs":0,"progress_percent":40}}}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"in_progress","check_after_secs":600}}}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"succeeded"}}}`)
	if err := te.run("upload", vid); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(te.sleeps, []time.Duration{5 * time.Second, time.Second, 60 * time.Second}) {
		t.Errorf("sleeps %v", te.sleeps)
	}
	init := te.Fake.Requests[0].JSONBody.(map[string]any)
	if init["media_type"] != "video/quicktime" || init["media_category"] != "tweet_video" {
		t.Errorf("init %v", init)
	}
	st := te.Fake.Requests[4]
	if st.Method != "GET" || st.Path != "/2/media/upload" || st.Query.Get("command") != "STATUS" || st.Query.Get("media_id") != "9" {
		t.Errorf("status request %s %s %v", st.Method, st.Path, st.Query)
	}
	if got := strings.TrimSpace(te.Out.String()); got != `{"media_id":"9","media_key":"7_9","type":"video"}` {
		t.Errorf("output %s", got)
	}
}

func TestUploadWithoutWait(t *testing.T) {
	vid := writeFile(t, "clip.mp4", strings.Repeat("v", 5))
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"id":"9","media_key":"7_9"}}`)
	te.Fake.PushJSON(200, `{}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"pending","check_after_secs":1}}}`)
	if err := te.run("upload", vid); err != nil {
		t.Fatal(err)
	}
	if te.Fake.Calls() != 3 || len(te.sleeps) != 0 {
		t.Errorf("calls %d sleeps %v", te.Fake.Calls(), te.sleeps)
	}
	if got := strings.TrimSpace(te.Out.String()); got != `{"media_id":"9","media_key":"7_9","processing_state":"pending","type":"video"}` {
		t.Errorf("output %s", got)
	}
}

func TestUploadPollingBounded(t *testing.T) {
	vid := writeFile(t, "clip.mp4", "v")
	te := newTest(t, apptest.WithOptions(app.Options{Yes: true, Wait: true}))
	te.e.maxPolls = 3
	te.Fake.PushJSON(200, `{"data":{"id":"9"}}`)
	te.Fake.PushJSON(200, `{}`)
	for i := 0; i < 10; i++ {
		te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"in_progress","check_after_secs":2}}}`)
	}
	err := te.run("upload", vid)
	if err == nil || !strings.Contains(err.Error(), "still in_progress after 3 status checks") {
		t.Fatalf("err %v", err)
	}
	if te.Fake.Calls() != 2+1+3 || len(te.sleeps) != 3 {
		t.Errorf("calls %d sleeps %d", te.Fake.Calls(), len(te.sleeps))
	}
}

func TestUploadProcessingFailed(t *testing.T) {
	vid := writeFile(t, "clip.mp4", "v")
	te := newTest(t, apptest.WithOptions(app.Options{Yes: true, Wait: true}))
	te.Fake.PushJSON(200, `{"data":{"id":"9"}}`)
	te.Fake.PushJSON(200, `{}`)
	te.Fake.PushJSON(200, `{"data":{"id":"9","processing_info":{"state":"failed","error":{"message":"bad codec"}}}}`)
	err := te.run("upload", vid, "--alt", "never sent")
	d := detailsOf(t, err)
	if xerr.ExitCode(err) != 5 || d["media_id"] != "9" || d["processing_info"] == nil {
		t.Errorf("err %v", d)
	}
	if te.Fake.Calls() != 3 {
		t.Errorf("calls %d (no alt text after a failure)", te.Fake.Calls())
	}
}

func TestUploadValidation(t *testing.T) {
	big := filepath.Join(t.TempDir(), "big.png")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(pngData); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(5*mib + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"missing", []string{"upload", "/nonexistent.png"}, "media file"},
		{"empty", []string{"upload", writeFile(t, "e.png", "")}, "is empty"},
		{"directory", []string{"upload", t.TempDir()}, "not a regular file"},
		{"unsupported", []string{"upload", writeFile(t, "x.heic", "zzzz")}, "unsupported type"},
		{"too big", []string{"upload", big}, "at most 5 MiB"},
		{"bad category", []string{"upload", writeFile(t, "a.png", pngData), "--category", "tweet_audio"}, "--category"},
		{"no path", []string{"upload"}, "usage"},
	}
	for _, tt := range tests {
		te := newTest(t, apptest.WithYes())
		err := te.run(tt.args...)
		if xerr.ExitCode(err) != 2 || !strings.Contains(err.Error(), tt.want) || te.Fake.Calls() != 0 {
			t.Errorf("%s: err %v calls %d", tt.name, err, te.Fake.Calls())
		}
	}
}

func TestUploadSniffOverridesExtension(t *testing.T) {
	jpg := writeFile(t, "really-png.jpg", pngData)
	te := newTest(t, apptest.WithDryRun())
	if err := te.run("upload", jpg); !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	if !strings.Contains(te.Out.String(), `"media_type": "image/png"`) || len(te.App.Warnings()) != 1 {
		t.Errorf("out %s warnings %v", te.Out.String(), te.App.Warnings())
	}
}

func TestDelete(t *testing.T) {
	te := newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"deleted":true}}`)
	if err := te.run("delete", "https://x.com/someone/status/123?s=20"); err != nil {
		t.Fatal(err)
	}
	if r := te.Fake.Last(); r.Method != "DELETE" || r.Path != "/2/tweets/123" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	if got := strings.TrimSpace(te.Out.String()); got != `{"deleted":true,"id":"123","url":"https://x.com/i/status/123"}` {
		t.Errorf("output %s", got)
	}

	te = newTest(t, apptest.WithYes())
	te.Fake.PushJSON(200, `{"data":{"deleted":false}}`)
	if err := te.run("delete", "123"); xerr.ExitCode(err) != 5 {
		t.Errorf("not deleted: %v", err)
	}
	if err := newTest(t).run("delete", "nope"); xerr.ExitCode(err) != 2 {
		t.Errorf("bad ref: %v", err)
	}
}

// A confirmed delete drops the post from the local post cache; a refused
// or unconfirmed one leaves it.
func TestDeleteRemovesCachedPost(t *testing.T) {
	seed := func(te *testEnv) string {
		t.Helper()
		pc, err := te.App.PostCache()
		if err != nil || pc == nil {
			t.Fatalf("cache: %v %v", pc, err)
		}
		pc.PutRead("123", map[string]any{"data": map[string]any{"id": "123", "text": "hi", "author_id": "1"}})
		p := filepath.Join(te.Home, "cache", "posts", "123.json")
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	te := newTest(t)
	p := seed(te)
	if err := te.run("delete", "123"); xerr.ExitCode(err) != 3 {
		t.Fatalf("without --yes: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Error("entry removed although nothing was deleted")
	}
	te.App.Opts.Yes = true
	te.Fake.PushJSON(200, `{"data":{"deleted":false}}`)
	if err := te.run("delete", "123"); xerr.ExitCode(err) != 5 {
		t.Fatalf("unconfirmed: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Error("entry removed although X did not confirm the delete")
	}
	te.Fake.PushJSON(200, `{"data":{"deleted":true}}`)
	if err := te.run("delete", "https://x.com/someone/status/123"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("entry kept after delete: %v", err)
	}
}

func TestCount(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"count", "hello https://example.com/x"}, `{"weighted_length":29,"limit":280,"remaining":251,"valid":true,"links":1}`},
		{[]string{"count", "see example.com and https://a.dev/x"}, `{"weighted_length":55,"limit":280,"remaining":225,"valid":true,"links":2}`},
		{[]string{"count", strings.Repeat("日", 141)}, `{"weighted_length":282,"limit":280,"remaining":-2,"valid":false,"links":0}`},
		{[]string{"count", "a￿"}, `{"weighted_length":3,"limit":280,"remaining":277,"valid":false,"links":0,"invalid_characters":["U+FFFF"]}`},
		{[]string{"count", ""}, `{"weighted_length":0,"limit":280,"remaining":280,"valid":false,"links":0}`},
	}
	for _, tt := range tests {
		te := newTest(t)
		if err := te.run(tt.args...); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(te.Out.String()); got != tt.want {
			t.Errorf("%q: %s, want %s", tt.args[1], got, tt.want)
		}
		if te.Fake.Calls() != 0 || te.Fake.Resolves != 0 {
			t.Errorf("count touched the client")
		}
	}
	te := newTest(t, apptest.WithStdin("שלום\n"))
	if err := te.run("count", "--from-file", "-"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(te.Out.String(), `{"weighted_length":4,`) {
		t.Errorf("stdin: %s", te.Out.String())
	}
	if err := newTest(t).run("count"); xerr.ExitCode(err) != 2 {
		t.Errorf("no text: %v", err)
	}
}

// TestPreviewMatchesSend: the bodies in a preview are the bodies sent,
// except for the placeholders.
func TestPreviewMatchesSend(t *testing.T) {
	text := longText()
	te := newTest(t, apptest.WithDryRun())
	if err := te.run("post", "--thread", "--quote", "3", text); !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	previews := te.JSON(t)["requests"].([]any)

	te2 := newTest(t, apptest.WithYes())
	te2.Fake.PushJSON(201, `{"data":{"id":"100"}}`)
	te2.Fake.PushJSON(201, `{"data":{"id":"200"}}`)
	if err := te2.run("post", "--thread", "--quote", "3", text); err != nil {
		t.Fatal(err)
	}
	for i, req := range te2.Fake.Requests {
		sent, _ := json.Marshal(req.JSONBody)
		b, _ := json.Marshal(previews[i].(map[string]any)["body"])
		want := strings.ReplaceAll(string(b), "{id of part 1}", "100")
		if string(sent) != want {
			t.Errorf("part %d sent %s\npreviewed %s", i+1, sent, want)
		}
	}
}

var _ xapi.Requester = (*apptest.FakeRequester)(nil)
