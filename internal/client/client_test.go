package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

var oauth1Vals = map[string]string{
	"api_key": "CKEY", "api_secret": "CSECRET-zz", "access_token": "123-ATOKEN", "access_token_secret": "ATSECRET-yy",
}

type recorded struct {
	Method, Path, RawQuery, Auth, UA, ContentType string
	Body                                          []byte
	Form                                          url.Values
}

type server struct {
	*httptest.Server
	mu      sync.Mutex
	reqs    []recorded
	handler func(w http.ResponseWriter, r *http.Request, n int)
}

func newServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int)) *server {
	s := &server{handler: h}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		rec := recorded{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Auth: r.Header.Get("Authorization"),
			UA: r.Header.Get("User-Agent"), ContentType: r.Header.Get("Content-Type"), Body: body}
		if strings.HasPrefix(rec.ContentType, "application/x-www-form-urlencoded") {
			rec.Form, _ = url.ParseQuery(string(body))
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, rec)
		n := len(s.reqs)
		s.mu.Unlock()
		s.handler(w, r, n)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) requests() []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]recorded(nil), s.reqs...)
}

type sleeps struct {
	mu sync.Mutex
	d  []time.Duration
}

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.d = append(s.d, d)
	s.mu.Unlock()
	return ctx.Err()
}

func newClient(t *testing.T, base string, vals map[string]string, extra ...Option) (*Client, *auth.MemoryStore, *sleeps, *bytes.Buffer) {
	t.Helper()
	st := auth.NewMemoryStore(vals)
	sl := &sleeps{}
	errOut := &bytes.Buffer{}
	opts := append([]Option{WithBaseURL(base), WithSleep(sl.sleep), WithErrOut(errOut), WithVersion("1.2.3"),
		WithClock(func() time.Time { return time.Unix(1700000000, 0) }), WithNonce(func() string { return "NONCE" })}, extra...)
	return New(st, opts...), st, sl, errOut
}

func okJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// verifyOAuth1 recomputes the signature from what arrived on the wire.
func verifyOAuth1(t *testing.T, base string, r recorded, creds auth.OAuth1Credentials) {
	t.Helper()
	if !strings.HasPrefix(r.Auth, "OAuth ") {
		t.Fatalf("no OAuth header: %q", r.Auth)
	}
	oauth := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(r.Auth, "OAuth "), ", ") {
		k, v, _ := strings.Cut(part, "=")
		dv, _ := url.PathUnescape(strings.Trim(v, `"`))
		oauth[k] = dv
	}
	var params []auth.Param
	q, _ := url.ParseQuery(r.RawQuery)
	for _, vs := range []url.Values{q, r.Form} {
		for k, list := range vs {
			for _, v := range list {
				params = append(params, auth.Param{Key: k, Value: v})
			}
		}
	}
	for k, v := range oauth {
		params = append(params, auth.Param{Key: k, Value: v})
	}
	u, _ := url.Parse(base + r.Path)
	want := auth.HMACSHA1Signature(auth.SignatureBaseString(r.Method, u, params), creds.ConsumerSecret, creds.TokenSecret)
	if oauth["oauth_signature"] != want {
		t.Fatalf("signature mismatch: got %s want %s", oauth["oauth_signature"], want)
	}
	if oauth["oauth_consumer_key"] != creds.ConsumerKey || oauth["oauth_token"] != creds.Token {
		t.Fatalf("wrong key/token in header")
	}
}

func TestDoOAuth1SignsQueryAndForm(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		okJSON(w, map[string]any{"data": map[string]string{"id": "1"}})
	})
	c, _, _, _ := newClient(t, srv.URL, oauth1Vals)
	creds := auth.OAuth1Credentials{ConsumerKey: "CKEY", ConsumerSecret: "CSECRET-zz", Token: "123-ATOKEN", TokenSecret: "ATSECRET-yy"}

	resp, err := c.Do(context.Background(), &xapi.Request{Method: "GET", Path: "/2/tweets/search/recent",
		Query: url.Values{"query": {"from:x has:links -is:retweet (a OR b)"}, "tweet.fields": {"created_at,author_id"}, "emoji": {"🎉 ~*!+"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != 200 || resp.Scheme != xapi.OAuth1 {
		t.Fatalf("resp = %d %s", resp.Status, resp.Scheme)
	}
	var payload map[string]any
	if err := resp.JSON(&payload); err != nil {
		t.Fatal(err)
	}
	r := srv.requests()[0]
	if strings.Contains(r.RawQuery, "+") {
		t.Fatalf("query used '+' for space: %s", r.RawQuery)
	}
	verifyOAuth1(t, srv.URL, r, creds)
	if r.UA != "xcli/1.2.3" {
		t.Fatalf("UA = %q", r.UA)
	}

	// Form body: signed. JSON body: not signed (still a valid signature over query only).
	_, err = c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/1.1/x", Query: url.Values{"a": {"1"}}, Form: url.Values{"status": {"Hello Ladies + Gentlemen!"}, "e": {""}}})
	if err != nil {
		t.Fatal(err)
	}
	r = srv.requests()[1]
	if r.Form.Get("status") != "Hello Ladies + Gentlemen!" {
		t.Fatalf("form = %v", r.Form)
	}
	verifyOAuth1(t, srv.URL, r, creds)

	_, err = c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/tweets", JSONBody: map[string]string{"text": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	r = srv.requests()[2]
	if r.ContentType != "application/json" || string(r.Body) != `{"text":"hi"}` {
		t.Fatalf("json body = %s %s", r.ContentType, r.Body)
	}
	verifyOAuth1(t, srv.URL, r, creds)
}

func TestBuildURL(t *testing.T) {
	c := New(auth.NewMemoryStore(nil), WithBaseURL("https://api.x.com"))
	tests := []struct {
		path  string
		query url.Values
		want  string
		code  int
	}{
		{"/2/users/me", nil, "https://api.x.com/2/users/me", 0},
		{"2/users/me", url.Values{"user.fields": {"id,name"}}, "https://api.x.com/2/users/me?user.fields=id%2Cname", 0},
		{"/2/tweets?ids=1", url.Values{"x": {"a b"}}, "https://api.x.com/2/tweets?ids=1&x=a%20b", 0},
		{"https://upload.x.com/1.1/media/upload.json", nil, "https://upload.x.com/1.1/media/upload.json", 0},
		{"https://api.twitter.com/2/tweets", nil, "https://api.twitter.com/2/tweets", 0},
		{"https://evil.com/2/tweets", nil, "", 2},
		{"https://x.com.evil.com/2/tweets", nil, "", 2},
		{"https://evilx.com/", nil, "", 2},
		{"http://api.x.com/2/tweets", nil, "", 2},
		{"https://user:pw@api.x.com/2/tweets", nil, "", 2},
		{"", nil, "", 2},
	}
	for _, tt := range tests {
		u, err := c.buildURL(tt.path, tt.query)
		if tt.code != 0 {
			if xerr.ExitCode(err) != tt.code {
				t.Errorf("buildURL(%q) err = %v, want exit %d", tt.path, err, tt.code)
			}
			continue
		}
		if err != nil || u.String() != tt.want {
			t.Errorf("buildURL(%q) = %v, %v; want %s", tt.path, u, err, tt.want)
		}
	}
}

func TestBaseURLValidation(t *testing.T) {
	cases := []struct {
		base string
		ok   bool
	}{
		{"https://api.x.com", true},
		{"https://api.x.com/", true},
		{"http://127.0.0.1:8080", true},
		{"http://localhost:1", true},
		{"http://[::1]:1", true},
		{"http://api.x.com", false},
		{"ftp://api.x.com", false},
		{"api.x.com", false},
		{"https://api.x.com?x=1", false},
	}
	for _, cs := range cases {
		// parseBase only: a valid base must never be dialled from a test.
		_, err := parseBase(cs.base)
		if cs.ok != (err == nil) || (err != nil && xerr.ExitCode(err) != 2) {
			t.Errorf("base %q: err = %v", cs.base, err)
		}
	}
	t.Setenv("XCLI_BASE_URL", "http://127.0.0.1:9")
	if got := New(auth.NewMemoryStore(nil)).BaseURL(); got != "http://127.0.0.1:9" {
		t.Fatalf("XCLI_BASE_URL ignored: %s", got)
	}
	if got := New(auth.NewMemoryStore(nil), WithBaseURL("https://api.x.com")).BaseURL(); got != "https://api.x.com" {
		t.Fatalf("option should win: %s", got)
	}
}

func TestOneBodyKind(t *testing.T) {
	c := New(auth.NewMemoryStore(nil), WithBaseURL("http://127.0.0.1:9"))
	_, err := c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/x", JSONBody: map[string]any{}, Form: url.Values{}, Auth: xapi.None})
	if xerr.ExitCode(err) != 2 {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveScheme(t *testing.T) {
	o2 := `{"access_token":"A","refresh_token":"R","scope":["tweet.read","users.read"]}`
	withO2 := map[string]string{"oauth2_token": o2, "oauth2_client_id": "cid"}
	both := map[string]string{"oauth2_token": o2}
	for k, v := range oauth1Vals {
		both[k] = v
	}
	tests := []struct {
		name    string
		vals    map[string]string
		schemes []xapi.Scheme
		scopes  []string
		forced  xapi.Scheme
		want    xapi.Scheme
		errHas  []string
		code    int
	}{
		{"oauth1 first", both, nil, nil, "", xapi.OAuth1, nil, 0},
		{"oauth2 only op", both, []xapi.Scheme{xapi.OAuth2}, []string{"tweet.read"}, "", xapi.OAuth2, nil, 0},
		{"bearer derivable from key", oauth1Vals, []xapi.Scheme{xapi.Bearer}, nil, "", xapi.Bearer, nil, 0},
		{"bearer stored", map[string]string{"bearer_token": "B"}, nil, nil, xapi.Auto, xapi.Bearer, nil, 0},
		{"forced none", nil, nil, nil, xapi.None, xapi.None, nil, 0},
		{"forced oauth2 outside spec list", both, []xapi.Scheme{xapi.Bearer}, nil, xapi.OAuth2, xapi.OAuth2, nil, 0},
		{"op without security", nil, []xapi.Scheme{xapi.None}, nil, "", xapi.None, nil, 0},
		{"oauth2-only op, only oauth1 configured", oauth1Vals, []xapi.Scheme{xapi.OAuth2}, []string{"bookmark.read"}, "", "",
			[]string{"accepts oauth2", "configured: oauth1", "run `xcli auth login --scopes bookmark.read --client-id <CLIENT_ID>`"}, 4},
		{"missing scopes", withO2, []xapi.Scheme{xapi.OAuth2}, []string{"tweet.read", "users.read", "bookmark.write", "dm.write"}, "", "",
			[]string{"lacks the scope(s) bookmark.write, dm.write", "run `xcli auth login --add --scopes bookmark.write,dm.write` to add them"}, 4},
		{"missing scope, no client id", map[string]string{"oauth2_token": o2}, []xapi.Scheme{xapi.OAuth2}, []string{"calls.read"}, "", "",
			[]string{"`xcli auth login --add --scopes calls.read --client-id <CLIENT_ID>`"}, 4},
		{"missing scopes falls to oauth1", both, []xapi.Scheme{xapi.OAuth2, xapi.OAuth1}, []string{"dm.write"}, "", xapi.OAuth1, nil, 0},
		{"nothing configured, bearer op", nil, []xapi.Scheme{xapi.Bearer}, nil, "", "", []string{"configured: none", "`xcli auth bearer --token-stdin`"}, 4},
		{"nothing configured, user op", nil, []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}, nil, "", "", []string{"Fix: run `xcli auth setup`", "alternatively `xcli auth login --client-id <CLIENT_ID>` (oauth2)"}, 4},
		{"forced unconfigured", nil, nil, nil, xapi.OAuth1, "", []string{"--auth oauth1 was requested", "`xcli auth setup`"}, 4},
		{"forced bogus", nil, nil, nil, "basic", "", []string{"unknown auth scheme"}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(auth.NewMemoryStore(tt.vals), WithBaseURL("https://api.x.com"))
			got, err := c.ResolveScheme(tt.schemes, tt.scopes, tt.forced)
			if tt.code != 0 {
				if xerr.ExitCode(err) != tt.code {
					t.Fatalf("err = %v (exit %d), want exit %d", err, xerr.ExitCode(err), tt.code)
				}
				for _, s := range tt.errHas {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("error %q lacks %q", err.Error(), s)
					}
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	// Structured details for an agent.
	c := New(auth.NewMemoryStore(withO2), WithBaseURL("https://api.x.com"))
	_, err := c.ResolveScheme([]xapi.Scheme{xapi.OAuth2}, []string{"bookmark.write"}, "")
	e, _ := xerr.As(err)
	b, _ := json.Marshal(e)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["kind"] != "auth" || fmt.Sprint(m["missing_scopes"]) != "[bookmark.write]" || m["fix"] != "xcli auth login --add --scopes bookmark.write" {
		t.Fatalf("json = %s", b)
	}
}

func TestAvailable(t *testing.T) {
	c := New(auth.NewMemoryStore(map[string]string{"api_key": "k"}), WithBaseURL("https://api.x.com"))
	if got := c.Available(); got[xapi.OAuth1] || got[xapi.OAuth2] || got[xapi.Bearer] {
		t.Fatalf("Available = %v", got)
	}
}

func TestRetriesOnlyIdempotent(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if n <= 2 || r.Method == "POST" {
			w.WriteHeader(503)
			fmt.Fprint(w, `{"title":"Service Unavailable","detail":"try later"}`)
			return
		}
		okJSON(w, map[string]any{"ok": true})
	})
	c, _, sl, _ := newClient(t, srv.URL, map[string]string{"bearer_token": "B"})
	resp, err := c.Do(context.Background(), &xapi.Request{Path: "/2/x"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("GET: %v", err)
	}
	if len(srv.requests()) != 3 || fmt.Sprint(sl.d) != "[1s 2s]" {
		t.Fatalf("GET attempts %d sleeps %v", len(srv.requests()), sl.d)
	}
	_, err = c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/x", JSONBody: map[string]any{}})
	e, ok := xerr.As(err)
	if !ok || e.Kind != xerr.KindAPI || e.Status != 503 || e.Detail != "try later" || len(srv.requests()) != 4 {
		t.Fatalf("POST: err=%v attempts=%d", err, len(srv.requests()))
	}
}

func TestConnectionErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close() // nothing listens now
	for _, tc := range []struct {
		method string
		sleeps int
	}{{"GET", 2}, {"DELETE", 0}, {"POST", 0}} {
		c, _, sl, _ := newClient(t, base, map[string]string{"bearer_token": "SECRETBEARER"})
		_, err := c.Do(context.Background(), &xapi.Request{Method: tc.method, Path: "/2/x"})
		if xerr.ExitCode(err) != 7 {
			t.Fatalf("%s: err = %v", tc.method, err)
		}
		if len(sl.d) != tc.sleeps {
			t.Fatalf("%s: %d retries, want %d", tc.method, len(sl.d), tc.sleeps)
		}
		if strings.Contains(err.Error(), "SECRETBEARER") {
			t.Fatal("secret in error")
		}
	}
}

func TestAPIErrorShapes(t *testing.T) {
	bodies := map[string]struct {
		ct, body string
	}{
		"/problem": {"application/problem+json", `{"type":"https://api.twitter.com/2/problems/resource-not-found","title":"Not Found Error","detail":"Could not find tweet with id: [1].","status":404}`},
		"/errors":  {"application/json", `{"errors":[{"message":"You are not permitted to perform this action.","code":187}]}`},
		"/text":    {"text/plain", `oops`},
	}
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		b := bodies[r.URL.Path]
		w.Header().Set("Content-Type", b.ct)
		w.WriteHeader(404)
		fmt.Fprint(w, b.body)
	})
	c, _, _, _ := newClient(t, srv.URL, map[string]string{"bearer_token": "B"})
	cases := []struct{ path, title, detail string }{
		{"/problem", "Not Found Error", "Could not find tweet with id: [1]."},
		{"/errors", "", "You are not permitted to perform this action."},
		{"/text", "", "oops"},
	}
	for _, cs := range cases {
		_, err := c.Do(context.Background(), &xapi.Request{Method: "DELETE", Path: cs.path})
		e, ok := xerr.As(err)
		if !ok || e.ExitCode() != 5 || e.Status != 404 || e.Title != cs.title || e.Detail != cs.detail || e.Method != "DELETE" || e.Path != cs.path {
			t.Errorf("%s: %#v", cs.path, e)
		}
		if cs.path == "/errors" && len(e.Errors) != 1 {
			t.Errorf("errors not kept: %v", e.Errors)
		}
	}
}

func TestRateLimit(t *testing.T) {
	now := time.Unix(1700000000, 0)
	reset := now.Unix() + 120
	var mu sync.Mutex
	fails := 0
	setFails := func(n int) { mu.Lock(); fails = n; mu.Unlock() }
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.Header().Set("x-rate-limit-limit", "50")
		w.Header().Set("x-rate-limit-remaining", "0")
		w.Header().Set("x-rate-limit-reset", fmt.Sprint(reset))
		if r.URL.Path == "/far" {
			w.Header().Set("x-rate-limit-reset", fmt.Sprint(now.Unix()+3600))
		}
		mu.Lock()
		fail := fails > 0
		fails--
		mu.Unlock()
		if fail {
			w.WriteHeader(429)
			fmt.Fprint(w, `{"title":"Too Many Requests","detail":"Too Many Requests","type":"about:blank","status":429}`)
			return
		}
		okJSON(w, map[string]any{"ok": true})
	})
	c, _, sl, errOut := newClient(t, srv.URL, map[string]string{"bearer_token": "B"})
	setFails(1)
	_, err := c.Do(context.Background(), &xapi.Request{Path: "/2/x"})
	e, ok := xerr.As(err)
	if !ok || e.ExitCode() != 6 || e.ResetAt != reset || e.RetryAfter != 120 || !strings.Contains(e.Message, "--wait") || len(sl.d) != 0 {
		t.Fatalf("rate limit err = %#v", e)
	}
	// --wait: sleep until reset (+1s), retry once; POST too (a 429 was not processed).
	setFails(1)
	resp, err := c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/x", WaitOnRateLimit: true})
	if err != nil || resp.RateLimit == nil || resp.RateLimit.Limit != 50 {
		t.Fatalf("wait: %v", err)
	}
	if fmt.Sprint(sl.d) != "[2m1s]" || !strings.Contains(errOut.String(), "waiting 2m1s") {
		t.Fatalf("sleeps %v note %q", sl.d, errOut.String())
	}
	// Only once: a second 429 is returned.
	setFails(2)
	if _, err := c.Do(context.Background(), &xapi.Request{Path: "/2/x", WaitOnRateLimit: true}); xerr.ExitCode(err) != 6 {
		t.Fatalf("second 429: %v", err)
	}
	// Retry-After header wins; cap at 15 minutes.
	sl.d = nil
	setFails(1)
	if _, err := c.Do(context.Background(), &xapi.Request{Path: "/far", WaitOnRateLimit: true}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sl.d) != "[15m0s]" {
		t.Fatalf("cap: %v", sl.d)
	}
}

func TestOAuth2RefreshOnExpiryAnd401(t *testing.T) {
	var mu sync.Mutex
	valid := "AT2"
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/2/oauth2/token" {
			r.ParseForm()
			next := map[string]string{"RT1": "AT2", "RT2": "AT3"}[r.PostForm.Get("refresh_token")]
			if next == "" || r.PostForm.Get("client_id") != "cid" {
				w.WriteHeader(400)
				okJSON(w, map[string]string{"error": "invalid_request"})
				return
			}
			valid = next
			okJSON(w, map[string]any{"access_token": next, "refresh_token": "RT" + next[2:], "expires_in": 7200, "token_type": "bearer", "scope": "bookmark.read users.read"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+valid {
			w.WriteHeader(401)
			okJSON(w, map[string]any{"title": "Unauthorized", "detail": "Unauthorized", "status": 401})
			return
		}
		okJSON(w, map[string]any{"ok": true})
	})
	expired := `{"access_token":"AT1","refresh_token":"RT1","expires_at":1600000000,"scope":["bookmark.read","users.read"]}`
	c, st, _, _ := newClient(t, srv.URL, map[string]string{"oauth2_token": expired, "oauth2_client_id": "cid"})
	resp, err := c.Do(context.Background(), &xapi.Request{Path: "/2/users/me", Schemes: []xapi.Scheme{xapi.OAuth2}, Scopes: []string{"users.read"}})
	if err != nil || resp.Scheme != xapi.OAuth2 {
		t.Fatalf("expiry refresh: %v", err)
	}
	tok, _ := auth.LoadOAuth2Token(st)
	if tok.AccessToken != "AT2" || tok.RefreshToken != "RT2" {
		t.Fatalf("not persisted: %v", tok)
	}
	// Server-side revocation: 401 -> refresh once -> retry (even for POST).
	mu.Lock()
	valid = "something-else"
	mu.Unlock()
	if _, err := c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/x", JSONBody: map[string]any{}, Auth: xapi.OAuth2}); err != nil {
		t.Fatalf("401 refresh: %v", err)
	}
	tok, _ = auth.LoadOAuth2Token(st)
	if tok.AccessToken != "AT3" {
		t.Fatalf("not persisted after 401: %v", tok)
	}
	// Persistent 401: refresh only once, then an API error.
	mu.Lock()
	valid = "never"
	mu.Unlock()
	before := len(srv.requests())
	_, err = c.Do(context.Background(), &xapi.Request{Path: "/2/x", Auth: xapi.OAuth2})
	if xerr.ExitCode(err) == 0 {
		t.Fatal("expected error")
	}
	if n := len(srv.requests()) - before; n > 3 {
		t.Fatalf("%d requests; refresh must happen at most once", n)
	}
}

func TestBearerDerivation(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.URL.Path == "/oauth2/token" {
			okJSON(w, map[string]string{"token_type": "bearer", "access_token": "DERIVED"})
			return
		}
		okJSON(w, map[string]any{"ok": true})
	})
	c, st, _, _ := newClient(t, srv.URL, map[string]string{"api_key": "K", "api_secret": "S"})
	for i := 0; i < 2; i++ {
		if _, err := c.Do(context.Background(), &xapi.Request{Path: "/2/tweets/1", Schemes: []xapi.Scheme{xapi.Bearer}}); err != nil {
			t.Fatal(err)
		}
	}
	reqs := srv.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want derive + 2", len(reqs))
	}
	if reqs[0].Method != "POST" || reqs[0].Form.Get("grant_type") != "client_credentials" || reqs[0].Auth != auth.BasicAuth("K", "S") {
		t.Fatalf("derive request = %+v", reqs[0])
	}
	if reqs[1].Auth != "Bearer DERIVED" || reqs[2].Auth != "Bearer DERIVED" {
		t.Fatalf("bearer not used: %q", reqs[1].Auth)
	}
	if v, _ := st.Get("bearer_token"); v != "DERIVED" {
		t.Fatalf("derived token not cached in the store")
	}
}

func TestRedirects(t *testing.T) {
	foreign := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) { okJSON(w, map[string]any{}) })
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/away":
			http.Redirect(w, r, foreign.URL+"/steal", http.StatusFound)
		case "/post":
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
		default:
			okJSON(w, map[string]any{"final": true})
		}
	})
	c, _, _, _ := newClient(t, srv.URL, map[string]string{"bearer_token": "B"})
	if _, err := c.Do(context.Background(), &xapi.Request{Path: "/same"}); err != nil {
		t.Fatalf("same-host redirect: %v", err)
	}
	if _, err := c.Do(context.Background(), &xapi.Request{Path: "/away"}); err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("foreign redirect: %v", err)
	}
	if len(foreign.requests()) != 0 {
		t.Fatal("request reached the foreign host")
	}
	before := len(srv.requests())
	if _, err := c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/post", JSONBody: map[string]any{}}); err == nil {
		t.Fatal("POST redirect should not be followed")
	}
	if len(srv.requests())-before != 1 {
		t.Fatal("POST was re-sent")
	}
}

func TestSinkAndMultipart(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				w.WriteHeader(400)
				return
			}
			f, h, err := r.FormFile("media")
			if err != nil || h.Filename != "a.png" || r.FormValue("media_category") != "tweet_image" {
				w.WriteHeader(400)
				return
			}
			b, _ := io.ReadAll(f)
			w.Write(b)
			return
		}
		w.Write([]byte("BINARY"))
	})
	c, _, _, _ := newClient(t, srv.URL, oauth1Vals)
	var sink bytes.Buffer
	resp, err := c.Do(context.Background(), &xapi.Request{Path: "/bin", Sink: &sink})
	if err != nil || sink.String() != "BINARY" || len(resp.Body) != 0 {
		t.Fatalf("sink: %v %q", err, sink.String())
	}
	resp, err = c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/media/upload", Multipart: []xapi.Part{
		{Name: "media_category", Data: []byte("tweet_image")},
		{Name: "media", Filename: "a.png", ContentType: "image/png", Data: []byte("PNGDATA")},
	}})
	if err != nil || string(resp.Body) != "PNGDATA" {
		t.Fatalf("multipart: %v %q", err, resp.Body)
	}
	// Multipart bodies are not part of the OAuth 1.0a signature.
	verifyOAuth1(t, srv.URL, recorded{Method: "POST", Path: "/2/media/upload", Auth: srv.requests()[1].Auth},
		auth.OAuth1Credentials{ConsumerKey: "CKEY", ConsumerSecret: "CSECRET-zz", Token: "123-ATOKEN", TokenSecret: "ATSECRET-yy"})
}

func TestVerboseAndErrorsRedact(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(401)
		fmt.Fprint(w, `{"title":"Unauthorized","type":"about:blank","status":401,"detail":"Unauthorized"}`)
	})
	vals := map[string]string{"bearer_token": "SECRET-BEARER"}
	for k, v := range oauth1Vals {
		vals[k] = v
	}
	c, _, _, errOut := newClient(t, srv.URL, vals, WithVerbose(true))
	_, err := c.Do(context.Background(), &xapi.Request{Path: "/2/users/me", Query: url.Values{"a": {"b"}}})
	e, _ := xerr.As(err)
	b, _ := json.Marshal(e)
	all := err.Error() + string(b) + errOut.String() + fmt.Sprintf("%v %+v %#v", c, c, c)
	for _, secret := range []string{"CSECRET-zz", "ATSECRET-yy", "123-ATOKEN", "SECRET-BEARER", "oauth_signature"} {
		if strings.Contains(all, secret) {
			t.Fatalf("leaked %s in: %s", secret, all)
		}
	}
	if !strings.Contains(errOut.String(), "GET ") || !strings.Contains(err.Error(), "xcli auth status") {
		t.Fatalf("verbose=%q err=%q", errOut.String(), err)
	}
}

func TestStream(t *testing.T) {
	var mu sync.Mutex
	conns := 0
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		mu.Lock()
		conns++
		k := conns
		mu.Unlock()
		fl := w.(http.Flusher)
		switch k {
		case 1:
			fmt.Fprint(w, "{\"a\":1}\r\n\r\n\n{\"a\":2}\n")
			fl.Flush()
			// disconnect
		case 2:
			w.WriteHeader(503)
		default:
			fmt.Fprint(w, "\n{\"a\":3}\n{\"a\":4}\n")
			fl.Flush()
		}
	})
	c, _, sl, _ := newClient(t, srv.URL, map[string]string{"bearer_token": "B"})
	var got []string
	err := c.Stream(context.Background(), &xapi.Request{Path: "/2/tweets/search/stream"}, func(line []byte) error {
		got = append(got, string(line))
		if len(got) == 3 {
			return xapi.ErrStopStream
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != `{"a":1}|{"a":2}|{"a":3}` {
		t.Fatalf("lines = %v", got)
	}
	// conn1 delivered data then dropped -> 1s; conn2 503 -> 2s.
	if fmt.Sprint(sl.d) != "[1s 2s]" {
		t.Fatalf("backoff = %v", sl.d)
	}

	// onLine errors are returned; 4xx is fatal; non-GET refused; cancel -> nil.
	boom := fmt.Errorf("boom")
	if err := c.Stream(context.Background(), &xapi.Request{Path: "/s"}, func([]byte) error { return boom }); err != boom {
		t.Fatalf("onLine error = %v", err)
	}
	if err := c.Stream(context.Background(), &xapi.Request{Method: "POST", Path: "/s"}, nil); xerr.ExitCode(err) != 2 {
		t.Fatalf("POST stream = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := c.Stream(ctx, &xapi.Request{Path: "/s"}, func([]byte) error { cancel(); return nil }); err != nil {
		t.Fatalf("cancel = %v", err)
	}
	forbidden := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"title":"Forbidden","detail":"client-not-enrolled"}`)
	})
	c2, _, _, _ := newClient(t, forbidden.URL, map[string]string{"bearer_token": "B"})
	if err := c2.Stream(context.Background(), &xapi.Request{Path: "/s"}, func([]byte) error { return nil }); xerr.ExitCode(err) != 5 {
		t.Fatalf("403 stream = %v", err)
	}
}

func TestStreamBackoffCap(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request, n int) { w.WriteHeader(500) })
	st := auth.NewMemoryStore(map[string]string{"bearer_token": "B"})
	var d []time.Duration
	ctx, cancel := context.WithCancel(context.Background())
	c := New(st, WithBaseURL(srv.URL), WithSleep(func(_ context.Context, x time.Duration) error {
		d = append(d, x)
		if len(d) == 9 {
			cancel()
			return context.Canceled
		}
		return nil
	}))
	if err := c.Stream(ctx, &xapi.Request{Path: "/s"}, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	want := "[1s 2s 4s 8s 16s 32s 1m0s 1m0s 1m0s]"
	if fmt.Sprint(d) != want {
		t.Fatalf("backoff %v want %s", d, want)
	}
}

func TestIsXHost(t *testing.T) {
	yes := []string{"x.com", "api.x.com", "API.X.COM", "twitter.com", "upload.twitter.com", "api.x.com."}
	no := []string{"evilx.com", "x.com.evil.com", "nottwitter.com", "x.co", ""}
	for _, h := range yes {
		if !IsXHost(h) {
			t.Errorf("IsXHost(%q) = false", h)
		}
	}
	for _, h := range no {
		if IsXHost(h) {
			t.Errorf("IsXHost(%q) = true", h)
		}
	}
}

type stuckKeyring struct{ calls int }

func (k *stuckKeyring) Get(_, u string) (string, error) {
	k.calls++
	return "", &auth.KeychainUnreadableError{Key: u, Cause: auth.CauseTimeout, Timeout: 30 * time.Second}
}
func (k *stuckKeyring) Set(_, _, _ string) error { return nil }
func (k *stuckKeyring) Delete(_, _ string) error { return nil }

func TestResolveSchemeKeychainLocked(t *testing.T) {
	kr := &stuckKeyring{}
	st, err := auth.NewStoreWith(auth.StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: kr,
		Getenv: func(k string) string { return map[string]string{"X_BEARER_TOKEN": "B"}[k] }})
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, WithBaseURL("https://api.x.com"))
	// An env credential that fits still works.
	if s, err := c.ResolveScheme([]xapi.Scheme{xapi.Bearer}, nil, ""); err != nil || s != xapi.Bearer {
		t.Fatalf("bearer from env: %q %v", s, err)
	}
	// Otherwise the agent gets the keychain message, not "nothing configured".
	for _, forced := range []xapi.Scheme{"", xapi.OAuth1} {
		_, err := c.ResolveScheme([]xapi.Scheme{xapi.OAuth2, xapi.OAuth1}, nil, forced)
		e, ok := xerr.As(err)
		if !ok || e.ExitCode() != 4 || !auth.IsKeychainLocked(err) || e.Details["fix"] != auth.KeychainApprovalFix {
			t.Fatalf("forced=%q err = %v", forced, err)
		}
	}
	if kr.calls != 1 {
		t.Fatalf("keychain read %d times, want 1", kr.calls)
	}
}

// errKeyring fails every read with a fixed error.
type errKeyring struct {
	err   error
	calls int
}

func (k *errKeyring) Get(_, _ string) (string, error) { k.calls++; return "", k.err }
func (k *errKeyring) Set(_, _, _ string) error        { return nil }
func (k *errKeyring) Delete(_, _ string) error        { return nil }

// A failed keyring read is "unknown", never "absent": no "configured: none",
// no `xcli auth setup`, whatever the cause.
func TestResolveSchemeKeyringUnreadable(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		state string
	}{
		{"generic status", errors.New("/usr/bin/security exited with status 99"), "error: /usr/bin/security exited with status 99"},
		{"dark wake", &auth.KeychainUnreadableError{Key: "api_key", Cause: auth.CauseNoUI, Status: 24}, "unavailable: no UI possible (screen locked or display asleep)"},
		{"denied", &auth.KeychainUnreadableError{Key: "api_key", Cause: auth.CauseDenied, Status: 128}, "denied: access refused or dialog dismissed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kr := &errKeyring{err: tc.err}
			st, err := auth.NewStoreWith(auth.StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: kr, Getenv: func(string) string { return "" }})
			if err != nil {
				t.Fatal(err)
			}
			c := New(st, WithBaseURL("https://api.x.com"))
			for _, schemes := range [][]xapi.Scheme{{xapi.OAuth1, xapi.OAuth2}, {xapi.Bearer}, nil} {
				for _, forced := range []xapi.Scheme{"", xapi.OAuth1, xapi.Bearer} {
					_, err := c.ResolveScheme(schemes, nil, forced)
					e, ok := xerr.As(err)
					if !ok || e.ExitCode() != 4 || !auth.IsKeyringUnreadable(err) || e.Details["keychain"] != tc.state {
						t.Fatalf("schemes=%v forced=%q: %v", schemes, forced, err)
					}
					if strings.Contains(err.Error(), "configured: none") || strings.Contains(err.Error(), "run `xcli auth setup`") {
						t.Fatalf("misleading message: %s", err)
					}
				}
			}
			if got := c.Available(); got[xapi.OAuth1] || got[xapi.OAuth2] || got[xapi.Bearer] {
				t.Fatalf("Available = %v", got)
			}
			// Do surfaces it too, with no request sent.
			if _, err := c.Do(context.Background(), &xapi.Request{Path: "/2/users/me", Schemes: []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}}); !auth.IsKeyringUnreadable(err) {
				t.Fatalf("Do: %v", err)
			}
			if kr.calls != 1 {
				t.Fatalf("keyring read %d times, want 1", kr.calls)
			}
		})
	}
}

func TestFixNamesTheOperation(t *testing.T) {
	c := New(auth.NewMemoryStore(oauth1Vals), WithBaseURL("http://127.0.0.1:9"))
	_, err := c.ResolveSchemeFor("createUsersBookmark", []xapi.Scheme{xapi.OAuth2}, []string{"bookmark.write", "tweet.read", "users.read"}, "")
	e, _ := xerr.As(err)
	if e == nil || e.Details["fix"] != "xcli auth login --for createUsersBookmark --client-id <CLIENT_ID>" ||
		!strings.Contains(e.Message, "Fix: run `xcli auth login --for createUsersBookmark --client-id <CLIENT_ID>`") {
		t.Fatalf("err = %v", err)
	}
	// Do uses Request.Operation for the same fix, and sends nothing.
	_, err = c.Do(context.Background(), &xapi.Request{Method: "POST", Path: "/2/users/1/bookmarks", Operation: "createUsersBookmark",
		Schemes: []xapi.Scheme{xapi.OAuth2}, Scopes: []string{"bookmark.write"}})
	if e, _ := xerr.As(err); e == nil || e.Details["fix"] != "xcli auth login --for createUsersBookmark --client-id <CLIENT_ID>" {
		t.Fatalf("Do err = %v", err)
	}
	// With a client ID stored the hint is dropped.
	c = New(auth.NewMemoryStore(map[string]string{"oauth2_client_id": "cid"}), WithBaseURL("http://127.0.0.1:9"))
	_, err = c.ResolveSchemeFor("createUsersBookmark", []xapi.Scheme{xapi.OAuth2}, nil, "")
	if e, _ := xerr.As(err); e == nil || e.Details["fix"] != "xcli auth login --for createUsersBookmark" {
		t.Fatalf("err = %v", err)
	}
	var _ xapi.OperationResolver = c
}
