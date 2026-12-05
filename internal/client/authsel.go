package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

var schemeLabel = map[xapi.Scheme]string{
	xapi.OAuth1: "oauth1 (OAuth 1.0a user context)",
	xapi.OAuth2: "oauth2 (OAuth 2.0 user context)",
	xapi.Bearer: "bearer (app-only bearer token)",
}

// Available reports which schemes have credentials. It never touches the
// network. bearer counts as available when a token is stored or can be
// derived from api_key + api_secret. A scheme whose credentials could not
// be read is reported false here; ResolveScheme surfaces that error.
func (c *Client) Available() map[xapi.Scheme]bool {
	avail, _ := c.availability()
	return avail
}

// availability is Available plus, per scheme, the error that kept it from
// being determined (a failed read is "unknown", never "absent").
func (c *Client) availability() (map[xapi.Scheme]bool, map[xapi.Scheme]error) {
	out := map[xapi.Scheme]bool{xapi.OAuth1: false, xapi.OAuth2: false, xapi.Bearer: false}
	unknown := map[xapi.Scheme]error{}
	if c.store == nil {
		return out, unknown
	}
	if creds, err := auth.LoadOAuth1(c.store); err != nil {
		unknown[xapi.OAuth1] = err
	} else if creds.Complete() {
		out[xapi.OAuth1] = true
	}
	if tok, err := c.oauth2Token(); err != nil {
		unknown[xapi.OAuth2] = err
	} else if tok != nil {
		out[xapi.OAuth2] = true
	}
	c.mu.Lock()
	derived := c.bearer != ""
	c.mu.Unlock()
	if derived {
		out[xapi.Bearer] = true
	} else if b, err := c.store.Get(auth.KeyBearerToken); err != nil {
		unknown[xapi.Bearer] = err
	} else if b != "" {
		out[xapi.Bearer] = true
	} else {
		k, kerr := c.store.Get(auth.KeyAPIKey)
		s, serr := c.store.Get(auth.KeyAPISecret)
		switch {
		case kerr != nil:
			unknown[xapi.Bearer] = kerr
		case serr != nil:
			unknown[xapi.Bearer] = serr
		default:
			out[xapi.Bearer] = k != "" && s != ""
		}
	}
	return out, unknown
}

func contains(list []xapi.Scheme, s xapi.Scheme) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func names(list []xapi.Scheme) string {
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, s := range list {
		if l, ok := schemeLabel[s]; ok {
			parts[i] = l
		} else {
			parts[i] = string(s)
		}
	}
	return strings.Join(parts, ", ")
}

func plain(list []xapi.Scheme) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, string(s))
	}
	return out
}

// ResolveScheme picks the scheme for a request: a forced scheme (if it is
// configured), else the first of oauth1, oauth2, bearer that the operation
// accepts and the store can serve (oauth2 also needs the scopes).
func (c *Client) ResolveScheme(schemes []xapi.Scheme, scopes []string, forced xapi.Scheme) (xapi.Scheme, error) {
	return c.ResolveSchemeFor("", schemes, scopes, forced)
}

// ResolveSchemeFor is ResolveScheme for a named operation (operationId):
// the fix in its errors becomes `xcli auth login --for <operation>`.
func (c *Client) ResolveSchemeFor(operation string, schemes []xapi.Scheme, scopes []string, forced xapi.Scheme) (xapi.Scheme, error) {
	accepted := schemes
	if len(accepted) == 0 {
		accepted = xapi.AllSchemes
	}
	avail, unknown := c.availability()
	switch forced {
	case "", xapi.Auto:
	case xapi.None:
		return xapi.None, nil
	case xapi.OAuth1, xapi.OAuth2, xapi.Bearer:
		if !avail[forced] {
			if err := unknown[forced]; err != nil {
				return "", err // credentials could not be read: unknown, not absent
			}
			fix := c.fixCommand(forced, scopes, operation)
			return "", xerr.Authf("--auth %s was requested but %s is not configured; run `%s`", forced, schemeLabel[forced], fix).
				With("requested_scheme", string(forced)).
				With("configured_schemes", plain(configured(avail))).
				With("fix", fix)
		}
		// A forced scheme is the user's explicit choice: it is used even if
		// the spec does not list it for the operation (the spec is sometimes
		// wrong), and the server has the final say on scopes.
		return forced, nil
	default:
		return "", xerr.Usagef("unknown auth scheme %q; use auto, oauth1, oauth2, bearer or none", forced)
	}

	var missing []string
	for _, s := range xapi.AllSchemes {
		if !contains(accepted, s) {
			continue
		}
		if err := unknown[s]; err != nil {
			// Never fall through to a lower-priority scheme (a different
			// identity) or report "none configured" when a read failed.
			return "", err
		}
		if !avail[s] {
			continue
		}
		if s == xapi.OAuth2 && len(scopes) > 0 {
			tok, _ := c.oauth2Token()
			if tok != nil {
				if m := tok.MissingScopes(scopes); len(m) > 0 {
					missing = m
					continue
				}
			}
		}
		return s, nil
	}
	if contains(accepted, xapi.None) {
		return xapi.None, nil
	}
	return "", c.selectionError(operation, accepted, scopes, avail, missing)
}

func configured(avail map[xapi.Scheme]bool) []xapi.Scheme {
	var out []xapi.Scheme
	for _, s := range xapi.AllSchemes {
		if avail[s] {
			out = append(out, s)
		}
	}
	return out
}

func (c *Client) selectionError(operation string, accepted []xapi.Scheme, scopes []string, avail map[xapi.Scheme]bool, missing []string) error {
	var acc []xapi.Scheme
	for _, s := range xapi.AllSchemes {
		if contains(accepted, s) {
			acc = append(acc, s)
		}
	}
	conf := configured(avail)
	var b strings.Builder
	var fix string
	if len(missing) > 0 {
		fix = c.addScopesCommand(missing)
		fmt.Fprintf(&b, "the stored OAuth 2.0 token lacks the scope(s) %s that this operation needs; run `%s` to add them to the existing grant", strings.Join(missing, ", "), fix)
		if other := c.otherFixes(acc, xapi.OAuth2, scopes, operation); other != "" {
			b.WriteString("; " + other)
		}
	} else {
		fmt.Fprintf(&b, "no configured credentials fit this operation: it accepts %s; configured: %s", names(acc), names(conf))
		if len(acc) > 0 {
			fix = c.fixCommand(acc[0], scopes, operation)
			fmt.Fprintf(&b, ". Fix: run `%s`", fix)
			if other := c.otherFixes(acc, acc[0], scopes, operation); other != "" {
				b.WriteString("; " + other)
			}
		}
	}
	e := xerr.Authf("%s", b.String()).
		With("accepted_schemes", plain(acc)).
		With("configured_schemes", plain(conf))
	if fix != "" {
		e.With("fix", fix)
	}
	if len(missing) > 0 {
		e.With("missing_scopes", missing)
	}
	return e
}

func (c *Client) otherFixes(acc []xapi.Scheme, skip xapi.Scheme, scopes []string, operation string) string {
	var alts []string
	for _, s := range acc {
		if s == skip {
			continue
		}
		alts = append(alts, fmt.Sprintf("`%s` (%s)", c.fixCommand(s, scopes, operation), s))
	}
	if len(alts) == 0 {
		return ""
	}
	return "alternatively " + strings.Join(alts, " or ")
}

// fixCommand is the exact command that configures scheme s.
func (c *Client) fixCommand(s xapi.Scheme, scopes []string, operation string) string {
	switch s {
	case xapi.OAuth1:
		return "xcli auth setup"
	case xapi.OAuth2:
		return c.loginCommand(operation, scopes)
	case xapi.Bearer:
		k, _ := c.storeGet(auth.KeyAPIKey)
		sec, _ := c.storeGet(auth.KeyAPISecret)
		if k != "" && sec != "" {
			return "xcli auth bearer"
		}
		return "xcli auth bearer --token-stdin"
	}
	return "xcli auth status"
}

func (c *Client) storeGet(key string) (string, error) {
	if c.store == nil {
		return "", nil
	}
	return c.store.Get(key)
}

// clientIDHint is appended to login commands when no client ID is stored.
func (c *Client) clientIDHint() string {
	if id, _ := c.storeGet(auth.KeyOAuth2ClientID); id == "" {
		return " --client-id <CLIENT_ID>"
	}
	return ""
}

// loginCommand is the least-privilege first login for an operation:
// `xcli auth login --for <operationId>`, or --scopes with the operation's
// scopes when the operation is not named.
func (c *Client) loginCommand(operation string, scopes []string) string {
	cmd := "xcli auth login"
	switch {
	case operation != "":
		cmd += " --for " + operation
	case len(scopes) > 0:
		cmd += " --scopes " + strings.Join(scopes, ",")
	}
	return cmd + c.clientIDHint()
}

// addScopesCommand extends the existing grant with the missing scopes.
func (c *Client) addScopesCommand(missing []string) string {
	return "xcli auth login --add --scopes " + strings.Join(missing, ",") + c.clientIDHint()
}

// oauth2Token returns the stored OAuth 2.0 token (cached), or nil.
func (c *Client) oauth2Token() (*auth.OAuth2Token, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.o2Loaded {
		return c.o2, nil
	}
	if c.store == nil {
		return nil, nil
	}
	tok, err := auth.LoadOAuth2Token(c.store)
	if err != nil {
		return nil, err
	}
	c.o2, c.o2Loaded = tok, true
	return tok, nil
}

func (c *Client) canRefresh() bool {
	tok, _ := c.oauth2Token()
	return tok != nil && tok.RefreshToken != ""
}

func (c *Client) tokenURL() string {
	if c.oauth2TokenURL != "" {
		return c.oauth2TokenURL
	}
	return c.base.Scheme + "://" + c.base.Host + c.base.Path + auth.TokenPath
}

// refreshOAuth2 refreshes and persists the OAuth 2.0 token.
func (c *Client) refreshOAuth2(ctx context.Context) error {
	tok, err := c.oauth2Token()
	if err != nil {
		return err
	}
	id, err := c.storeGet(auth.KeyOAuth2ClientID)
	if err != nil {
		return err
	}
	secret, err := c.storeGet(auth.KeyOAuth2ClientSecret)
	if err != nil {
		return err
	}
	c.tracef("refreshing the OAuth 2.0 token")
	nt, err := auth.Refresh(ctx, c.hc, auth.OAuth2Config{ClientID: id, ClientSecret: secret, TokenURL: c.tokenURL()}, tok)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.o2, c.o2Loaded = nt, true
	c.mu.Unlock()
	if err := auth.SaveOAuth2Token(c.store, nt); err != nil {
		// X rotates refresh tokens: the old one is now spent. Keep going
		// with the new token in memory, but say so.
		c.notef("warning: could not save the refreshed OAuth 2.0 token (%s); the next run will need `xcli auth login`", err)
	}
	return nil
}

// authorize sets the Authorization header for p.scheme.
func (c *Client) authorize(ctx context.Context, hr *http.Request, p *prepared) error {
	switch p.scheme {
	case xapi.None, "":
		return nil
	case xapi.OAuth1:
		creds, err := auth.LoadOAuth1(c.store)
		if err != nil {
			return err
		}
		if !creds.Complete() {
			return xerr.Authf("OAuth 1.0a credentials are incomplete; run `xcli auth setup`")
		}
		s := &auth.OAuth1Signer{Creds: creds, Nonce: c.nonce, Now: c.now}
		var form url.Values
		if p.body != nil {
			form = p.body.form
		}
		h, err := s.Authorization(p.method, p.u.String(), form)
		if err != nil {
			return xerr.Usagef("%s", err)
		}
		hr.Header.Set("Authorization", h)
	case xapi.OAuth2:
		tok, err := c.oauth2Token()
		if err != nil {
			return err
		}
		if tok == nil {
			return xerr.Authf("no OAuth 2.0 token stored; run `%s`", c.loginCommand(p.req.Operation, p.req.Scopes))
		}
		if tok.AccessToken == "" || tok.Expired(c.now()) {
			if err := c.refreshOAuth2(ctx); err != nil {
				return err
			}
			tok, _ = c.oauth2Token()
		}
		hr.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	case xapi.Bearer:
		tok, err := c.bearerToken(ctx)
		if err != nil {
			return err
		}
		hr.Header.Set("Authorization", "Bearer "+tok)
	default:
		return xerr.Usagef("unknown auth scheme %q", p.scheme)
	}
	return nil
}

// bearerToken returns the stored app-only token, deriving (and caching)
// one from api_key/api_secret when none is stored.
func (c *Client) bearerToken(ctx context.Context) (string, error) {
	if t, err := c.storeGet(auth.KeyBearerToken); err != nil {
		return "", err
	} else if t != "" {
		return t, nil
	}
	c.mu.Lock()
	cached := c.bearer
	c.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	tok, err := c.DeriveBearer(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.bearer = tok
	c.mu.Unlock()
	if err := c.store.Set(auth.KeyBearerToken, tok); err != nil {
		c.tracef("derived bearer token kept in memory only (%s)", err)
	}
	return tok, nil
}

// DeriveBearer requests an app-only bearer token with POST /oauth2/token
// (client_credentials, HTTP Basic api_key:api_secret). It does not store it.
func (c *Client) DeriveBearer(ctx context.Context) (string, error) {
	k, err := c.storeGet(auth.KeyAPIKey)
	if err != nil {
		return "", err
	}
	s, err := c.storeGet(auth.KeyAPISecret)
	if err != nil {
		return "", err
	}
	if k == "" || s == "" {
		return "", xerr.Authf("no bearer token stored and no API key/secret to derive one; run `xcli auth bearer --token-stdin`, or `xcli auth setup` then `xcli auth bearer`")
	}
	form, basic := auth.BearerTokenForm(k, s)
	resp, err := c.Do(ctx, &xapi.Request{
		Method:  http.MethodPost,
		Path:    auth.BearerTokenPath,
		Form:    form,
		Headers: map[string]string{"Authorization": basic},
		Auth:    xapi.None,
	})
	if err != nil {
		if e, ok := xerr.As(err); ok && e.Kind == xerr.KindAPI {
			e.Kind = xerr.KindAuth
			e.Message = "deriving an app-only bearer token failed: " + e.Message
		}
		return "", err
	}
	return auth.ParseBearerResponse(resp.Body)
}
