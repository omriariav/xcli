package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
)

// authEnv runs the real root with the real HTTP client over a memory store
// holding OAuth 1.0a only. XCLI_BASE_URL points at a loopback server that
// fails the test if anything reaches it: every command here must decide
// locally. It also counts registry loads.
type authEnv struct {
	*testEnv
	store *auth.MemoryStore
	loads atomic.Int32
}

func newAuthEnv(t *testing.T) *authEnv {
	t.Helper()
	e := &authEnv{testEnv: newEnv(t)}
	for _, k := range auth.AllKeys {
		if v, ok := auth.EnvVars[k]; ok {
			t.Setenv(v, "")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected network request: %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("XCLI_BASE_URL", srv.URL)
	e.store = auth.NewMemoryStore(map[string]string{
		auth.KeyAPIKey: "k", auth.KeyAPISecret: "s", auth.KeyAccessToken: "t", auth.KeyAccessTokenSecret: "ts",
	})
	e.d.newStore = func() (auth.Store, error) { return e.store, nil }
	e.d.newClient = func(a *app.App) (xapi.Requester, error) {
		st, err := a.Store()
		if err != nil {
			return nil, err
		}
		return client.New(st, client.WithVersion("test"), client.WithErrOut(a.ErrOut)), nil
	}
	e.d.loadRegistry = func() (*spec.Registry, error) {
		e.loads.Add(1)
		return spec.Embedded()
	}
	return e
}

func TestAuthCheckThroughRoot(t *testing.T) {
	e := newAuthEnv(t)
	r := e.run("", "auth", "check", "getUsersMe", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	m := r.json(t)
	if m["usable"] != true || m["scheme"] != "oauth1" || m["operation"] != "getUsersMe" {
		t.Errorf("check getUsersMe = %v", m)
	}

	// createUsersBookmark is OAuth 2.0-only; with no OAuth 2.0 token it is
	// not usable and the fix names the operation. Kebab-case also resolves.
	for _, name := range []string{"createUsersBookmark", "create-users-bookmark"} {
		r = e.run("", "auth", "check", name, "--json")
		if r.code != 0 {
			t.Fatalf("%s: exit %d %s", name, r.code, r.errOut)
		}
		m = r.json(t)
		if m["usable"] != false || !strings.Contains(m["fix"].(string), "xcli auth login --for createUsersBookmark") {
			t.Errorf("check %s = %v", name, m)
		}
	}
	if r = e.run("", "auth", "check", "noSuchOperation"); r.code != 2 {
		t.Errorf("unknown operation: exit %d %s", r.code, r.errOut)
	}
	if e.loads.Load() == 0 {
		t.Error("auth check did not use the registry")
	}
}

func TestAuthScopesThroughRoot(t *testing.T) {
	e := newAuthEnv(t)
	r := e.run("", "auth", "scopes")
	if r.code != 0 || !strings.Contains(r.out, "Presets") || !strings.Contains(r.out, "bookmark.write") {
		t.Errorf("auth scopes: exit %d\n%s%s", r.code, r.out, r.errOut)
	}
}

func TestAuthLogoutNeedsYes(t *testing.T) {
	e := newAuthEnv(t)
	r := e.run("", "auth", "logout", "--oauth1")
	if r.code != 3 {
		t.Fatalf("without --yes: exit %d %s", r.code, r.errOut)
	}
	for _, k := range auth.OAuth1Keys {
		if v, _ := e.store.Get(k); v == "" {
			t.Errorf("%s removed without --yes", k)
		}
	}
	r = e.run("", "auth", "logout", "--oauth1", "--yes")
	if r.code != 0 {
		t.Fatalf("with --yes: exit %d %s", r.code, r.errOut)
	}
	for _, k := range auth.OAuth1Keys {
		if v, _ := e.store.Get(k); v != "" {
			t.Errorf("%s still stored after logout --yes", k)
		}
	}
	// Nothing left to remove: the JSON lists are empty, never null.
	r = e.run("", "auth", "logout", "--oauth1", "--yes", "--json")
	if r.code != 0 || !strings.Contains(r.out, `"removed": []`) || !strings.Contains(r.out, `"kept": []`) {
		t.Errorf("empty logout: exit %d %s %s", r.code, r.out, r.errOut)
	}
	// The global flag works before the subcommand too.
	e.store.Set(auth.KeyBearerToken, "b")
	if r = e.run("", "--yes", "auth", "logout", "--bearer"); r.code != 0 {
		t.Errorf("--yes before auth: exit %d %s", r.code, r.errOut)
	}
	if v, _ := e.store.Get(auth.KeyBearerToken); v != "" {
		t.Error("bearer token still stored")
	}
}

func TestAuthDryRunBeforeCredentialAccess(t *testing.T) {
	for _, args := range [][]string{
		{"setup"}, {"setup", "--from-env"},
		{"login"}, {"login", "--client-id", "test", "--client-secret-stdin", "--for", "likes"},
		{"bearer"}, {"bearer", "--token-stdin"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			e := newEnv(t)
			e.d.newStore = func() (auth.Store, error) {
				t.Fatal("dry run opened the credential store")
				return nil, nil
			}
			for _, k := range auth.OAuth1Keys {
				t.Setenv(auth.EnvVars[k], "fixture-"+k)
			}
			r := e.run("fixture-secret\n", append([]string{"auth", "--dry-run", "--json"}, args...)...)
			if r.code != 0 || r.errOut != "" || e.fake.Calls() != 0 || strings.Contains(r.out, "fixture-") {
				t.Fatalf("unsafe or unsuccessful dry run (exit %d, %d requests)", r.code, e.fake.Calls())
			}
			if m := r.json(t); m["dry_run"] != true || m["command"] != "auth "+args[0] || m["action"] == nil {
				t.Fatal("missing dry-run plan")
			}
		})
	}
}

func TestAuthLogoutDryRunPreservesCredentialsAndIdentity(t *testing.T) {
	e := newEnv(t)
	values := map[string]string{
		auth.KeyAPIKey: "fixture-key", auth.KeyOAuth2ClientID: "fixture-client",
		auth.KeyOAuth2Token: `{"access_token":"fixture-token","refresh_token":"fixture-refresh"}`,
	}
	for k, v := range values {
		e.store.Set(k, v)
	}
	e.fake.PushJSON(200, `{"data":{"id":"111","username":"first"}}`)
	if r := e.run("", "whoami", "--auth", "oauth1"); r.code != 0 {
		t.Fatal(r.errOut)
	}
	path := app.NewState(e.home).Path()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := e.run("", "--dry-run", "auth", "logout", "--oauth1")
	if r.code != 0 || r.errOut != "" || !strings.Contains(r.out, "would remove: api_key") {
		t.Errorf("dry logout without --yes: exit %d", r.code)
	}
	r = e.run("", "auth", "logout", "--all", "--yes", "--dry-run", "--json")
	if r.code != 0 || r.errOut != "" || strings.Contains(r.out, "fixture-") {
		t.Fatalf("dry logout with --yes: exit %d", r.code)
	}
	m := r.json(t)
	keys, _ := m["would_remove"].([]any)
	if m["dry_run"] != true || len(keys) != len(values) || m["would_revoke"] != true {
		t.Fatal("expected a plan to remove the stored keys and revoke OAuth 2.0")
	}
	for k, v := range values {
		if got, _ := e.store.Get(k); got != v {
			t.Errorf("dry run changed %s", k)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) || e.fake.Calls() != 1 {
		t.Fatal("dry run changed state or sent a request")
	}
}

func TestAuthStatusStaysSpecFree(t *testing.T) {
	e := newAuthEnv(t)
	for _, args := range [][]string{{"auth", "status"}, {"auth", "status", "--json"}} {
		if r := e.run("", args...); r.code != 0 {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
		}
	}
	if n := e.loads.Load(); n != 0 {
		t.Errorf("auth status loaded the registry %d times", n)
	}
}

// A real call to an OAuth 2.0-only operation with only OAuth 1.0a
// configured fails locally with exit 4, and the fix names the operation:
// App.Send passes the operation id through xapi.Request.Operation.
func TestCallOAuth2OnlyNamesOperationInFix(t *testing.T) {
	e := newAuthEnv(t)
	r := e.run("", "call", "createUsersBookmark", "--id", "123", "--body", `{"tweet_id":"1"}`, "--yes")
	if r.code != 4 {
		t.Fatalf("exit %d, want 4 (auth); stderr %s", r.code, r.errOut)
	}
	m := r.errJSON(t)
	if fix, _ := m["fix"].(string); !strings.Contains(fix, "xcli auth login --for createUsersBookmark") {
		t.Errorf("error = %v", m)
	}

	// The dry-run preview says the same, without any request.
	r = e.run("", "users", "create-users-bookmark", "--id", "123", "--body", `{"tweet_id":"1"}`, "--dry-run")
	if r.code != 0 {
		t.Fatalf("dry run: exit %d %s", r.code, r.errOut)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(r.out), &p)
	if p["auth"] != "unresolved" || !strings.Contains(p["auth_error"].(string), "--for createUsersBookmark") {
		t.Errorf("preview = %v", p)
	}
}
