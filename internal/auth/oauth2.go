package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/xerr"
	"golang.org/x/oauth2"
)

// OAuth 2.0 defaults.
const (
	DefaultAuthorizeURL = "https://x.com/i/oauth2/authorize"
	DefaultTokenURL     = "https://api.x.com/2/oauth2/token"
	DefaultRevokeURL    = "https://api.x.com/2/oauth2/revoke"
	DefaultLoginPort    = 8739
	// TokenPath / RevokePath are relative to the API base URL.
	TokenPath  = "/2/oauth2/token"
	RevokePath = "/2/oauth2/revoke"
	// BearerTokenPath is the app-only (client_credentials) endpoint.
	BearerTokenPath = "/oauth2/token"
)

// expirySkew refreshes a token this long before it actually expires.
const expirySkew = 60 * time.Second

// OAuth2Token is the JSON stored under oauth2_token.
type OAuth2Token struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token,omitempty"`
	ExpiresAt    int64    `json:"expires_at,omitempty"` // epoch seconds, 0 = unknown
	Scope        []string `json:"scope,omitempty"`
	TokenType    string   `json:"token_type,omitempty"`
}

// String never prints token values.
func (t *OAuth2Token) String() string {
	if t == nil {
		return "OAuth2Token(nil)"
	}
	return fmt.Sprintf("OAuth2Token{access_token=***, refresh=%t, expires_at=%d, scope=%v}", t.RefreshToken != "", t.ExpiresAt, t.Scope)
}

// Format makes every verb redact.
func (t *OAuth2Token) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(t.String())) }

// Expired reports whether the token is past (or within a minute of) expiry.
// A zero ExpiresAt is treated as not expired.
func (t *OAuth2Token) Expired(now time.Time) bool {
	return t.ExpiresAt != 0 && !now.Add(expirySkew).Before(time.Unix(t.ExpiresAt, 0))
}

// MissingScopes returns the scopes in need that the token was not granted.
// A token with an unknown (empty) scope list is assumed to cover everything.
func (t *OAuth2Token) MissingScopes(need []string) []string {
	if len(t.Scope) == 0 {
		return nil
	}
	have := map[string]bool{}
	for _, s := range t.Scope {
		have[s] = true
	}
	var miss []string
	for _, s := range need {
		if !have[s] {
			miss = append(miss, s)
		}
	}
	return miss
}

// LoadOAuth2Token returns the stored token, or nil when none is stored.
func LoadOAuth2Token(s Store) (*OAuth2Token, error) {
	raw, err := s.Get(KeyOAuth2Token)
	if err != nil || raw == "" {
		return nil, err
	}
	var t OAuth2Token
	if err := json.Unmarshal([]byte(raw), &t); err != nil || (t.AccessToken == "" && t.RefreshToken == "") {
		return nil, xerr.Authf("the stored OAuth 2.0 token is unreadable; run `xcli auth logout --oauth2` then `xcli auth login`")
	}
	return &t, nil
}

// SaveOAuth2Token stores t as JSON under oauth2_token.
func SaveOAuth2Token(s Store, t *OAuth2Token) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return s.Set(KeyOAuth2Token, string(b))
}

// OAuth2Config identifies the OAuth 2.0 client and endpoints.
type OAuth2Config struct {
	ClientID     string
	ClientSecret string // "" = public client
	AuthURL      string
	TokenURL     string
	RedirectURL  string
	Scopes       []string
}

// String never prints the client secret.
func (c OAuth2Config) String() string {
	return fmt.Sprintf("OAuth2Config{client_id=%s, confidential=%t, auth=%s, token=%s}", c.ClientID, c.ClientSecret != "", c.AuthURL, c.TokenURL)
}

// Format makes every verb redact.
func (c OAuth2Config) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(c.String())) }

func (c OAuth2Config) oauth2() *oauth2.Config {
	style := oauth2.AuthStyleInParams // public client: client_id in the body
	if c.ClientSecret != "" {
		style = oauth2.AuthStyleInHeader // confidential: HTTP Basic
	}
	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: c.ClientSecret,
		Endpoint:     oauth2.Endpoint{AuthURL: c.AuthURL, TokenURL: c.TokenURL, AuthStyle: style},
		RedirectURL:  c.RedirectURL,
		Scopes:       c.Scopes,
	}
}

func fromOAuth2(t *oauth2.Token, prev *OAuth2Token) *OAuth2Token {
	out := &OAuth2Token{AccessToken: t.AccessToken, RefreshToken: t.RefreshToken, TokenType: t.TokenType}
	if !t.Expiry.IsZero() {
		out.ExpiresAt = t.Expiry.Unix()
	}
	if s, ok := t.Extra("scope").(string); ok && s != "" {
		out.Scope = strings.Fields(s)
	}
	if prev != nil {
		if out.RefreshToken == "" {
			out.RefreshToken = prev.RefreshToken
		}
		if len(out.Scope) == 0 {
			out.Scope = prev.Scope
		}
	}
	sort.Strings(out.Scope)
	return out
}

func withHTTPClient(ctx context.Context, hc *http.Client) context.Context {
	if hc == nil {
		return ctx
	}
	return context.WithValue(ctx, oauth2.HTTPClient, hc)
}

// tokenError converts an x/oauth2 error into an auth error without echoing
// the token endpoint's raw response body.
func tokenError(action string, err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		msg := fmt.Sprintf("%s failed", action)
		if re.Response != nil {
			msg += fmt.Sprintf(" (HTTP %d)", re.Response.StatusCode)
		}
		if re.ErrorCode != "" {
			msg += ": " + re.ErrorCode
		}
		if re.ErrorDescription != "" {
			msg += ": " + re.ErrorDescription
		}
		e := &xerr.Error{Kind: xerr.KindAuth, Message: msg}
		if re.Response != nil {
			e.Status = re.Response.StatusCode
		}
		return e
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return xerr.Networkf(ue.Err, "%s failed", action)
	}
	return &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("%s failed: %s", action, safeErr(err))}
}

// Refresh exchanges tok's refresh token for a new token.
func Refresh(ctx context.Context, hc *http.Client, cfg OAuth2Config, tok *OAuth2Token) (*OAuth2Token, error) {
	if tok == nil || tok.RefreshToken == "" {
		return nil, xerr.Authf("the OAuth 2.0 token has expired and has no refresh token; run `xcli auth login` (include the offline.access scope to get one)")
	}
	if cfg.ClientID == "" {
		return nil, xerr.Authf("cannot refresh the OAuth 2.0 token: no client ID stored; run `xcli auth login --client-id <CLIENT_ID>`")
	}
	src := cfg.oauth2().TokenSource(withHTTPClient(ctx, hc), &oauth2.Token{RefreshToken: tok.RefreshToken})
	nt, err := src.Token()
	if err != nil {
		return nil, tokenError("refreshing the OAuth 2.0 token", err)
	}
	return fromOAuth2(nt, tok), nil
}

// RevokeForm returns the form body and optional Authorization header for
// POST /2/oauth2/revoke.
func RevokeForm(clientID, clientSecret, token, hint string) (url.Values, string) {
	form := url.Values{"token": {token}}
	if hint != "" {
		form.Set("token_type_hint", hint)
	}
	if clientSecret != "" {
		return form, BasicAuth(clientID, clientSecret)
	}
	form.Set("client_id", clientID)
	return form, ""
}

// BasicAuth returns an HTTP Basic Authorization value with both parts
// form-urlencoded first (RFC 6749 §2.3.1).
func BasicAuth(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(user)+":"+url.QueryEscape(pass)))
}

// BearerTokenForm returns the form body and Authorization header for the
// app-only bearer token request (POST /oauth2/token, client_credentials).
func BearerTokenForm(apiKey, apiSecret string) (url.Values, string) {
	return url.Values{"grant_type": {"client_credentials"}}, BasicAuth(apiKey, apiSecret)
}

// ParseBearerResponse extracts access_token from a /oauth2/token response.
func ParseBearerResponse(body []byte) (string, error) {
	var r struct {
		TokenType   string `json:"token_type"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.AccessToken == "" {
		return "", xerr.Authf("the bearer token response did not contain an access_token")
	}
	if r.TokenType != "" && !strings.EqualFold(r.TokenType, "bearer") {
		return "", xerr.Authf("the bearer token response has token_type %q, want bearer", r.TokenType)
	}
	return r.AccessToken, nil
}

// LoginOptions drives Login.
type LoginOptions struct {
	Config     OAuth2Config // RedirectURL is set by Login
	Host       string       // loopback host; default 127.0.0.1
	Port       int          // callers pass DefaultLoginPort; 0 picks a free port (tests)
	HTTPClient *http.Client
	// ShowURL is called with the authorize URL before waiting (print it).
	ShowURL func(authorizeURL string)
	// OpenBrowser, when non-nil, is called with the authorize URL.
	OpenBrowser func(authorizeURL string) error
	Timeout     time.Duration // default 5 minutes
	// Listening, when non-nil, receives the redirect URL once the callback
	// server is accepting connections (tests).
	Listening func(redirectURL string)
}

// Login runs the authorization-code + PKCE (S256) flow with a loopback
// redirect and returns the token.
func Login(ctx context.Context, o LoginOptions) (*OAuth2Token, error) {
	cfg := o.Config
	if cfg.ClientID == "" {
		return nil, xerr.Usagef("an OAuth 2.0 client ID is required: pass --client-id (from developer.x.com > your app > Keys and tokens > OAuth 2.0 Client ID)")
	}
	if cfg.AuthURL == "" {
		cfg.AuthURL = DefaultAuthorizeURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = DefaultTokenURL
	}
	host := o.Host
	if host == "" {
		host = "127.0.0.1"
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(o.Port)))
	if err != nil {
		return nil, &xerr.Error{Kind: xerr.KindError, Message: fmt.Sprintf("cannot listen on %s:%d for the OAuth callback (%s); free the port or pass --port N (and register http://127.0.0.1:N/callback in the app's settings)", host, o.Port, safeErr(err)), Err: err}
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	cfg.RedirectURL = "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/callback"

	state, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	verifier := oauth2.GenerateVerifier()
	oc := cfg.oauth2()
	authURL := oc.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "state mismatch; this callback was not started by this xcli login", http.StatusBadRequest)
			return
		}
		if e := q.Get("error"); e != "" {
			msg := "authorization was not granted: " + e
			if d := q.Get("error_description"); d != "" {
				msg += ": " + d
			}
			writePage(w, http.StatusOK, "Authorization failed", msg)
			select {
			case done <- result{err: xerr.Authf("%s", msg)}:
			default:
			}
			return
		}
		code := q.Get("code")
		if code == "" {
			http.Error(w, "missing code", http.StatusBadRequest)
			return
		}
		writePage(w, http.StatusOK, "xcli is authorized", "You can close this tab and return to the terminal.")
		select {
		case done <- result{code: code}:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if o.Listening != nil {
		o.Listening(cfg.RedirectURL)
	}
	if o.ShowURL != nil {
		o.ShowURL(authURL)
	}
	if o.OpenBrowser != nil {
		_ = o.OpenBrowser(authURL) // the URL was shown; a failed open is not fatal
	}

	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var res result
	select {
	case res = <-done:
	case <-wctx.Done():
		if errors.Is(wctx.Err(), context.DeadlineExceeded) {
			return nil, xerr.Authf("timed out after %s waiting for the browser authorization", timeout)
		}
		return nil, xerr.Authf("login canceled")
	}
	if res.err != nil {
		return nil, res.err
	}
	t, err := oc.Exchange(withHTTPClient(ctx, o.HTTPClient), res.code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, tokenError("exchanging the authorization code", err)
	}
	// Scope is what the token response says was granted; empty when X did
	// not say (the caller decides what to record).
	return fromOAuth2(t, nil), nil
}

func writePage(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html><html><head><title>%s</title></head><body><h1>%s</h1><p>%s</p></body></html>",
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(body))
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
