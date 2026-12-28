package cmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
)

func seedIdentity(t *testing.T, e *testEnv) {
	t.Helper()
	e.fake.PushJSON(200, `{"data":{"id":"111","username":"first"}}`)
	if r := e.run("", "whoami", "--auth", "oauth1"); r.code != 0 {
		t.Fatal(r.errOut)
	}
}

func checkLikeIdentity(t *testing.T, e *testEnv) {
	t.Helper()
	before := e.fake.Calls()
	e.fake.PushJSON(200, `{"data":{"id":"222","username":"second"}}`)
	e.fake.PushJSON(200, `{"data":{"liked":true}}`)
	r := e.run("", "like", "20", "--yes", "--auth", "oauth1")
	if r.code != 0 {
		t.Fatal(r.errOut)
	}
	if e.fake.Calls() <= before {
		t.Fatal("no like sent")
	}
	if req := e.fake.Last(); req.Method != "POST" || req.Path != "/2/users/222/likes" {
		t.Errorf("sent %s %s, want POST /2/users/222/likes", req.Method, req.Path)
	}
	if req := e.fake.Requests[before]; e.fake.Calls() != before+2 || req.Method != "GET" || req.Path != "/2/users/me" {
		t.Error("expected a fresh /2/users/me before the like")
	}
}

func TestCredentialChangeClearsIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"setup", []string{"setup", "--from-env"}, 0},
		{"bearer", []string{"bearer", "--token-stdin"}, 0},
		{"logout", []string{"logout", "--oauth1", "--yes"}, 0},
		// The client secret is stored before scope validation fails.
		{"partial login", []string{"login", "--client-id", "test", "--client-secret-stdin", "--scopes", "bad.scope"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			for _, k := range auth.OAuth1Keys {
				e.store.Set(k, "old-"+k)
				if tc.name == "setup" {
					t.Setenv(auth.EnvVars[k], "new-"+k)
				}
			}
			seedIdentity(t, e)
			state := app.NewState(e.home)
			for _, key := range []string{"me", "me:oauth2"} {
				if err := state.Set(key, "old"); err != nil {
					t.Fatal(err)
				}
			}
			if r := e.run("test-value\n", append([]string{"auth"}, tc.args...)...); r.code != tc.code {
				t.Fatalf("exit %d: %s", r.code, r.errOut)
			}
			var v any
			if state.Get("me", &v) || state.Get("me:oauth2", &v) || !state.Get("handle:first", &v) {
				t.Error("expected all identities cleared and the handle preserved")
			}
			if tc.name == "logout" {
				// Refill the fake store directly so the same source resolves again.
				for _, k := range auth.OAuth1Keys {
					e.store.Set(k, "new-"+k)
				}
			}
			checkLikeIdentity(t, e)
		})
	}
}

func TestCredentialWriteFailureClearsIdentity(t *testing.T) {
	e := newEnv(t)
	st := auth.NewMemoryStore(map[string]string{auth.KeyAccessToken: "first"})
	e.d.newStore = func() (auth.Store, error) { return st, nil }
	seedIdentity(t, e)
	st.ReadOnly = true
	if r := e.run("test-value\n", "auth", "bearer", "--token-stdin"); r.code != 4 {
		t.Fatalf("read-only store: exit %d", r.code)
	}
	checkLikeIdentity(t, e)
}

func TestCredentialChangeRequiresReadableState(t *testing.T) {
	e := newEnv(t)
	if err := os.Mkdir(app.NewState(e.home).Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	r := e.run("test-value\n", "auth", "bearer", "--token-stdin")
	if v, _ := e.store.Get(auth.KeyBearerToken); r.code != 1 || v != "" {
		t.Fatal("changed credentials without being able to invalidate state")
	}
	if msg := r.errJSON(t); msg["fix"] == nil || !strings.Contains(r.errOut, "state.json") {
		t.Fatal("error should identify state.json and explain how to fix it")
	}
}

func TestLogoutWithBrokenStateRemovesCredentials(t *testing.T) {
	e := newEnv(t)
	for _, k := range auth.OAuth1Keys {
		e.store.Set(k, "old-"+k)
	}
	seedIdentity(t, e)
	// Make the state file inaccessible without relying on permission bits.
	path := app.NewState(e.home).Path()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	r := e.run("", "auth", "logout", "--oauth1", "--yes")
	for _, k := range auth.OAuth1Keys {
		if v, _ := e.store.Get(k); v != "" {
			t.Fatalf("logout left %s stored", k)
		}
		t.Setenv(auth.EnvVars[k], "new-"+k)
	}
	msg := r.errJSON(t)
	if r.code != 1 || !strings.Contains(r.errOut, "credentials were removed") ||
		!strings.Contains(r.errOut, "cached identity was not cleared") || msg["fix"] == nil {
		t.Fatalf("logout should report the removal and how to repair the cache: %s", r.errOut)
	}
	if r := e.run("", "auth", "logout", "--oauth1", "--yes"); r.code != 1 || strings.Contains(r.errOut, "credentials were removed") {
		t.Fatal("a second logout should report only the cache error")
	}
	if r := e.run("", "auth", "setup", "--from-env"); r.code != 1 {
		t.Fatalf("setup with broken state: exit %d", r.code)
	}
	for _, k := range auth.OAuth1Keys {
		if v, _ := e.store.Get(k); v != "" {
			t.Fatalf("setup stored %s with broken state", k)
		}
	}

	// Restoring the original cache brings the old id back. Setup must
	// clear it before the replacement credentials become usable.
	if err := os.Rename(path, path+".broken"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if r := e.run("", "auth", "setup", "--from-env"); r.code != 0 {
		t.Fatal(r.errOut)
	}
	for _, k := range auth.OAuth1Keys {
		if v, _ := e.store.Get(k); v != "new-"+k {
			t.Fatalf("setup did not replace %s after repair", k)
		}
	}
	checkLikeIdentity(t, e)
}

func TestUnconfirmedLogoutPreservesIdentity(t *testing.T) {
	e := newEnv(t)
	e.store.Set(auth.KeyAPIKey, "old")
	seedIdentity(t, e)
	path := app.NewState(e.home).Path()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if r := e.run("", "auth", "logout", "--oauth1"); r.code != 3 {
		t.Fatalf("unconfirmed logout: exit %d", r.code)
	}
	if r := e.run("", "preview", "auth", "logout", "--oauth1", "--yes"); r.code != 2 {
		t.Fatalf("preview auth: exit %d", r.code)
	}
	after, err := os.ReadFile(path)
	key, _ := e.store.Get(auth.KeyAPIKey)
	if err != nil || string(after) != string(before) || key != "old" || e.fake.Calls() != 1 {
		t.Fatal("unconfirmed logout or preview changed credentials, changed state or sent a request")
	}
}

func TestEnvIdentityBypassesStoredAccount(t *testing.T) {
	e := newEnv(t)
	e.d.newStore = auth.NewStore
	t.Setenv("XCLI_CRED_BACKEND", "file")
	for _, k := range auth.OAuth1Keys {
		t.Setenv(auth.EnvVars[k], "")
	}
	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range auth.OAuth1Keys {
		if err := st.Set(k, "stored-"+k); err != nil {
			t.Fatal(err)
		}
	}
	seedIdentity(t, e)
	for _, k := range auth.OAuth1Keys {
		t.Setenv(auth.EnvVars[k], "override-"+k)
	}
	// Even a matching numeric prefix cannot establish the current account.
	t.Setenv("X_ACCESS_TOKEN", "111-override-token")
	for _, args := range [][]string{{"like", "20", "--dry-run"}, {"preview", "like", "20"}} {
		if r := e.run("", args...); r.code != 0 || !strings.Contains(r.out, "{id of me}") {
			t.Errorf("%v: want a placeholder, got %s %s", args, r.out, r.errOut)
		}
	}
	checkLikeIdentity(t, e)
	t.Setenv("X_ACCESS_TOKEN", "another-account")
	checkLikeIdentity(t, e)
	data, err := os.ReadFile(app.NewState(e.home).Path())
	if err != nil || strings.Contains(string(data), "override-") || strings.Contains(string(data), "another-account") {
		t.Fatal("state unreadable or contains an environment value")
	}
	t.Setenv("X_ACCESS_TOKEN", "") // incomplete override falls back to stored keys
	if r := e.run("", "like", "20", "--dry-run"); r.code != 0 || !strings.Contains(r.out, "/2/users/111/likes") {
		t.Error("environment override replaced the stored account's identity")
	}
}

// Complete the loopback login from the URL printed by --no-browser.
type loginOutput struct {
	t         *testing.T
	authorize string
}

func (o loginOutput) Write(p []byte) (int, error) {
	for _, field := range strings.Fields(string(p)) {
		if !strings.HasPrefix(field, o.authorize+"?") {
			continue
		}
		u, err := url.Parse(field)
		if err != nil {
			o.t.Fatal(err)
		}
		q := u.Query()
		redirect := q.Get("redirect_uri")
		if !strings.HasPrefix(redirect, "http://127.0.0.1:") {
			o.t.Fatal("expected loopback callback")
		}
		resp, err := http.Get(redirect + "?code=test&state=" + url.QueryEscape(q.Get("state")))
		if err != nil {
			o.t.Fatal(err)
		}
		resp.Body.Close()
	}
	return len(p), nil
}

func TestLoginClearsIdentity(t *testing.T) {
	e := newEnv(t)
	e.store.Set(auth.KeyOAuth2Token, `{"access_token":"prior"}`)
	e.fake.PushJSON(200, `{"data":{"id":"111"}}`)
	if r := e.run("", "whoami", "--auth", "oauth2"); r.code != 0 {
		t.Fatal(r.errOut)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"access_token":"new","token_type":"bearer","expires_in":7200}`)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	args := []string{"auth", "login", "--client-id", "test", "--no-browser", "--port", "0",
		"--authorize-url", srv.URL + "/authorize", "--token-url", srv.URL + "/token"}
	if code := run(ctx, e.d, args, strings.NewReader(""), io.Discard, loginOutput{t, srv.URL + "/authorize"}); code != 0 {
		t.Fatalf("login exit %d", code)
	}
	e.fake.PushJSON(200, `{"data":{"id":"222"}}`)
	e.fake.PushJSON(200, `{"data":[]}`)
	r := e.run("", "likes", "--auth", "oauth2")
	if r.code != 0 || e.fake.Last().Path != "/2/users/222/liked_tweets" {
		t.Fatalf("likes after login: exit %d, path %s", r.code, e.fake.Last().Path)
	}
}

// Refreshing an existing grant cannot switch accounts. Persist the rotated
// token even when the separate identity cache is inaccessible.
func TestAutomaticRefreshIndependentOfIdentityCache(t *testing.T) {
	for _, tc := range []string{"cached", "unreadable"} {
		t.Run(tc, func(t *testing.T) {
			e := newEnv(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/2/oauth2/token":
					io.WriteString(w, `{"access_token":"next","refresh_token":"rotated","expires_in":7200,"token_type":"bearer"}`)
				case "/2/users/me":
					if tc == "cached" {
						t.Error("unexpected identity lookup")
					}
					io.WriteString(w, `{"data":{"id":"111"}}`)
				case "/2/users/111/liked_tweets":
					io.WriteString(w, `{"data":[]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			t.Setenv("XCLI_BASE_URL", srv.URL)
			e.store.Set(auth.KeyOAuth2ClientID, "client")
			e.store.Set(auth.KeyOAuth2Token, `{"access_token":"expired","refresh_token":"prior","expires_at":1600000000,"scope":["tweet.read","users.read","like.read"]}`)
			if tc == "unreadable" {
				if err := os.Mkdir(app.NewState(e.home).Path(), 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				e.fake.PushJSON(200, `{"data":{"id":"111"}}`)
				if r := e.run("", "whoami", "--auth", "oauth2"); r.code != 0 {
					t.Fatal(r.errOut)
				}
			}
			e.d.newClient = defaultDeps().newClient
			for range 2 {
				if r := e.run("", "likes", "--auth", "oauth2"); r.code != 0 {
					t.Fatal(r.errOut)
				}
			}
			if tok, err := auth.LoadOAuth2Token(e.store); err != nil || tok == nil || tok.RefreshToken != "rotated" {
				t.Error("rotated token was not persisted")
			}
		})
	}
}
