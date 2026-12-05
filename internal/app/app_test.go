package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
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

var ctx = context.Background()

func TestGuardBlocksWritesWithoutYes(t *testing.T) {
	env := apptest.NewApp(t)
	_, err := env.App.Call(ctx, "createPosts", app.CallInput{JSONBody: map[string]any{"text": "hi"}})
	if xerr.ExitCode(err) != 3 {
		t.Fatalf("err = %v, want confirmation (exit 3)", err)
	}
	if env.Fake.Calls() != 0 {
		t.Fatalf("fake saw %d calls without --yes", env.Fake.Calls())
	}
	e, _ := xerr.As(err)
	p, ok := e.Details["request"].(app.Preview)
	if !ok || p.Method != "POST" || p.Path != "/2/tweets" || p.Operation != "createPosts" {
		t.Errorf("preview = %+v", e.Details["request"])
	}
	if env.Out.Len() != 0 {
		t.Errorf("guard wrote to stdout: %s", env.Out.String())
	}
}

func TestGuardAllowsGetAndYes(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"1"}}`)
	if _, err := env.App.Call(ctx, "getUsersById", app.CallInput{PathParams: map[string]string{"id": "1"}}); err != nil {
		t.Fatal(err)
	}
	env2 := apptest.NewApp(t, apptest.WithYes())
	env2.Fake.PushJSON(201, `{"data":{"id":"9","text":"hi"}}`)
	out, err := env2.App.Call(ctx, "createPosts", app.CallInput{JSONBody: map[string]any{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["data"].(map[string]any)["id"] != "9" {
		t.Errorf("payload = %v", out)
	}
	req := env2.Fake.Last()
	if req.Method != "POST" || req.Path != "/2/tweets" || !reflect.DeepEqual(req.Schemes, []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}) {
		t.Errorf("request = %+v", req)
	}
}

func TestGuardRawSend(t *testing.T) {
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD", "delete"} {
		env := apptest.NewApp(t)
		_, err := env.App.Send(ctx, nil, &xapi.Request{Method: m, Path: "/2/x"})
		if xerr.ExitCode(err) != 3 || env.Fake.Calls() != 0 {
			t.Errorf("%s: err=%v calls=%d", m, err, env.Fake.Calls())
		}
	}
}

func TestDryRunDoesNoIO(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	_, err := env.App.Call(ctx, "deletePosts", app.CallInput{PathParams: map[string]string{"id": "5"}})
	if !errors.Is(err, app.ErrDryRun) {
		t.Fatalf("err = %v, want ErrDryRun", err)
	}
	if env.Fake.Calls() != 0 {
		t.Fatalf("dry run made %d calls", env.Fake.Calls())
	}
	p := env.JSON(t)
	if p["dry_run"] != true || p["method"] != "DELETE" || p["url"] != "https://api.x.com/2/tweets/5" || p["auth"] != "oauth1" {
		t.Errorf("preview = %v", p)
	}
}

// A dry run looks nothing up. A numeric id and a cached identity resolve
// locally; "me" and a @handle that are not cached show as a placeholder that
// cannot pass for an id, with a warning saying how the real run resolves it.
func TestDryRunUserReferences(t *testing.T) {
	cases := []struct {
		name, ref, cache, path, warn string
	}{
		{"numeric", "2244", "", "/2/users/2244/bookmarks", ""},
		{"uncached me", "me", "", "/2/users/{id of me}/bookmarks", "GET /2/users/me (getUsersMe)"},
		{"cached me", "me", "me", "/2/users/777/bookmarks", ""},
		{"handle", "@Bob_1", "", "/2/users/{id of @Bob_1}/bookmarks", "@Bob_1 is looked up with GET /2/users/by/username/Bob_1 (getUsersByUsername)"},
		{"bare handle", "bob", "", "/2/users/{id of @bob}/bookmarks", "getUsersByUsername"},
		{"cached handle", "@bob", "handle:bob", "/2/users/888/bookmarks", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := apptest.NewApp(t, apptest.WithDryRun())
			switch c.cache {
			case "me":
				// Cache the identity the way a real run does, then dry-run.
				env.App.Opts.DryRun = false
				env.Fake.PushJSON(200, `{"data":{"id":"777","username":"alice"}}`)
				if _, _, err := env.App.Me(ctx); err != nil {
					t.Fatal(err)
				}
				env.App.Opts.DryRun = true
			case "handle:bob":
				env.App.Opts.DryRun = false
				env.Fake.PushJSON(200, `{"data":{"id":"888","username":"bob"}}`)
				if _, err := env.App.UserID(ctx, "@bob"); err != nil {
					t.Fatal(err)
				}
				env.App.Opts.DryRun = true
			}
			calls := env.Fake.Calls()
			_, err := env.App.Call(ctx, "getUsersBookmarks", app.CallInput{PathParams: map[string]string{"id": c.ref}})
			if !errors.Is(err, app.ErrDryRun) || env.Fake.Calls() != calls {
				t.Fatalf("err=%v calls=%d", err, env.Fake.Calls()-calls)
			}
			p := env.JSON(t)
			if p["path"] != c.path || p["url"] != "https://api.x.com"+c.path {
				t.Errorf("path %v url %v, want %s", p["path"], p["url"], c.path)
			}
			warns, _ := p["warnings"].([]any)
			if c.warn == "" {
				if len(warns) != 0 {
					t.Errorf("warnings %v, want none", warns)
				}
				return
			}
			if len(warns) != 1 || !strings.Contains(warns[0].(string), c.warn) || !strings.Contains(warns[0].(string), "is not a real id") {
				t.Errorf("warnings %v, want one containing %q", warns, c.warn)
			}
			if !strings.Contains(env.ErrOut.String(), "xcli: warning: {id of ") {
				t.Errorf("stderr %q", env.ErrOut.String())
			}
		})
	}
}

// UserID in a dry run: placeholders, never a lookup; a bad reference is
// still a usage error; a placeholder passed back in is kept.
func TestDryRunUserID(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	for ref, want := range map[string]string{"42": "42", "me": "{id of me}", "@x": "{id of @x}", "{id of @x}": "{id of @x}"} {
		if got, err := env.App.UserID(ctx, ref); err != nil || got != want {
			t.Errorf("UserID(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
	if _, err := env.App.UserID(ctx, "not a user!"); xerr.ExitCode(err) != 2 {
		t.Errorf("bad reference: %v", err)
	}
	if env.Fake.Calls() != 0 {
		t.Errorf("%d lookups in a dry run", env.Fake.Calls())
	}
	// A real run never accepts a placeholder as a reference.
	env.App.Opts.DryRun = false
	if _, err := env.App.UserID(ctx, "{id of @x}"); xerr.ExitCode(err) != 2 || env.Fake.Calls() != 0 {
		t.Errorf("placeholder outside a dry run: %v", err)
	}
}

// A write the guard refuses (no --yes, no --dry-run) sends nothing, not even
// a lookup: a cached id shows as the real id, anything else as a placeholder.
func TestConfirmationPreviewUserReferences(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"777","username":"alice"}}`)
	if _, _, err := env.App.Me(ctx); err != nil {
		t.Fatal(err)
	}
	calls := env.Fake.Calls()
	_, err := env.App.Call(ctx, "followUser", app.CallInput{PathParams: map[string]string{"id": "me"}, JSONBody: map[string]any{"target_user_id": "1"}})
	e, ok := xerr.As(err)
	if !ok || e.Kind != xerr.KindConfirmation || env.Fake.Calls() != calls {
		t.Fatalf("err=%v calls=%d", err, env.Fake.Calls()-calls)
	}
	if p := e.Details["request"].(app.Preview); p.Path != "/2/users/777/following" || len(p.Warnings) != 0 {
		t.Errorf("cached me: path %s warnings %v", p.Path, p.Warnings)
	}

	env = apptest.NewApp(t)
	_, err = env.App.Call(ctx, "followUser", app.CallInput{PathParams: map[string]string{"id": "@bob"}, JSONBody: map[string]any{"target_user_id": "1"}})
	e, _ = xerr.As(err)
	if p := e.Details["request"].(app.Preview); env.Fake.Calls() != 0 || p.Path != "/2/users/{id of @bob}/following" || len(p.Warnings) != 1 {
		t.Errorf("handle: calls %d path %s warnings %v", env.Fake.Calls(), p.Path, p.Warnings)
	}
}

// With --yes the reference is resolved for real before the write.
func TestRealSendResolvesHandle(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithYes())
	env.Fake.PushJSON(200, `{"data":{"id":"888","username":"bob"}}`)
	env.Fake.PushJSON(200, `{"data":{"following":true}}`)
	if _, err := env.App.Call(ctx, "followUser", app.CallInput{PathParams: map[string]string{"id": "@bob"}, JSONBody: map[string]any{"target_user_id": "1"}}); err != nil {
		t.Fatal(err)
	}
	if got := env.Fake.Last().Path; got != "/2/users/888/following" {
		t.Errorf("path %s", got)
	}
}

func TestAuthOptions(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithOptions(app.Options{Auth: xapi.Bearer, Wait: true}))
	if _, err := env.App.Call(ctx, "getUsersById", app.CallInput{PathParams: map[string]string{"id": "1"}}); err != nil {
		t.Fatal(err)
	}
	if r := env.Fake.Last(); r.Auth != xapi.Bearer || !r.WaitOnRateLimit {
		t.Errorf("auth=%q wait=%v", r.Auth, r.WaitOnRateLimit)
	}
	env = apptest.NewApp(t)
	if _, err := env.App.Call(ctx, "getOpenApiSpec", app.CallInput{}); err != nil {
		t.Fatal(err)
	}
	if r := env.Fake.Last(); r.Auth != xapi.None {
		t.Errorf("unsecured op auth = %q, want none", r.Auth)
	}
}

// opResolver records which resolver Preview used.
type opResolver struct {
	*apptest.FakeRequester
	gotOp string
}

func (r *opResolver) ResolveSchemeFor(op string, s []xapi.Scheme, sc []string, a xapi.Scheme) (xapi.Scheme, error) {
	r.gotOp = op
	return "", xerr.Authf("run xcli auth login --for %s", op)
}

func TestOperationNamedInRequestAndPreview(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithYes())
	if _, err := env.App.Call(ctx, "getUsersById", app.CallInput{PathParams: map[string]string{"id": "1"}}); err != nil {
		t.Fatal(err)
	}
	if got := env.Fake.Last().Operation; got != "getUsersById" {
		t.Errorf("req.Operation = %q", got)
	}

	r := &opResolver{FakeRequester: apptest.NewFakeRequester()}
	dry := apptest.NewApp(t, apptest.WithDryRun())
	dry.App.NewClient = func() (xapi.Requester, error) { return r, nil }
	if _, err := dry.App.Call(ctx, "createUsersBookmark", app.CallInput{PathParams: map[string]string{"id": "1"}, JSONBody: map[string]any{}}); !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	p := dry.JSON(t)
	if r.gotOp != "createUsersBookmark" || !strings.Contains(p["auth_error"].(string), "--for createUsersBookmark") {
		t.Errorf("resolver op %q, preview %v", r.gotOp, p["auth_error"])
	}
}

func TestParseScheme(t *testing.T) {
	for in, want := range map[string]xapi.Scheme{"": xapi.Auto, "auto": xapi.Auto, "OAuth1": xapi.OAuth1, "oauth2": xapi.OAuth2, "bearer": xapi.Bearer, "none": xapi.None} {
		got, err := app.ParseScheme(in)
		if err != nil || got != want {
			t.Errorf("ParseScheme(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := app.ParseScheme("basic"); xerr.ExitCode(err) != 2 {
		t.Errorf("invalid scheme err = %v", err)
	}
}

func TestBuildPathEncodes(t *testing.T) {
	reg, _ := spec.Embedded()
	op, _ := reg.Get("dmConversationsMediaDownload")
	got, err := app.BuildPath(op, map[string]string{"dm_id": "a/b", "media_id": "1 2", "resource_id": "x?y#z"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "/2/dm_conversations/media/a%2Fb/1%202/x%3Fy%23z"; got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
	if _, err := app.BuildPath(op, map[string]string{"dm_id": "1"}); xerr.ExitCode(err) != 2 {
		t.Errorf("missing param err = %v", err)
	}
}

func TestUserIDResolution(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"42","username":"Me"}}`)
	env.Fake.PushJSON(200, `{"data":{"id":"7","username":"jack"}}`)
	a := env.App
	for _, tc := range []struct{ ref, want string }{
		{"me", "42"}, {"me", "42"}, {"@jack", "7"}, {"jack", "7"}, {"JACK", "7"}, {"@me", "42"}, {"123", "123"},
	} {
		got, err := a.UserID(ctx, tc.ref)
		if err != nil || got != tc.want {
			t.Errorf("UserID(%q) = %q, %v; want %q", tc.ref, got, err, tc.want)
		}
	}
	if env.Fake.Calls() != 2 {
		t.Errorf("calls = %d, want 2 (cached afterwards)", env.Fake.Calls())
	}
	if reqs := env.Fake.Requests; reqs[0].Path != "/2/users/me" || reqs[1].Path != "/2/users/by/username/jack" {
		t.Errorf("paths = %s, %s", reqs[0].Path, reqs[1].Path)
	}
	if _, err := a.UserID(ctx, "not a handle!"); xerr.ExitCode(err) != 2 {
		t.Errorf("bad ref err = %v", err)
	}

	// Expired cache entries are fetched again.
	later := apptest.NewApp(t, apptest.WithNow(time.Now().Add(48*time.Hour)))
	later.App.Home = env.Home
	later.Fake.PushJSON(200, `{"data":{"id":"8","username":"jack"}}`)
	if got, _ := later.App.UserID(ctx, "@jack"); got != "8" {
		t.Errorf("after TTL = %q, want refetch", got)
	}

	missing := apptest.NewApp(t)
	missing.Fake.PushJSON(200, `{"errors":[{"title":"Not Found Error"}]}`)
	if _, err := missing.App.UserID(ctx, "@ghost"); xerr.ExitCode(err) != 5 {
		t.Errorf("missing user err = %v", err)
	}
}

func TestMeResolvedBeforeRealSend(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithYes())
	env.Fake.PushJSON(200, `{"data":{"id":"42","username":"me"}}`)
	env.Fake.PushJSON(200, `{"data":{"bookmarked":true}}`)
	if _, err := env.App.Call(ctx, "createUsersBookmark", app.CallInput{PathParams: map[string]string{"id": "me"}, JSONBody: map[string]any{"tweet_id": "1"}}); err != nil {
		t.Fatal(err)
	}
	if p := env.Fake.Last().Path; p != "/2/users/42/bookmarks" {
		t.Errorf("path = %q", p)
	}
	// Without --yes nothing is resolved and nothing is sent.
	blocked := apptest.NewApp(t)
	_, err := blocked.App.Call(ctx, "createUsersBookmark", app.CallInput{PathParams: map[string]string{"id": "me"}, JSONBody: map[string]any{"tweet_id": "1"}})
	if xerr.ExitCode(err) != 3 || blocked.Fake.Calls() != 0 {
		t.Errorf("err=%v calls=%d", err, blocked.Fake.Calls())
	}
}

func TestParsePostID(t *testing.T) {
	ok := map[string]string{
		"20":                                      "20",
		" 1234567890123456789 ":                   "1234567890123456789",
		"https://x.com/jack/status/20":            "20",
		"https://twitter.com/jack/status/20?s=1":  "20",
		"x.com/jack/status/20/photo/1":            "20",
		"https://mobile.twitter.com/a_b/status/5": "5",
		"https://x.com/i/web/status/77":           "77",
		"https://www.x.com/i/status/78":           "78",
		"HTTPS://X.COM/Jack/STATUS/21":            "21",
	}
	for in, want := range ok {
		got, err := app.ParsePostID(in)
		if err != nil || got != want {
			t.Errorf("ParsePostID(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "abc", "https://example.com/jack/status/20", "https://x.com/jack", "12345678901234567890"} {
		if _, err := app.ParsePostID(in); xerr.ExitCode(err) != 2 {
			t.Errorf("ParsePostID(%q) err = %v", in, err)
		}
	}
}

func TestPaginateMerges(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"1"},{"id":"2"}],"includes":{"users":[{"id":"u1"}],"media":[{"media_key":"m1"}]},"meta":{"result_count":2,"next_token":"t2"}}`)
	env.Fake.PushJSON(200, `{"data":[{"id":"3"}],"includes":{"users":[{"id":"u1"},{"id":"u2"}],"media":[{"media_key":"m1"},{"media_key":"m2"}]},"errors":[{"title":"partial"}],"meta":{"result_count":1}}`)
	out, err := env.App.Paginate(ctx, "searchPostsRecent", app.CallInput{Query: url.Values{"query": {"x"}}}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	want := `{"data":[{"id":"1"},{"id":"2"},{"id":"3"}],"errors":[{"title":"partial"}],"includes":{"media":[{"media_key":"m1"},{"media_key":"m2"}],"users":[{"id":"u1"},{"id":"u2"}]},"meta":{"pages":2,"result_count":3}}`
	if string(b) != want {
		t.Errorf("merged =\n%s\nwant\n%s", b, want)
	}
	if got := env.Fake.Requests[1].Query.Get("pagination_token"); got != "t2" {
		t.Errorf("second page token = %q", got)
	}
	if env.ErrOut.Len() != 0 {
		t.Errorf("unexpected note: %s", env.ErrOut.String())
	}
}

func TestPaginateLimitAndMaxPages(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"1"},{"id":"2"},{"id":"3"}],"meta":{"next_token":"a"}}`)
	env.Fake.PushJSON(200, `{"data":[{"id":"4"},{"id":"5"},{"id":"6"}],"meta":{"next_token":"b"}}`)
	out, err := env.App.Paginate(ctx, "getUsersFollowers", app.CallInput{PathParams: map[string]string{"id": "1"}}, 5, 10)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(out["data"].([]any)); n != 5 {
		t.Errorf("items = %d, want 5", n)
	}
	meta := out["meta"].(map[string]any)
	if meta["next_token"] != "b" || meta["pages"] != 2 {
		t.Errorf("meta = %v", meta)
	}
	// max_results sized to the limit, within the parameter's bounds (1..1000).
	if got := env.Fake.Requests[0].Query.Get("max_results"); got != "5" {
		t.Errorf("first max_results = %q", got)
	}
	if got := env.Fake.Requests[1].Query.Get("max_results"); got != "2" {
		t.Errorf("second max_results = %q", got)
	}
	if !strings.Contains(env.ErrOut.String(), "--pagination-token b") {
		t.Errorf("stderr note = %q", env.ErrOut.String())
	}

	env = apptest.NewApp(t)
	for i := 0; i < 5; i++ {
		env.Fake.PushJSON(200, `{"data":[{"id":"x"}],"meta":{"next_token":"n"}}`)
	}
	out, _ = env.App.Paginate(ctx, "getUsersFollowers", app.CallInput{PathParams: map[string]string{"id": "1"}}, 0, 3)
	if env.Fake.Calls() != 3 || out["meta"].(map[string]any)["pages"] != 3 {
		t.Errorf("max pages: calls=%d meta=%v", env.Fake.Calls(), out["meta"])
	}
}

func TestPaginateQuietNextToken(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":[{"id":"1"}],"meta":{"next_token":"a"}}`)
	out, err := env.App.Paginate(ctx, "getUsersFollowers", app.CallInput{PathParams: map[string]string{"id": "1"}, QuietNextToken: true}, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if out["meta"].(map[string]any)["next_token"] != "a" || env.ErrOut.Len() != 0 {
		t.Errorf("meta = %v, stderr = %q", out["meta"], env.ErrOut.String())
	}
}

func TestRefreshMe(t *testing.T) {
	env := apptest.NewApp(t)
	env.Fake.PushJSON(200, `{"data":{"id":"42","username":"old","name":"N"}}`)
	env.Fake.PushJSON(200, `{"data":{"id":"42","username":"new","name":"N"}}`)
	if id, name, err := env.App.Me(ctx); err != nil || id != "42" || name != "old" {
		t.Fatalf("Me = %s %s %v", id, name, err)
	}
	id, name, payload, err := env.App.RefreshMe(ctx)
	if err != nil || id != "42" || name != "new" || payload["data"].(map[string]any)["name"] != "N" || env.Fake.Calls() != 2 {
		t.Fatalf("RefreshMe = %s %s %v %v calls=%d", id, name, payload, err, env.Fake.Calls())
	}
	// Me and handle lookups now serve the refreshed identity from cache.
	if _, name, _ := env.App.Me(ctx); name != "new" {
		t.Errorf("Me after refresh = %q", name)
	}
	if got, _ := env.App.UserID(ctx, "@new"); got != "42" || env.Fake.Calls() != 2 {
		t.Errorf("UserID(@new) = %q, calls %d", got, env.Fake.Calls())
	}
	// Missing id: API error, payload returned, nothing cached.
	bad := apptest.NewApp(t)
	bad.Fake.PushJSON(200, `{"errors":[{"title":"x"}]}`)
	if _, _, p, err := bad.App.RefreshMe(ctx); xerr.ExitCode(err) != 5 || p == nil {
		t.Errorf("no id: %v %v", p, err)
	}
	// Dry run: preview only, nothing cached, no call.
	dry := apptest.NewApp(t, apptest.WithDryRun())
	if _, _, _, err := dry.App.RefreshMe(ctx); !errors.Is(err, app.ErrDryRun) || dry.Fake.Calls() != 0 {
		t.Errorf("dry run: %v calls=%d", err, dry.Fake.Calls())
	}
}

func TestPaginateDryRun(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	_, err := env.App.Paginate(ctx, "searchPostsRecent", app.CallInput{Query: url.Values{"query": {"x"}}}, 10, 3)
	if !errors.Is(err, app.ErrDryRun) || env.Fake.Calls() != 0 {
		t.Errorf("err=%v calls=%d", err, env.Fake.Calls())
	}
}

func TestStatePersists(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "home")
	s := app.NewState(dir)
	var v map[string]int
	if s.Get("k", &v) {
		t.Fatal("empty state returned a value")
	}
	if err := s.Set("k", map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if !app.NewState(dir).Get("k", &v) || v["a"] != 1 {
		t.Errorf("value = %v", v)
	}
	if err := s.Set("k", nil); err != nil || s.Get("k", &v) {
		t.Errorf("delete failed: %v", err)
	}
	st, _ := os.Stat(dir)
	fi, _ := os.Stat(s.Path())
	if st.Mode().Perm() != 0o700 || fi.Mode().Perm() != 0o600 {
		t.Errorf("modes dir=%v file=%v", st.Mode().Perm(), fi.Mode().Perm())
	}
	if err := os.WriteFile(s.Path(), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.Get("k", &v) {
		t.Error("corrupt state should read as empty")
	}
	if err := s.Set("x", 1); err != nil {
		t.Errorf("Set over corrupt file: %v", err)
	}
}

func TestPreviewQueryEncoding(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithDryRun())
	env.App.BaseURL = "http://127.0.0.1:9999/"
	_, err := env.App.Send(ctx, nil, &xapi.Request{Method: "GET", Path: "2/tweets/search/recent", Query: url.Values{"query": {"a b+c"}, "max_results": {"10"}}})
	if !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	if u := env.JSON(t)["url"]; u != "http://127.0.0.1:9999/2/tweets/search/recent?max_results=10&query=a%20b%2Bc" {
		t.Errorf("url = %v", u)
	}
}

func TestPreviewRedacts(t *testing.T) {
	env := apptest.NewApp(t)
	p := env.App.Preview(nil, &xapi.Request{
		Method:  "POST",
		Path:    "/2/oauth2/token",
		Query:   url.Values{"client_secret": {"s3cr3t"}, "q": {"ok"}},
		Form:    url.Values{"refresh_token": {"r3fr3sh"}},
		Headers: map[string]string{"Authorization": "Bearer abc", "Content-Type": "x"},
	})
	b, _ := json.Marshal(p)
	for _, secret := range []string{"s3cr3t", "r3fr3sh", "Bearer abc"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("preview leaks %q: %s", secret, b)
		}
	}
	if !strings.Contains(string(b), `"q":"ok"`) {
		t.Errorf("preview lost a normal value: %s", b)
	}
}
