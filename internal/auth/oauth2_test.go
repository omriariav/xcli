package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/xerr"
)

type tokenServer struct {
	*httptest.Server
	mu    sync.Mutex
	forms []url.Values
	auths []string
	reply func(form url.Values) (int, any)
}

func newTokenServer(t *testing.T, reply func(url.Values) (int, any)) *tokenServer {
	ts := &tokenServer{reply: reply}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		ts.mu.Lock()
		ts.forms = append(ts.forms, r.PostForm)
		ts.auths = append(ts.auths, r.Header.Get("Authorization"))
		ts.mu.Unlock()
		code, body := ts.reply(r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestLoginPKCE(t *testing.T) {
	var mu sync.Mutex
	var challenge string
	ts := newTokenServer(t, func(f url.Values) (int, any) {
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		mu.Lock()
		defer mu.Unlock()
		if f.Get("grant_type") != "authorization_code" || f.Get("code") != "the-code" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || f.Get("client_id") != "cid" {
			return 400, map[string]string{"error": "invalid_grant", "error_description": "bad exchange"}
		}
		return 200, map[string]any{"access_token": "AT", "refresh_token": "RT", "expires_in": 7200, "token_type": "bearer", "scope": "users.read tweet.read offline.access"}
	})
	var redirect string
	opts := LoginOptions{
		Config: OAuth2Config{ClientID: "cid", AuthURL: "https://auth.invalid/authorize", TokenURL: ts.URL + "/2/oauth2/token", Scopes: []string{"tweet.read", "users.read", "offline.access"}},
		Port:   0,
		Listening: func(r string) {
			redirect = r
		},
		ShowURL: func(authURL string) {
			u, err := url.Parse(authURL)
			if err != nil {
				t.Error(err)
				return
			}
			q := u.Query()
			mu.Lock()
			challenge = q.Get("code_challenge")
			mu.Unlock()
			if q.Get("code_challenge_method") != "S256" || q.Get("response_type") != "code" || q.Get("redirect_uri") != redirect ||
				q.Get("scope") != "tweet.read users.read offline.access" || q.Get("client_id") != "cid" {
				t.Errorf("authorize URL params wrong: %v", q)
			}
			go func() {
				// A forged callback with the wrong state is rejected and ignored.
				resp, err := http.Get(redirect + "?code=evil&state=wrong")
				if err == nil {
					if resp.StatusCode != 400 {
						t.Errorf("wrong state got %d", resp.StatusCode)
					}
					resp.Body.Close()
				}
				resp, err = http.Get(redirect + "?code=the-code&state=" + url.QueryEscape(q.Get("state")))
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}()
		},
		Timeout: 10 * time.Second,
	}
	tok, err := Login(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(redirect, "http://127.0.0.1:") || !strings.HasSuffix(redirect, "/callback") {
		t.Fatalf("redirect = %q", redirect)
	}
	if tok.AccessToken != "AT" || tok.RefreshToken != "RT" || tok.ExpiresAt == 0 {
		t.Fatalf("token = %#v", *tok)
	}
	if strings.Join(tok.Scope, " ") != "offline.access tweet.read users.read" {
		t.Fatalf("scope = %v", tok.Scope)
	}
	if ts.auths[0] != "" {
		t.Fatalf("public client sent Authorization header")
	}
}

func TestLoginDeniedAndConfidential(t *testing.T) {
	ts := newTokenServer(t, func(f url.Values) (int, any) {
		return 200, map[string]any{"access_token": "AT", "token_type": "bearer"}
	})
	// Denied.
	_, err := Login(context.Background(), LoginOptions{
		Config: OAuth2Config{ClientID: "cid", AuthURL: "https://auth.invalid/a", TokenURL: ts.URL},
		ShowURL: func(a string) {
			u, _ := url.Parse(a)
			go http.Get(u.Query().Get("redirect_uri") + "?error=access_denied&state=" + url.QueryEscape(u.Query().Get("state")))
		},
		Timeout: 10 * time.Second,
	})
	if xerr.ExitCode(err) != 4 || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("denied: %v", err)
	}
	// Confidential client: HTTP Basic, no client_secret in the body.
	tok, err := Login(context.Background(), LoginOptions{
		Config: OAuth2Config{ClientID: "cid", ClientSecret: "csecret", AuthURL: "https://auth.invalid/a", TokenURL: ts.URL, Scopes: []string{"users.read"}},
		ShowURL: func(a string) {
			u, _ := url.Parse(a)
			go http.Get(u.Query().Get("redirect_uri") + "?code=c&state=" + url.QueryEscape(u.Query().Get("state")))
		},
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ts.auths[len(ts.auths)-1], "Basic ") || ts.forms[len(ts.forms)-1].Get("client_secret") != "" {
		t.Fatalf("confidential exchange wrong: %q %v", ts.auths, ts.forms)
	}
	if len(tok.Scope) != 0 {
		t.Fatalf("no scope in the response must give no scopes, got %v", tok.Scope)
	}
	// Timeout.
	_, err = Login(context.Background(), LoginOptions{Config: OAuth2Config{ClientID: "cid", TokenURL: ts.URL}, Timeout: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
	if _, err := Login(context.Background(), LoginOptions{}); xerr.ExitCode(err) != 2 {
		t.Fatalf("missing client id: %v", err)
	}
}

func TestRefresh(t *testing.T) {
	ts := newTokenServer(t, func(f url.Values) (int, any) {
		if f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "RT1" {
			return 400, map[string]string{"error": "invalid_request", "error_description": "Value passed for the token was invalid."}
		}
		return 200, map[string]any{"access_token": "AT2", "refresh_token": "RT2", "expires_in": 7200, "token_type": "bearer"}
	})
	old := &OAuth2Token{AccessToken: "AT1", RefreshToken: "RT1", Scope: []string{"a", "b"}, ExpiresAt: 1}
	cfg := OAuth2Config{ClientID: "cid", TokenURL: ts.URL}
	nt, err := Refresh(context.Background(), ts.Client(), cfg, old)
	if err != nil {
		t.Fatal(err)
	}
	if nt.AccessToken != "AT2" || nt.RefreshToken != "RT2" || strings.Join(nt.Scope, ",") != "a,b" {
		t.Fatalf("refreshed = %#v", *nt)
	}
	if ts.forms[0].Get("client_id") != "cid" {
		t.Fatalf("public refresh lacks client_id")
	}
	_, err = Refresh(context.Background(), ts.Client(), cfg, &OAuth2Token{AccessToken: "x", RefreshToken: "SECRET-RT"})
	if xerr.ExitCode(err) != 4 || strings.Contains(err.Error(), "SECRET-RT") || !strings.Contains(err.Error(), "invalid_request") {
		t.Fatalf("bad refresh: %v", err)
	}
	if _, err := Refresh(context.Background(), nil, cfg, &OAuth2Token{AccessToken: "x"}); xerr.ExitCode(err) != 4 {
		t.Fatalf("no refresh token: %v", err)
	}
	if _, err := Refresh(context.Background(), nil, OAuth2Config{}, old); err == nil || !strings.Contains(err.Error(), "--client-id") {
		t.Fatalf("no client id: %v", err)
	}
}

func TestOAuth2TokenHelpers(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		exp  int64
		want bool
	}{{0, false}, {999, true}, {1030, true}, {1061, false}}
	for _, c := range cases {
		if got := (&OAuth2Token{ExpiresAt: c.exp}).Expired(now); got != c.want {
			t.Errorf("Expired(exp=%d) = %t", c.exp, got)
		}
	}
	tok := &OAuth2Token{Scope: []string{"tweet.read", "users.read"}}
	if m := tok.MissingScopes([]string{"tweet.read", "bookmark.write"}); len(m) != 1 || m[0] != "bookmark.write" {
		t.Fatalf("MissingScopes = %v", m)
	}
	if m := (&OAuth2Token{}).MissingScopes([]string{"x"}); m != nil {
		t.Fatalf("unknown scope list should cover all: %v", m)
	}

	s := NewMemoryStore(nil)
	if tk, err := LoadOAuth2Token(s); tk != nil || err != nil {
		t.Fatalf("absent = %v %v", tk, err)
	}
	SaveOAuth2Token(s, &OAuth2Token{AccessToken: "A", Scope: []string{"x"}, ExpiresAt: 5})
	if tk, err := LoadOAuth2Token(s); err != nil || tk.AccessToken != "A" || tk.ExpiresAt != 5 {
		t.Fatalf("roundtrip = %v %v", tk, err)
	}
	s.Set(KeyOAuth2Token, "not json SECRET")
	if _, err := LoadOAuth2Token(s); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("corrupt = %v", err)
	}
}

func TestFormsAndBearerParse(t *testing.T) {
	f, h := BearerTokenForm("key one", "sec/ret")
	if f.Get("grant_type") != "client_credentials" {
		t.Fatal(f)
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
	if string(raw) != "key+one:sec%2Fret" {
		t.Fatalf("basic = %q", raw)
	}
	f, h = RevokeForm("cid", "", "tok", "access_token")
	if h != "" || f.Get("client_id") != "cid" || f.Get("token") != "tok" || f.Get("token_type_hint") != "access_token" {
		t.Fatalf("public revoke = %v %q", f, h)
	}
	f, h = RevokeForm("cid", "cs", "tok", "")
	if h == "" || f.Get("client_id") != "" {
		t.Fatalf("confidential revoke = %v %q", f, h)
	}
	cases := []struct {
		body string
		want string
		ok   bool
	}{
		{`{"token_type":"bearer","access_token":"AAAA%3D"}`, "AAAA%3D", true},
		{`{"access_token":"x"}`, "x", true},
		{`{"token_type":"mac","access_token":"x"}`, "", false},
		{`{"errors":[{"code":99}]}`, "", false},
		{`nope`, "", false},
	}
	for _, c := range cases {
		got, err := ParseBearerResponse([]byte(c.body))
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("ParseBearerResponse(%s) = %q, %v", c.body, got, err)
		}
	}
}
