package app_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

func op(t *testing.T, id string) *spec.Operation {
	t.Helper()
	reg, err := spec.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	o, err := reg.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestValidateParam(t *testing.T) {
	search := op(t, "searchPostsRecent")
	tests := []struct {
		param  string
		vals   []string
		want   string
		warns  int // warnings without --strict
		strict int // exit code with --strict
		code   int // exit code without --strict
	}{
		{"max_results", []string{"50"}, "50", 0, 0, 0},
		{"max_results", []string{"5"}, "5", 1, 2, 0},     // below minimum: warn, send
		{"max_results", []string{"101"}, "101", 1, 2, 0}, // above maximum: warn, send
		{"max_results", []string{"ten"}, "", 0, 2, 2},    // wrong type: always an error
		{"max_results", []string{"1", "2"}, "", 0, 2, 2},
		{"post.fields", []string{"created_at,lang", "public_metrics"}, "created_at,lang,public_metrics", 0, 0, 0},
		{"post.fields", []string{"created_at,author_id"}, "created_at,author_id", 1, 2, 0}, // not in the spec's enum
		{"sort_order", []string{"recency"}, "recency", 0, 0, 0},
		{"sort_order", []string{"oldest"}, "oldest", 1, 2, 0},
		{"query", []string{"from:jack"}, "from:jack", 0, 0, 0},
		{"query", []string{" "}, "", 0, 2, 2},
	}
	for _, tt := range tests {
		p := search.Param(tt.param)
		got, warns, err := app.ValidateParam(search, p, tt.vals, false)
		if xerr.ExitCode(err) != tt.code || got != tt.want || len(warns) != tt.warns {
			t.Errorf("%s %v = %q, %v, %v; want %q, %d warnings (exit %d)", tt.param, tt.vals, got, warns, err, tt.want, tt.warns, tt.code)
		}
		for _, w := range warns {
			if !strings.Contains(w, "sent anyway") || strings.Contains(w, "public_metrics,") {
				t.Errorf("warning %q should name the value, say it was sent, and not list the allowed values", w)
			}
		}
		_, swarns, serr := app.ValidateParam(search, p, tt.vals, true)
		if xerr.ExitCode(serr) != tt.strict || len(swarns) != 0 {
			t.Errorf("strict %s %v: err %v warns %v; want exit %d", tt.param, tt.vals, serr, swarns, tt.strict)
		}
	}
	rules := op(t, "updateRules")
	if got, _, err := app.ValidateParam(rules, rules.Param("dry_run"), []string{"TRUE"}, false); err != nil || got != "true" {
		t.Errorf("boolean = %q, %v", got, err)
	}
	if _, _, err := app.ValidateParam(rules, rules.Param("dry_run"), []string{"maybe"}, false); xerr.ExitCode(err) != 2 {
		t.Errorf("bad boolean err = %v", err)
	}
}

func TestSetPath(t *testing.T) {
	obj := map[string]any{"poll": map[string]any{"options": []any{"a", "b"}}}
	for _, s := range []string{"text=hello", "reply.in_reply_to_tweet_id=123", "poll.duration_minutes=60", "poll.options.1=c", "media.media_ids=[\"1\",\"2\"]", "quote=\"007\"", "flag=true"} {
		if err := app.SetPath(obj, s); err != nil {
			t.Fatalf("SetPath(%q): %v", s, err)
		}
	}
	b, _ := json.Marshal(obj)
	want := `{"flag":true,"media":{"media_ids":["1","2"]},"poll":{"duration_minutes":60,"options":["a","c"]},"quote":"007","reply":{"in_reply_to_tweet_id":123},"text":"hello"}`
	if string(b) != want {
		t.Errorf("obj = %s\nwant  %s", b, want)
	}
	for _, s := range []string{"noequals", "=v", "text.x=1", "poll.options.9=x"} {
		if err := app.SetPath(obj, s); xerr.ExitCode(err) != 2 {
			t.Errorf("SetPath(%q) err = %v", s, err)
		}
	}
}

func TestApplyBody(t *testing.T) {
	dir := t.TempDir()
	jsonFile := filepath.Join(dir, "b.json")
	os.WriteFile(jsonFile, []byte(`{"text":"from file"}`), 0o600)
	media := filepath.Join(dir, "clip.png")
	os.WriteFile(media, []byte("\x89PNG\r\n\x1a\nxxxx"), 0o600)

	env := apptest.NewApp(t, apptest.WithStdin(`{"text":"stdin"}`))
	a := env.App
	create, appendOp, upload := op(t, "createPosts"), op(t, "appendMediaUpload"), op(t, "uploadComplianceJobSubmission")

	tests := []struct {
		name string
		op   *spec.Operation
		in   app.BodyInput
		code int
		chk  func(r *xapi.Request) bool
	}{
		{"json text + set", create, app.BodyInput{Body: `{"text":"a"}`, Sets: []string{"reply.in_reply_to_tweet_id=1"}}, 0,
			func(r *xapi.Request) bool {
				b, _ := json.Marshal(r.JSONBody)
				return string(b) == `{"reply":{"in_reply_to_tweet_id":1},"text":"a"}`
			}},
		{"json file", create, app.BodyInput{Body: "@" + jsonFile}, 0,
			func(r *xapi.Request) bool { return r.JSONBody.(map[string]any)["text"] == "from file" }},
		{"stdin", create, app.BodyInput{Body: "-"}, 0,
			func(r *xapi.Request) bool { return r.JSONBody.(map[string]any)["text"] == "stdin" }},
		{"set only", create, app.BodyInput{Sets: []string{"text=hi"}}, 0,
			func(r *xapi.Request) bool { return r.JSONBody.(map[string]any)["text"] == "hi" }},
		{"bad json", create, app.BodyInput{Body: `{`}, 2, nil},
		{"set on array", create, app.BodyInput{Body: `[]`, Sets: []string{"a=1"}}, 2, nil},
		{"missing file", create, app.BodyInput{Body: "@" + filepath.Join(dir, "nope")}, 2, nil},
		{"multipart", appendOp, app.BodyInput{Forms: []string{"segment_index=0"}, Files: []string{"media=@" + media}}, 0,
			func(r *xapi.Request) bool {
				return len(r.Multipart) == 2 && r.Multipart[0].Name == "segment_index" && string(r.Multipart[0].Data) == "0" &&
					r.Multipart[1].Filename == "clip.png" && r.Multipart[1].ContentType == "image/png" && r.JSONBody == nil
			}},
		{"multipart on json-only op", create, app.BodyInput{Forms: []string{"a=b"}}, 2, nil},
		{"multipart mixed with json", appendOp, app.BodyInput{Forms: []string{"a=b"}, Body: "{}"}, 2, nil},
		{"bad file spec", appendOp, app.BodyInput{Files: []string{"media=path"}}, 2, nil},
		{"raw octet-stream", upload, app.BodyInput{Body: "@" + media}, 0,
			func(r *xapi.Request) bool {
				return r.ContentType == "application/octet-stream" && len(r.RawBody) == 12 && r.JSONBody == nil
			}},
		{"raw with set", upload, app.BodyInput{Sets: []string{"a=1"}}, 2, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &xapi.Request{Method: tt.op.Method, Path: tt.op.Path}
			err := a.ApplyBody(tt.op, tt.in, req)
			if xerr.ExitCode(err) != tt.code {
				t.Fatalf("err = %v, want exit %d", err, tt.code)
			}
			if tt.chk != nil && !tt.chk(req) {
				t.Errorf("request = %+v", req)
			}
		})
	}
}

func TestInvokeValidatesBeforeIO(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithYes())
	tests := []struct {
		name string
		inv  app.Invocation
		msg  string
	}{
		{"missing required", app.Invocation{Op: op(t, "getUsersBookmarks"), Values: map[string][]string{}}, "--id"},
		{"bad enum with --strict", app.Invocation{Op: op(t, "searchPostsRecent"), Values: map[string][]string{"query": {"x"}, "sort_order": {"nope"}}, Strict: true}, "sort-order"},
		{"undeclared -p with --strict", app.Invocation{Op: op(t, "searchPostsRecent"), Values: map[string][]string{"query": {"x"}, "tweet.fields": {"id"}}, Strict: true}, "tweet.fields"},
		{"missing body", app.Invocation{Op: op(t, "createPosts"), Values: map[string][]string{}}, "request body"},
		{"body on GET", app.Invocation{Op: op(t, "getUsersMe"), Values: map[string][]string{}, BodyInput: app.BodyInput{Body: "{}"}}, "no request body"},
		{"binary without output", app.Invocation{Op: op(t, "chatMediaDownload"), Values: map[string][]string{"id": {"1"}, "media_hash_key": {"k"}}}, "--output"},
	}
	for _, tt := range tests {
		err := env.App.Invoke(ctx, &tt.inv)
		if xerr.ExitCode(err) != 2 || !strings.Contains(err.Error(), tt.msg) {
			t.Errorf("%s: err = %v", tt.name, err)
		}
	}
	if env.Fake.Calls() != 0 {
		t.Errorf("validation failures made %d calls", env.Fake.Calls())
	}
}

func TestInvokePrintsRawPayload(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"username":"jack","id":"12"}}`)
	inv := &app.Invocation{Op: op(t, "getUsersByUsername"), Values: map[string][]string{"username": {"jack"}, "user.fields": {"created_at"}}}
	if err := env.App.Invoke(ctx, inv); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"data\": {\n    \"username\": \"jack\",\n    \"id\": \"12\"\n  }\n}\n"
	if env.Out.String() != want {
		t.Errorf("stdout = %q (key order must be kept)", env.Out.String())
	}
	if q := env.Fake.Last().Query.Get("user.fields"); q != "created_at" {
		t.Errorf("query = %v", env.Fake.Last().Query)
	}
}

func TestInvokeStream(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.Push(apptest.Reply{Lines: []string{`{"data":1}`, "", `{"data":2}`, `{"data":3}`}})
	inv := &app.Invocation{Op: op(t, "streamPostsSample"), Values: map[string][]string{}, MaxEvents: 2}
	if err := env.App.Invoke(ctx, inv); err != nil {
		t.Fatal(err)
	}
	if env.Out.String() != "{\"data\":1}\n{\"data\":2}\n" {
		t.Errorf("stdout = %q", env.Out.String())
	}

	// --duration expiry ends the stream cleanly (exit 0).
	env = apptest.NewApp(t)
	env.Fake.Push(apptest.Reply{Lines: []string{`{"data":1}`}})
	inv = &app.Invocation{Op: op(t, "streamPostsSample"), Values: map[string][]string{}, Duration: time.Nanosecond}
	if err := env.App.Invoke(ctx, inv); err != nil {
		t.Errorf("duration expiry should be a clean stop: %v", err)
	}

	// A dry run of a stream prints the preview and opens nothing.
	env = apptest.NewApp(t, apptest.WithDryRun())
	inv = &app.Invocation{Op: op(t, "streamPostsSample"), Values: map[string][]string{}}
	if err := env.App.Invoke(ctx, inv); !errors.Is(err, app.ErrDryRun) || env.Fake.Calls() != 0 {
		t.Errorf("dry-run stream: err=%v calls=%d", err, env.Fake.Calls())
	}
}

func TestInvokeBinaryOutput(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, "BINARYDATA")
	out := filepath.Join(t.TempDir(), "file.bin")
	inv := &app.Invocation{Op: op(t, "chatMediaDownload"), Values: map[string][]string{"id": {"1"}, "media_hash_key": {"k"}}, Output: out}
	if err := env.App.Invoke(ctx, inv); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil || string(data) != "BINARYDATA" {
		t.Errorf("file = %q, %v", data, err)
	}
	res := env.JSON(t)
	if res["output"] != out || res["bytes"] != float64(10) {
		t.Errorf("summary = %v", res)
	}
}

func TestInvokePaginates(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"1"}],"meta":{"next_token":"n"}}`)
	env.Fake.PushJSON(200, `{"data":[{"id":"2"}],"meta":{}}`)
	inv := &app.Invocation{Op: op(t, "searchPostsRecent"), Values: map[string][]string{"query": {"x"}}, All: true}
	if err := env.App.Invoke(ctx, inv); err != nil {
		t.Fatal(err)
	}
	res := env.JSON(t)
	if !reflect.DeepEqual(res["meta"], map[string]any{"pages": float64(2), "result_count": float64(2)}) {
		t.Errorf("meta = %v", res["meta"])
	}
}

func TestParamAssignments(t *testing.T) {
	o := op(t, "updateRules")
	vals := map[string][]string{}
	if err := app.ParseParamAssignments(o, []string{"dry_run=true", "delete-all=false", "brand_new=1"}, vals); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"dry_run": {"true"}, "delete_all": {"false"}, "brand_new": {"1"}}
	if !reflect.DeepEqual(vals, want) {
		t.Errorf("vals = %v", vals)
	}
	for _, bad := range []string{"noequals", "=1"} {
		if err := app.ParseParamAssignments(o, []string{bad}, vals); xerr.ExitCode(err) != 2 {
			t.Errorf("%q err = %v", bad, err)
		}
	}
}

// The spec's enums are incomplete (live: post.fields=author_id works) and
// the API accepts legacy names (tweet.fields): warn on stderr, record the
// warning in the preview, and send.
func TestSpecMismatchWarnsAndSends(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	inv := &app.Invocation{Op: op(t, "getUsersBookmarks"), Values: map[string][]string{
		"id": {"123"}, "post.fields": {"created_at,author_id"}, "max_results": {"500"}, "tweet.fields": {"author_id"},
	}}
	if err := env.App.Invoke(ctx, inv); !errors.Is(err, app.ErrDryRun) {
		t.Fatalf("err = %v", err)
	}
	p := env.JSON(t)
	q := p["query"].(map[string]any)
	if q["post.fields"] != "created_at,author_id" || q["max_results"] != "500" || q["tweet.fields"] != "author_id" {
		t.Errorf("query = %v", q)
	}
	warns, _ := p["warnings"].([]any)
	if len(warns) != 3 {
		t.Fatalf("preview warnings = %v", p["warnings"])
	}
	lines := strings.Split(strings.TrimSpace(env.ErrOut.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "xcli: warning: ") || !strings.Contains(env.ErrOut.String(), `"author_id"`) {
		t.Errorf("stderr = %q", env.ErrOut.String())
	}
	if strings.Contains(env.ErrOut.String(), "public_metrics") {
		t.Errorf("warning lists the allowed values: %q", env.ErrOut.String())
	}

	// Without --dry-run the request really goes out (after GET resolution).
	live := apptest.NewApp(t)
	live.Fake.PushJSON(200, `{"data":{"id":"42","username":"me"}}`)
	live.Fake.PushJSON(200, `{"data":[]}`)
	inv.Strict = false
	inv.Values["id"] = []string{"me"}
	if err := live.App.Invoke(ctx, inv); err != nil {
		t.Fatal(err)
	}
	if r := live.Fake.Last(); r.Path != "/2/users/42/bookmarks" || r.Query.Get("post.fields") != "created_at,author_id" || r.Query.Get("tweet.fields") != "author_id" {
		t.Errorf("sent %s %v", r.Path, r.Query)
	}

	strict := apptest.NewApp(t, apptest.WithDryRun())
	inv.Strict = true
	if err := strict.App.Invoke(ctx, inv); xerr.ExitCode(err) != 2 || strict.Fake.Calls() != 0 || strict.Out.Len() != 0 {
		t.Errorf("strict: err=%v calls=%d out=%q", err, strict.Fake.Calls(), strict.Out.String())
	}
}
