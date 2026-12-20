package authcmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

var testOps = map[string]*OperationInfo{
	"getUsersMe":          {ID: "getUsersMe", Method: "GET", Path: "/2/users/me", Schemes: []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}, Scopes: []string{"tweet.read", "users.read"}},
	"createUsersBookmark": {ID: "createUsersBookmark", Method: "POST", Path: "/2/users/{id}/bookmarks", Schemes: []xapi.Scheme{xapi.OAuth2}, Scopes: []string{"bookmark.write", "tweet.read", "users.read"}},
	"getTrendsByWoeid":    {ID: "getTrendsByWoeid", Method: "GET", Path: "/2/trends/by/woeid/{woeid}", Schemes: []xapi.Scheme{xapi.Bearer}},
}

// loginServer is a fake X token/revoke endpoint. grant decides the scope
// the token response reports ("" = none).
type loginServer struct {
	*httptest.Server
	mu    sync.Mutex
	grant func(requested string) string
	forms []url.Values
}

func newLoginServer(t *testing.T) *loginServer {
	ls := &loginServer{grant: func(r string) string { return r }}
	var lastRequested string
	ls.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		ls.mu.Lock()
		defer ls.mu.Unlock()
		ls.forms = append(ls.forms, r.PostForm)
		switch r.URL.Path {
		case "/2/oauth2/token":
			body := map[string]any{"access_token": "SK-ACCESS2", "refresh_token": "SK-REFRESH2", "expires_in": 7200, "token_type": "bearer"}
			if g := ls.grant(lastRequested); g != "" {
				body["scope"] = g
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(body)
		case "/2/oauth2/revoke":
			fmt.Fprint(w, `{"revoked":true}`)
		case "/requested":
			lastRequested = r.URL.Query().Get("scope")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(ls.Close)
	return ls
}

// loginEnv returns an env whose browser hook records the requested scopes
// and completes the loopback callback.
func loginEnv(t *testing.T, ls *loginServer, vals map[string]string) (*env, *string) {
	e := newEnv(vals)
	e.base = ls.URL
	e.ops = testOps
	e.sec = func() (string, string, []string) {
		spec := make([]string, 0, len(auth.ScopeDescriptions))
		for s := range auth.ScopeDescriptions {
			spec = append(spec, s)
		}
		return "https://auth.invalid/authorize", ls.URL + "/2/oauth2/token", spec
	}
	requested := new(string)
	prev := openBrowser
	t.Cleanup(func() { openBrowser = prev })
	openBrowser = func(u string) error {
		p, _ := url.Parse(u)
		q := p.Query()
		*requested = q.Get("scope")
		go func() {
			// Tell the fake server what was asked, then complete the callback.
			if r, err := http.Get(ls.URL + "/requested?scope=" + url.QueryEscape(q.Get("scope"))); err == nil {
				r.Body.Close()
			}
			resp, err := http.Get(q.Get("redirect_uri") + "?code=C&state=" + url.QueryEscape(q.Get("state")))
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
		return nil
	}
	return e, requested
}

func sortedFields(s string) string {
	f := strings.Fields(s)
	sort.Strings(f)
	return strings.Join(f, " ")
}

func TestLoginScopeSelection(t *testing.T) {
	existing := `{"access_token":"SK-ACCESS2","refresh_token":"SK-REFRESH2","scope":["bookmark.write","offline.access","tweet.read","users.read"]}`
	cases := []struct {
		name      string
		vals      map[string]string
		args      []string
		want      string // requested scopes
		code      int
		errHas    string
		stderrHas string
	}{
		{name: "default minimal", args: nil, want: "offline.access tweet.read users.read"},
		{name: "preset", args: []string{"--for", "bookmarks"}, want: "bookmark.read bookmark.write offline.access tweet.read users.read"},
		{name: "preset readonly", args: []string{"--for", "bookmarks", "--readonly"}, want: "bookmark.read offline.access tweet.read users.read"},
		{name: "operation", args: []string{"--for", "createUsersBookmark"}, want: "bookmark.write offline.access tweet.read users.read"},
		{name: "operation any case + preset", args: []string{"--for", "createusersbookmark,likes"}, want: "bookmark.write like.read like.write offline.access tweet.read users.read"},
		{name: "add to existing grant", vals: map[string]string{"oauth2_token": existing}, args: []string{"--add", "--for", "likes"},
			want: "bookmark.write like.read like.write offline.access tweet.read users.read", stderrHas: "(adds like.read, like.write to the current grant)"},
		{name: "replace warns about dropped scopes", vals: map[string]string{"oauth2_token": existing}, args: []string{"--for", "likes"},
			want: "like.read like.write offline.access tweet.read users.read", stderrHas: "these granted scopes will be dropped: bookmark.write; use --add to keep them"},
		{name: "scopes no-refresh", args: []string{"--scopes", "dm.read", "--no-refresh"}, want: "dm.read"},
		{name: "scopes all", args: []string{"--scopes", "all"}, want: strings.Join(auth.UnionScopes(keys(auth.ScopeDescriptions)), " ")},
		{name: "unknown preset or op", args: []string{"--for", "nope"}, code: 2, errHas: "neither a preset"},
		{name: "op without oauth2", args: []string{"--for", "getTrendsByWoeid"}, code: 2, errHas: "does not accept OAuth 2.0"},
		{name: "unknown scope", args: []string{"--scopes", "tweet.read,bogus.scope"}, code: 2, errHas: "bogus.scope"},
		{name: "add without selection", vals: map[string]string{"oauth2_token": existing}, args: []string{"--add"}, code: 2, errHas: "--add needs"},
		{name: "readonly leaves nothing", args: []string{"--scopes", "media.write", "--readonly"}, code: 2, errHas: "--readonly left no scopes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ls := newLoginServer(t)
			vals := map[string]string{"oauth2_client_id": "cid"}
			for k, v := range tc.vals {
				vals[k] = v
			}
			e, requested := loginEnv(t, ls, vals)
			err := run(t, e, "", append([]string{"login", "--port", "0"}, tc.args...)...)
			if tc.code != 0 {
				if xerr.ExitCode(err) != tc.code || !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("err = %v", err)
				}
				if *requested != "" {
					t.Fatal("browser opened despite the error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if sortedFields(*requested) != tc.want {
				t.Fatalf("requested %q\n want %q", sortedFields(*requested), tc.want)
			}
			if !strings.Contains(e.errOut.String(), "Requesting OAuth 2.0 scopes: "+tc.want) {
				t.Errorf("scope list not printed first:\n%s", e.errOut)
			}
			if tc.stderrHas != "" && !strings.Contains(e.errOut.String(), tc.stderrHas) {
				t.Errorf("stderr lacks %q:\n%s", tc.stderrHas, e.errOut)
			}
			tok, _ := auth.LoadOAuth2Token(e.store)
			if tok == nil || strings.Join(tok.Scope, " ") != tc.want {
				t.Fatalf("stored scopes = %v", tok)
			}
			assertNoSecrets(t, e.out.String()+e.errOut.String())
		})
	}
}

// loginAuthorizeURL runs `auth login` with a spec reporting specAuth as its
// authorize URL and returns the URL handed to the browser hook.
func loginAuthorizeURL(t *testing.T, specAuth string, args ...string) *url.URL {
	t.Helper()
	ls := newLoginServer(t)
	e, _ := loginEnv(t, ls, map[string]string{"oauth2_client_id": "cid"})
	sec := e.sec
	e.sec = func() (string, string, []string) {
		_, tokenURL, scopes := sec()
		return specAuth, tokenURL, scopes
	}
	inner := openBrowser
	var got string
	openBrowser = func(u string) error {
		got = u
		return inner(u)
	}
	t.Cleanup(func() { openBrowser = inner })
	if err := run(t, e, "", append([]string{"login", "--port", "0"}, args...)...); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(got)
	if err != nil || got == "" {
		t.Fatalf("browser URL = %q, err %v", got, err)
	}
	return u
}

// Regression for issue #1: the spec lists api.x.com for the authorize URL,
// which answers 403 in a browser; login must use the x.com consent page.
func TestLoginIgnoresSpecAuthorizeURL(t *testing.T) {
	u := loginAuthorizeURL(t, "https://api.x.com/2/oauth2/authorize")
	if got := u.Scheme + "://" + u.Host + u.Path; got != "https://x.com/i/oauth2/authorize" {
		t.Fatalf("authorize URL = %s, want https://x.com/i/oauth2/authorize", got)
	}
	if u.Query().Get("client_id") != "cid" {
		t.Errorf("query lost: %v", u.Query())
	}
}

func TestLoginAuthorizeURLFlag(t *testing.T) {
	u := loginAuthorizeURL(t, "https://api.x.com/2/oauth2/authorize", "--authorize-url", "https://example.invalid/authz")
	if got := u.Scheme + "://" + u.Host + u.Path; got != "https://example.invalid/authz" {
		t.Fatalf("authorize URL = %s, want https://example.invalid/authz", got)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestLoginStoresGrantedScopes(t *testing.T) {
	ls := newLoginServer(t)
	ls.grant = func(string) string { return "users.read tweet.read" } // X granted less
	e, _ := loginEnv(t, ls, map[string]string{"oauth2_client_id": "cid"})
	e.json = true
	if err := run(t, e, "", "login", "--port", "0", "--for", "bookmarks"); err != nil {
		t.Fatal(err)
	}
	tok, _ := auth.LoadOAuth2Token(e.store)
	if strings.Join(tok.Scope, " ") != "tweet.read users.read" {
		t.Fatalf("stored = %v, want what X returned", tok.Scope)
	}
	var res map[string]any
	json.Unmarshal(e.out.Bytes(), &res)
	if fmt.Sprint(res["not_granted"]) != "[bookmark.read bookmark.write offline.access]" || !strings.Contains(e.errOut.String(), "X did not grant") {
		t.Fatalf("res = %v", res)
	}
	// No scope in the response: the requested ones are recorded, with a note.
	ls2 := newLoginServer(t)
	ls2.grant = func(string) string { return "" }
	e2, _ := loginEnv(t, ls2, map[string]string{"oauth2_client_id": "cid"})
	if err := run(t, e2, "", "login", "--port", "0"); err != nil {
		t.Fatal(err)
	}
	tok, _ = auth.LoadOAuth2Token(e2.store)
	if strings.Join(tok.Scope, " ") != "offline.access tweet.read users.read" || !strings.Contains(e2.errOut.String(), "did not return the granted scopes") {
		t.Fatalf("fallback = %v / %s", tok.Scope, e2.errOut)
	}
}

func TestCheck(t *testing.T) {
	lacking := `{"access_token":"SK-ACCESS2","refresh_token":"SK-REFRESH2","scope":["offline.access","tweet.read","users.read"]}`
	cases := []struct {
		name    string
		vals    map[string]string
		op      string
		usable  bool
		scheme  string
		missing string
		fix     string
	}{
		{"oauth1 usable", o1, "getUsersMe", true, "oauth1", "[]", ""},
		{"oauth2-only, no login, no client id", o1, "createUsersBookmark", false, "", "[]", "xcli auth login --for createUsersBookmark --client-id <CLIENT_ID>"},
		{"oauth2-only, no login, client id stored", map[string]string{"oauth2_client_id": "cid"}, "createUsersBookmark", false, "", "[]", "xcli auth login --for createUsersBookmark"},
		{"login lacking a scope", map[string]string{"oauth2_client_id": "cid", "oauth2_token": lacking}, "createUsersBookmark", false, "", "[bookmark.write]", "xcli auth login --add --scopes bookmark.write"},
		{"login lacking a scope, no client id", map[string]string{"oauth2_token": lacking}, "createUsersBookmark", false, "", "[bookmark.write]", "xcli auth login --add --scopes bookmark.write --client-id <CLIENT_ID>"},
		{"oauth2 usable", map[string]string{"oauth2_client_id": "cid", "oauth2_token": lacking}, "getUsersMe", true, "oauth2", "[]", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(tc.vals)
			e.ops = testOps
			e.json = true
			if err := run(t, e, "", "check", tc.op); err != nil {
				t.Fatal(err)
			}
			var rep checkReport
			if err := json.Unmarshal(e.out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Usable != tc.usable || rep.Scheme != tc.scheme || fmt.Sprint(rep.MissingScopes) != tc.missing || rep.Fix != tc.fix || rep.Operation != tc.op {
				t.Fatalf("report = %s", e.out)
			}
			if !tc.usable && !strings.Contains(rep.Reason, tc.fix) {
				t.Errorf("reason lacks the fix: %s", rep.Reason)
			}
			assertNoSecrets(t, e.out.String())
		})
	}
	e := newEnv(o1)
	e.ops = testOps
	if err := run(t, e, "", "check", "noSuchOp"); xerr.ExitCode(err) != 2 {
		t.Fatalf("unknown op: %v", err)
	}
	if err := run(t, e, "", "check", "getUsersMe"); err != nil || !strings.Contains(e.out.String(), "usable now with oauth1") {
		t.Fatalf("text: %v %s", err, e.out)
	}
}

func TestLogout(t *testing.T) {
	ls := newLoginServer(t)
	full := func() map[string]string {
		m := map[string]string{"bearer_token": "SK-BEARER", "oauth2_client_id": "cid", "oauth2_client_secret": "SK-CSECRET",
			"oauth2_token": `{"access_token":"SK-ACCESS2","refresh_token":"SK-REFRESH2","scope":["tweet.read"]}`}
		for k, v := range o1 {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name   string
		args   []string
		yes    bool
		code   int
		remain []string
		has    []string
	}{
		{"no flag", nil, true, 2, nil, []string{"--oauth1, --oauth2, --bearer or --all"}},
		{"oauth1 without yes", []string{"--oauth1"}, false, 3, nil,
			[]string{"would remove: api_key, api_secret, access_token, access_token_secret", "would keep: bearer_token (app-only token; remove with --bearer)", "--yes"}},
		{"oauth1", []string{"--oauth1"}, true, 0, []string{"bearer_token", "oauth2_client_id", "oauth2_client_secret", "oauth2_token"},
			[]string{"Removed: api_key, api_secret, access_token, access_token_secret", "Kept: bearer_token (app-only token; remove with --bearer)"}},
		{"oauth1 and bearer", []string{"--oauth1", "--bearer"}, true, 0, []string{"oauth2_client_id", "oauth2_client_secret", "oauth2_token"}, nil},
		{"oauth2", []string{"--oauth2"}, true, 0, []string{"access_token", "access_token_secret", "api_key", "api_secret", "bearer_token", "oauth2_client_id", "oauth2_client_secret"},
			[]string{"Removed: oauth2_token", "oauth2_client_id (kept for the next login; remove with --all)"}},
		{"bearer", []string{"--bearer"}, true, 0, []string{"access_token", "access_token_secret", "api_key", "api_secret", "oauth2_client_id", "oauth2_client_secret", "oauth2_token"}, nil},
		{"all without yes", []string{"--all"}, false, 3, nil, []string{"and revoke the OAuth 2.0 token"}},
		{"all", []string{"--all"}, true, 0, []string{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(full())
			e.base = ls.URL
			e.yes = tc.yes
			err := run(t, e, "", append([]string{"logout"}, tc.args...)...)
			if xerr.ExitCode(err) != tc.code {
				t.Fatalf("err = %v", err)
			}
			out := e.out.String() + e.errOut.String()
			if err != nil {
				out += err.Error()
			}
			for _, h := range tc.has {
				if !strings.Contains(out, h) {
					t.Errorf("output lacks %q:\n%s", h, out)
				}
			}
			assertNoSecrets(t, out)
			got := keys(e.store.Values)
			sort.Strings(got)
			want := tc.remain
			if tc.code != 0 {
				want = keys(full()) // nothing removed
				sort.Strings(want)
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("remaining %v\n want %v", got, want)
			}
		})
	}
	// --oauth2 revoked both tokens at the fake endpoint.
	revokes := 0
	for _, f := range ls.forms {
		if f.Get("token") != "" {
			revokes++
		}
	}
	if revokes != 4 { // --oauth2 and --all: refresh + access each
		t.Fatalf("revoke calls = %d", revokes)
	}
}

func TestStatusAndScopesShowGrant(t *testing.T) {
	tok := `{"access_token":"SK-ACCESS2","refresh_token":"SK-REFRESH2","scope":["bookmark.read","bookmark.write","offline.access","tweet.read","users.read"]}`
	e := newEnv(map[string]string{"oauth2_client_id": "cid", "oauth2_token": tok})
	e.json = true
	if err := run(t, e, "", "status"); err != nil {
		t.Fatal(err)
	}
	var rep statusReport
	json.Unmarshal(e.out.Bytes(), &rep)
	o2 := rep.Schemes["oauth2"]
	if fmt.Sprint(o2.ScopesByResource) != "map[bookmark:[read write] offline:[access] tweet:[read] users:[read]]" ||
		fmt.Sprint(o2.Presets) != "[read bookmarks]" {
		t.Fatalf("oauth2 = %+v", o2)
	}
	e.json = false
	e.out.Reset()
	run(t, e, "", "status")
	if !strings.Contains(e.out.String(), "scopes: bookmark(read,write) offline(access) tweet(read) users(read)") || !strings.Contains(e.out.String(), "presets covered: read, bookmarks") {
		t.Fatalf("text = %s", e.out)
	}

	e.json = true
	e.out.Reset()
	if err := run(t, e, "", "scopes"); err != nil {
		t.Fatal(err)
	}
	var sr scopesReport
	json.Unmarshal(e.out.Bytes(), &sr)
	granted := map[string]bool{}
	for _, p := range sr.Presets {
		granted[p.Name] = p.Granted
	}
	if !granted["bookmarks"] || !granted["read"] || granted["likes"] || len(sr.Presets) != len(auth.PresetNames) {
		t.Fatalf("presets = %+v", sr.Presets)
	}
	n := 0
	for _, s := range sr.Scopes {
		if s.Description == "" {
			t.Errorf("no description for %s", s.Name)
		}
		if s.Granted {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("granted scopes marked = %d", n)
	}
	e.json = false
	e.out.Reset()
	run(t, e, "", "scopes")
	if !strings.Contains(e.out.String(), "[x] bookmarks") || !strings.Contains(e.out.String(), "[ ] likes") {
		t.Fatalf("text = %s", e.out)
	}
}
