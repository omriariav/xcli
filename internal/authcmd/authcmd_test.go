package authcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/zalando/go-keyring"
)

func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Setenv("XCLI_CRED_BACKEND", "env")
	os.Unsetenv("XCLI_BASE_URL")
	// Refuse every non-loopback dial: no test may reach a real X host.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	d := &net.Dialer{}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return nil, fmt.Errorf("test guard: refusing to dial %s", addr)
		}
		return d.DialContext(ctx, network, addr)
	}
	http.DefaultTransport = tr
	// Never pop real dialogs or browsers.
	promptGUI = func(string) (string, error) { return "", fmt.Errorf("no gui in tests") }
	openBrowser = func(string) error { return nil }
	guiAvailable = func() bool { return false }
	stdinIsTerminal = func() bool { return false }
	os.Exit(m.Run())
}

type env struct {
	yes    bool
	ops    map[string]*OperationInfo
	store  *auth.MemoryStore
	out    *bytes.Buffer
	errOut *bytes.Buffer
	json   bool
	base   string
	sec    func() (string, string, []string)
}

func (e *env) deps() Deps {
	return Deps{
		Store: func() (auth.Store, error) { return e.store, nil },
		Client: func() (xapi.Requester, error) {
			return client.New(e.store, client.WithBaseURL(e.base), client.WithSleep(func(context.Context, time.Duration) error { return nil })), nil
		},
		Security: e.sec,
		Operation: func(name string) (*OperationInfo, error) {
			for _, op := range e.ops {
				if strings.EqualFold(op.ID, name) {
					return op, nil
				}
			}
			return nil, xerr.Usagef("unknown operation %q", name)
		},
		Yes:    func() bool { return e.yes },
		Out:    e.out,
		ErrOut: e.errOut,
		JSON:   func() bool { return e.json },
	}
}

func newEnv(vals map[string]string) *env {
	return &env{store: auth.NewMemoryStore(vals), out: &bytes.Buffer{}, errOut: &bytes.Buffer{}, base: "http://127.0.0.1:9"}
}

func run(t *testing.T, e *env, stdin string, args ...string) error {
	t.Helper()
	cmd := New(e.deps())
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(e.out)
	cmd.SetErr(e.errOut)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	return cmd.ExecuteContext(context.Background())
}

var o1 = map[string]string{"api_key": "SK-KEY", "api_secret": "SK-SECRET", "access_token": "SK-AT", "access_token_secret": "SK-ATS"}

func assertNoSecrets(t *testing.T, s string) {
	t.Helper()
	for _, v := range []string{"SK-KEY", "SK-SECRET", "SK-AT", "SK-ATS", "SK-ACCESS2", "SK-REFRESH2", "SK-BEARER", "SK-CSECRET"} {
		if strings.Contains(s, v) {
			t.Fatalf("secret %s leaked: %s", v, s)
		}
	}
}

func TestStatus(t *testing.T) {
	vals := map[string]string{
		"oauth2_client_id": "cid",
		"oauth2_token":     `{"access_token":"SK-ACCESS2","refresh_token":"SK-REFRESH2","expires_at":4102444800,"scope":["tweet.read","users.read"]}`,
	}
	for k, v := range o1 {
		vals[k] = v
	}
	e := newEnv(vals)
	e.json = true
	if err := run(t, e, "", "status"); err != nil {
		t.Fatal(err)
	}
	var rep statusReport
	if err := json.Unmarshal(e.out.Bytes(), &rep); err != nil {
		t.Fatalf("%v: %s", err, e.out)
	}
	if !rep.Schemes["oauth1"].Configured || !rep.Schemes["oauth2"].Configured || !rep.Schemes["bearer"].Configured {
		t.Fatalf("status = %s", e.out)
	}
	if o2 := rep.Schemes["oauth2"]; strings.Join(o2.Scopes, " ") != "tweet.read users.read" || *o2.Expired || !*o2.Refreshable || o2.ExpiresAt != "2100-01-01T00:00:00Z" {
		t.Fatalf("oauth2 = %+v", o2)
	}
	assertNoSecrets(t, e.out.String())

	// Empty store: text output with the exact fix commands.
	e2 := newEnv(map[string]string{"api_key": "SK-KEY"})
	if err := run(t, e2, "", "status"); err != nil {
		t.Fatal(err)
	}
	txt := e2.out.String()
	for _, want := range []string{"oauth1  not configured", "missing api_secret, access_token, access_token_secret", "`xcli auth setup`", "`xcli auth login --client-id <CLIENT_ID>`", "`xcli auth bearer --token-stdin`"} {
		if !strings.Contains(txt, want) {
			t.Errorf("status text lacks %q:\n%s", want, txt)
		}
	}
	assertNoSecrets(t, txt)
}

func TestSetup(t *testing.T) {
	// --from-env
	e := newEnv(nil)
	for k, v := range map[string]string{"X_API_KEY": "SK-KEY", "X_API_SECRET": "SK-SECRET", "X_ACCESS_TOKEN": "SK-AT", "X_ACCESS_TOKEN_SECRET": " SK-ATS\n"} {
		t.Setenv(k, v)
	}
	if err := run(t, e, "", "setup", "--from-env"); err != nil {
		t.Fatal(err)
	}
	if e.store.Values["access_token_secret"] != "SK-ATS" || len(e.store.Values) != 4 {
		t.Fatalf("stored %d values", len(e.store.Values))
	}
	assertNoSecrets(t, e.out.String()+e.errOut.String())
	t.Setenv("X_ACCESS_TOKEN", "")
	if err := run(t, newEnv(nil), "", "setup", "--from-env"); xerr.ExitCode(err) != 2 || !strings.Contains(err.Error(), "X_ACCESS_TOKEN") {
		t.Fatalf("partial env: %v", err)
	}

	// Dialogs.
	defer func(g func(string) (string, error), a func() bool) { promptGUI, guiAvailable = g, a }(promptGUI, guiAvailable)
	guiAvailable = func() bool { return true }
	answers := map[string]string{
		setupLabels["api_key"]: "SK-KEY", setupLabels["api_secret"]: "SK-SECRET",
		setupLabels["access_token"]: "SK-AT", setupLabels["access_token_secret"]: "SK-ATS",
	}
	promptGUI = func(l string) (string, error) { return answers[l], nil }
	e = newEnv(nil)
	if err := run(t, e, "", "setup"); err != nil {
		t.Fatal(err)
	}
	if e.store.Values["api_secret"] != "SK-SECRET" {
		t.Fatal("dialog values not stored")
	}
	assertNoSecrets(t, e.out.String()+e.errOut.String())

	// Cancel: nothing stored.
	promptGUI = func(l string) (string, error) {
		if l == setupLabels["access_token"] {
			return "", errCanceled
		}
		return "v", nil
	}
	e = newEnv(nil)
	if err := run(t, e, "", "setup"); xerr.ExitCode(err) != 2 || len(e.store.Values) != 0 {
		t.Fatalf("cancel: %v, stored %d", err, len(e.store.Values))
	}

	// No GUI and no terminal: a clear usage error.
	guiAvailable = func() bool { return false }
	if err := run(t, newEnv(nil), "", "setup"); xerr.ExitCode(err) != 2 || !strings.Contains(err.Error(), "--from-env") {
		t.Fatalf("no tty: %v", err)
	}
}

func TestBearer(t *testing.T) {
	e := newEnv(nil)
	if err := run(t, e, "SK-BEARER\n", "bearer", "--token-stdin"); err != nil {
		t.Fatal(err)
	}
	if e.store.Values["bearer_token"] != "SK-BEARER" {
		t.Fatal("not stored")
	}
	assertNoSecrets(t, e.out.String())
	if err := run(t, newEnv(nil), "", "bearer", "--token-stdin"); xerr.ExitCode(err) != 2 {
		t.Fatalf("empty stdin: %v", err)
	}
	if err := run(t, newEnv(nil), "", "bearer"); xerr.ExitCode(err) != 4 || !strings.Contains(err.Error(), "xcli auth setup") {
		t.Fatalf("no keys: %v", err)
	}

	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = append(got, r.Method+" "+r.URL.Path+" "+r.PostForm.Get("grant_type")+" "+r.Header.Get("Authorization"))
		if r.URL.Path == "/fail/oauth2/token" {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"errors":[{"code":99,"message":"Unable to verify your credentials"}]}`)
			return
		}
		fmt.Fprint(w, `{"token_type":"bearer","access_token":"SK-BEARER"}`)
	}))
	defer srv.Close()
	e = newEnv(o1)
	e.base = srv.URL
	if err := run(t, e, "", "bearer"); err != nil {
		t.Fatal(err)
	}
	if e.store.Values["bearer_token"] != "SK-BEARER" || len(got) != 1 || got[0] != "POST /oauth2/token client_credentials "+auth.BasicAuth("SK-KEY", "SK-SECRET") {
		t.Fatalf("derive: %v", got)
	}
	assertNoSecrets(t, e.out.String()+e.errOut.String())
	e = newEnv(o1)
	e.base = srv.URL + "/fail"
	err := run(t, e, "", "bearer")
	if xerr.ExitCode(err) != 4 || !strings.Contains(err.Error(), "Unable to verify") {
		t.Fatalf("derive failure: %v", err)
	}
	assertNoSecrets(t, err.Error())
}

func TestHelpMentionsCommands(t *testing.T) {
	cmd := New(newEnv(nil).deps())
	var names []string
	for _, c := range cmd.Commands() {
		names = append(names, c.Name())
	}
	if strings.Join(names, ",") != "bearer,check,login,logout,scopes,setup,status" {
		t.Fatalf("subcommands = %v", names)
	}
}

// stuckKeyring behaves like a macOS keychain waiting for approval.
type stuckKeyring struct{ calls int }

func (k *stuckKeyring) Get(_, u string) (string, error) {
	k.calls++
	return "", &auth.KeychainUnreadableError{Key: u, Cause: auth.CauseTimeout, Timeout: 30 * time.Second}
}
func (k *stuckKeyring) Set(_, _, _ string) error { return nil }
func (k *stuckKeyring) Delete(_, _ string) error { return nil }

func TestStatusKeychainLocked(t *testing.T) {
	kr := &stuckKeyring{}
	st, err := auth.NewStoreWith(auth.StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: kr,
		Getenv: func(k string) string { return map[string]string{"X_BEARER_TOKEN": "SK-BEARER"}[k] }})
	if err != nil {
		t.Fatal(err)
	}
	for _, asJSON := range []bool{true, false} {
		e := newEnv(nil)
		e.json = asJSON
		d := e.deps()
		d.Store = func() (auth.Store, error) { return st, nil }
		cmd := New(d)
		cmd.SetArgs([]string{"status"})
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		if err := cmd.Execute(); err != nil {
			t.Fatalf("status failed: %v", err)
		}
		out := e.out.String()
		assertNoSecrets(t, out)
		if asJSON {
			var rep statusReport
			if err := json.Unmarshal(e.out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Keyring != "locked: approval needed" || rep.Fix != auth.KeychainApprovalFix || !strings.Contains(rep.Warning, "Always Allow") {
				t.Fatalf("report = %s", out)
			}
			if o1 := rep.Schemes["oauth1"]; o1.Configured || !o1.Unknown || o1.Fix != auth.KeychainApprovalFix {
				t.Fatalf("oauth1 = %+v", o1)
			}
			if b := rep.Schemes["bearer"]; !b.Configured || b.Source != "env" {
				t.Fatalf("bearer from env = %+v", b)
			}
		} else if !strings.Contains(out, "keyring: locked: approval needed") || !strings.Contains(out, "oauth1  unknown (keyring unreadable, see above)") || !strings.Contains(out, "bearer  configured (source: env)") {
			t.Fatalf("text = %s", out)
		}
	}
	if kr.calls != 1 {
		t.Fatalf("keychain read %d times, want 1 (fail fast)", kr.calls)
	}
}

type errKeyring struct{ err error }

func (k *errKeyring) Get(_, _ string) (string, error) { return "", k.err }
func (k *errKeyring) Set(_, _, _ string) error        { return nil }
func (k *errKeyring) Delete(_, _ string) error        { return nil }

// `auth status` never fails because the keyring is unreadable.
func TestStatusKeyringUnreadable(t *testing.T) {
	cases := []struct {
		name, state, fix string
		err              error
	}{
		{"dark wake", "unavailable: no UI possible (screen locked or display asleep)", auth.KeychainApprovalFix, &auth.KeychainUnreadableError{Key: "api_key", Cause: auth.CauseNoUI, Status: 24}},
		{"no session", "unavailable: no interactive session", auth.KeychainApprovalFix, &auth.KeychainUnreadableError{Key: "api_key", Cause: auth.CauseNoSession, Status: 36}},
		{"generic", "error: exit status 99", auth.KeyringBypassFix, errors.New("exit status 99")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := auth.NewStoreWith(auth.StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: &errKeyring{tc.err},
				Getenv: func(k string) string { return map[string]string{"X_BEARER_TOKEN": "SK-BEARER"}[k] }})
			if err != nil {
				t.Fatal(err)
			}
			e := newEnv(nil)
			e.json = true
			d := e.deps()
			d.Store = func() (auth.Store, error) { return st, nil }
			cmd := New(d)
			cmd.SetArgs([]string{"status"})
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			if err := cmd.Execute(); err != nil {
				t.Fatalf("status failed: %v", err)
			}
			var rep statusReport
			if err := json.Unmarshal(e.out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			if rep.Keyring != tc.state || rep.Fix != tc.fix || rep.Warning == "" {
				t.Fatalf("report = %s", e.out)
			}
			if o1 := rep.Schemes["oauth1"]; !o1.Unknown || o1.Configured || o1.Fix != tc.fix {
				t.Fatalf("oauth1 = %+v", o1)
			}
			if b := rep.Schemes["bearer"]; !b.Configured || b.Source != "env" {
				t.Fatalf("bearer = %+v", b)
			}
			assertNoSecrets(t, e.out.String())
		})
	}
}
