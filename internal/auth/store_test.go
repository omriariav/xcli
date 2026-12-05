package auth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/xerr"
	"github.com/zalando/go-keyring"
)

var realDefaultKeyring func(func(string) string) (Keyring, error)

func TestMain(m *testing.M) {
	// Never touch the real OS keychain from tests: go-keyring is mocked and
	// the macOS security reader is replaced by the (mocked) go-keyring.
	keyring.MockInit()
	realDefaultKeyring = defaultKeyring
	defaultKeyring = func(func(string) string) (Keyring, error) { return goKeyring{}, nil }
	os.Setenv("XCLI_CRED_BACKEND", "env")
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
	os.Exit(m.Run())
}

// countingKeyring is an in-memory Keyring that counts calls.
type countingKeyring struct {
	vals            map[string]string
	gets, sets, del int
	err             error
}

func (k *countingKeyring) Get(s, u string) (string, error) {
	k.gets++
	if k.err != nil {
		return "", k.err
	}
	if s != Service {
		return "", keyring.ErrNotFound
	}
	v, ok := k.vals[u]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return v, nil
}

func (k *countingKeyring) Set(s, u, p string) error {
	k.sets++
	if k.err != nil {
		return k.err
	}
	if k.vals == nil {
		k.vals = map[string]string{}
	}
	k.vals[u] = p
	return nil
}

func (k *countingKeyring) Delete(s, u string) error {
	k.del++
	if k.err != nil {
		return k.err
	}
	if _, ok := k.vals[u]; !ok {
		return keyring.ErrNotFound
	}
	delete(k.vals, u)
	return nil
}

func envFunc(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestStoreEnvBackend(t *testing.T) {
	all4 := map[string]string{"X_API_KEY": "k", "X_API_SECRET": "s", "X_ACCESS_TOKEN": "t", "X_ACCESS_TOKEN_SECRET": "ts", "X_BEARER_TOKEN": "b"}
	partial := map[string]string{"X_API_KEY": "k", "X_API_SECRET": "s", "X_BEARER_TOKEN": "b"}
	tests := []struct {
		name string
		env  map[string]string
		key  string
		want string
		src  string
	}{
		{"all four oauth1", all4, KeyAccessTokenSecret, "ts", "env"},
		{"partial oauth1 ignored", partial, KeyAPIKey, "", ""},
		{"bearer independent", partial, KeyBearerToken, "b", "env"},
		{"no env var for oauth2 token", all4, KeyOAuth2Token, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := NewStoreWith(StoreOptions{Backend: "env", Home: t.TempDir(), Getenv: envFunc(tt.env)})
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(tt.key)
			if err != nil || got != tt.want {
				t.Fatalf("Get = %q, %v; want %q", got, err, tt.want)
			}
			if src := s.Source(tt.key); src != tt.src {
				t.Fatalf("Source = %q, want %q", src, tt.src)
			}
			if s.Backend() != "env" {
				t.Fatalf("Backend = %q", s.Backend())
			}
		})
	}
	s, _ := NewStoreWith(StoreOptions{Backend: "env", Home: t.TempDir(), Getenv: envFunc(nil)})
	err := s.Set(KeyBearerToken, "x")
	if xerr.ExitCode(err) != 4 {
		t.Fatalf("Set on env backend: %v (exit %d), want auth error", err, xerr.ExitCode(err))
	}
}

func TestStoreFileBackend(t *testing.T) {
	home := filepath.Join(t.TempDir(), "xcli")
	s, err := NewStoreWith(StoreOptions{Backend: "file", Home: home, Getenv: envFunc(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(KeyBearerToken, "BEARER-SECRET"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(KeyAPIKey, "KEY"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "credentials.json")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %o, want 600", fi.Mode().Perm())
	}
	di, _ := os.Stat(home)
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %o, want 700", di.Mode().Perm())
	}
	// A fresh store (new process) reads it back.
	s2, _ := NewStoreWith(StoreOptions{Backend: "file", Home: home, Getenv: envFunc(nil)})
	if v, _ := s2.Get(KeyBearerToken); v != "BEARER-SECRET" {
		t.Fatalf("Get = %q", v)
	}
	if s2.Source(KeyBearerToken) != "file" || s2.Backend() != "file" {
		t.Fatalf("source/backend wrong")
	}
	if err := s2.Delete(KeyBearerToken); err != nil {
		t.Fatal(err)
	}
	s3, _ := NewStoreWith(StoreOptions{Backend: "file", Home: home, Getenv: envFunc(nil)})
	if v, _ := s3.Get(KeyBearerToken); v != "" {
		t.Fatalf("deleted value still there: %q", v)
	}
	if v, _ := s3.Get(KeyAPIKey); v != "KEY" {
		t.Fatalf("other value lost: %q", v)
	}
	// Corrupt file: error must not echo the content.
	os.WriteFile(path, []byte(`{"api_key": SECRETVALUE`), 0o600)
	s4, _ := NewStoreWith(StoreOptions{Backend: "file", Home: home, Getenv: envFunc(nil)})
	_, err = s4.Get(KeyAPIKey)
	if err == nil || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("corrupt file error = %v", err)
	}
}

func TestStoreKeyringBackendPythonCompat(t *testing.T) {
	// The Python plugin stored plain strings under service x-api.
	keyring.MockInit()
	for k, v := range map[string]string{"api_key": "pk", "api_secret": "ps", "access_token": "123-at", "access_token_secret": "ats"} {
		if err := keyring.Set("x-api", k, v); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Getenv: envFunc(nil)})
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadOAuth1(s)
	if err != nil {
		t.Fatal(err)
	}
	if c != (OAuth1Credentials{"pk", "ps", "123-at", "ats"}) || !c.Complete() {
		t.Fatalf("LoadOAuth1 = %#v", c)
	}
	if s.Source(KeyAPIKey) != "keyring" || s.Backend() != "keyring" {
		t.Fatalf("source/backend wrong")
	}
	// Env (all four) overrides the keyring.
	s2, _ := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Getenv: envFunc(map[string]string{"X_API_KEY": "ek", "X_API_SECRET": "es", "X_ACCESS_TOKEN": "et", "X_ACCESS_TOKEN_SECRET": "ets"})})
	if v, _ := s2.Get(KeyAPIKey); v != "ek" || s2.Source(KeyAPIKey) != "env" {
		t.Fatalf("env did not win: %q", v)
	}
}

func TestStoreCachesLookups(t *testing.T) {
	kr := &countingKeyring{vals: map[string]string{"api_key": "v"}}
	s, _ := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: kr, Getenv: envFunc(nil)})
	for i := 0; i < 3; i++ {
		s.Get(KeyAPIKey)
		s.Get(KeyBearerToken) // absent: cached too
		s.Source(KeyAPIKey)
	}
	if kr.gets != 2 {
		t.Fatalf("keyring Get called %d times, want 2", kr.gets)
	}
}

func TestStoreAutoFallback(t *testing.T) {
	home := t.TempDir()
	kr := &countingKeyring{}
	s, _ := NewStoreWith(StoreOptions{Home: home, Keyring: kr, Getenv: envFunc(map[string]string{"XCLI_CRED_BACKEND": "auto"}),
		Probe: func(Keyring) error { return errors.New("no secret service") }})
	if s.Backend() != "file" {
		t.Fatalf("Backend = %q, want file", s.Backend())
	}
	if err := s.Set(KeyBearerToken, "b"); err != nil {
		t.Fatal(err)
	}
	if kr.sets != 0 || kr.gets != 0 {
		t.Fatalf("unusable keyring was used")
	}
	if _, err := os.Stat(filepath.Join(home, "credentials.json")); err != nil {
		t.Fatal(err)
	}

	// Usable keyring: writes go there; reads fall through to the file.
	kr2 := &countingKeyring{}
	s2, _ := NewStoreWith(StoreOptions{Backend: "auto", Home: home, Keyring: kr2, Getenv: envFunc(nil), Probe: func(Keyring) error { return nil }})
	if s2.Backend() != "keyring" {
		t.Fatalf("Backend = %q", s2.Backend())
	}
	if v, _ := s2.Get(KeyBearerToken); v != "b" || s2.Source(KeyBearerToken) != "file" {
		t.Fatalf("file fallthrough failed: %q", v)
	}
	if err := s2.Set(KeyAPIKey, "k"); err != nil || kr2.vals["api_key"] != "k" {
		t.Fatalf("Set did not reach keyring: %v", err)
	}
	if err := s2.Delete(KeyBearerToken); err != nil {
		t.Fatal(err)
	}
	s3, _ := NewStoreWith(StoreOptions{Backend: "auto", Home: home, Keyring: kr2, Getenv: envFunc(nil), Probe: func(Keyring) error { return nil }})
	if v, _ := s3.Get(KeyBearerToken); v != "" {
		t.Fatalf("Delete did not clear the file copy")
	}
}

func TestDefaultProbe(t *testing.T) {
	if err := defaultProbe(&countingKeyring{}); err != nil {
		t.Fatalf("not-found should mean usable: %v", err)
	}
	if err := defaultProbe(&countingKeyring{err: errors.New("dbus: no session bus")}); err == nil {
		t.Fatal("error should mean unusable")
	}
}

func TestStoreKeyringErrors(t *testing.T) {
	kr := &countingKeyring{err: errors.New("exit status 51")}
	s, _ := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: kr, Getenv: envFunc(nil)})
	_, err := s.Get(KeyAPIKey)
	if xerr.ExitCode(err) != 4 || !strings.Contains(err.Error(), "XCLI_CRED_BACKEND") {
		t.Fatalf("Get error = %v", err)
	}
	if err := s.Set(KeyAPIKey, "TOPSECRET"); err == nil || strings.Contains(err.Error(), "TOPSECRET") {
		t.Fatalf("Set error = %v", err)
	}
}

func TestStoreValidation(t *testing.T) {
	if _, err := NewStoreWith(StoreOptions{Backend: "vault", Home: t.TempDir()}); xerr.ExitCode(err) != 2 {
		t.Fatalf("bad backend: %v", err)
	}
	s, _ := NewStoreWith(StoreOptions{Backend: "env", Home: t.TempDir(), Getenv: envFunc(nil)})
	if _, err := s.Get("password"); xerr.ExitCode(err) != 2 {
		t.Fatalf("unknown key: %v", err)
	}
}

func TestNewStoreHonoursEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XCLI_HOME", home)
	t.Setenv("XCLI_CRED_BACKEND", "file")
	s, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set(KeyBearerToken, "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "credentials.json")); err != nil {
		t.Fatal(err)
	}
}

func TestStoreRedaction(t *testing.T) {
	s, _ := NewStoreWith(StoreOptions{Backend: "env", Home: t.TempDir(), Getenv: envFunc(map[string]string{"X_BEARER_TOKEN": "SUPERSECRET"})})
	s.Get(KeyBearerToken)
	m := NewMemoryStore(map[string]string{"bearer_token": "SUPERSECRET"})
	tok := &OAuth2Token{AccessToken: "SUPERSECRET", RefreshToken: "SUPERSECRET"}
	cfg := OAuth2Config{ClientID: "id", ClientSecret: "SUPERSECRET"}
	for _, v := range []any{s, m, tok, cfg, &cfg} {
		for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
			if out := fmt.Sprintf(f, v); strings.Contains(out, "SUPERSECRET") {
				t.Errorf("%s of %T leaked: %s", f, v, out)
			}
		}
	}
}
