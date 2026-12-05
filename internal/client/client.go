// Package client is xcli's HTTP transport for the X API. It implements
// xapi.Requester: URL building, auth selection and signing, retries,
// rate-limit handling, error decoding and streaming.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// DefaultBaseURL is the X API origin.
const DefaultBaseURL = "https://api.x.com"

// DefaultTimeout bounds normal (non-streaming) requests.
const DefaultTimeout = 30 * time.Second

// MaxRateLimitWait caps the --wait sleep.
const MaxRateLimitWait = 15 * time.Minute

const (
	maxRetries       = 2
	maxStreamBackoff = 60 * time.Second
	maxErrorBody     = 1 << 20
)

// Client implements xapi.Requester.
type Client struct {
	store   auth.Store
	base    *url.URL
	initErr error

	hc       *http.Client
	streamHC *http.Client
	version  string
	sleep    func(ctx context.Context, d time.Duration) error
	now      func() time.Time
	nonce    func() string
	errOut   io.Writer
	verbose  bool

	// overrides (tests); "" = derived from the base URL
	oauth2TokenURL string
	bearerTokenURL string

	mu       sync.Mutex
	bearer   string // derived app-only token, cached for the process
	o2       *auth.OAuth2Token
	o2Loaded bool
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL overrides XCLI_BASE_URL and the default base URL.
func WithBaseURL(u string) Option { return func(c *Client) { c.setBase(u) } }

// WithHTTPClient replaces the transport used for normal requests (and, with
// its Timeout cleared, for streams).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.hc = cloneClient(hc, DefaultTimeout)
		c.streamHC = cloneClient(hc, 0)
	}
}

// WithVersion sets the version in the User-Agent (xcli/<version>).
func WithVersion(v string) Option { return func(c *Client) { c.version = v } }

// WithSleep injects the sleep used for backoff and rate-limit waits.
func WithSleep(f func(ctx context.Context, d time.Duration) error) Option {
	return func(c *Client) { c.sleep = f }
}

// WithClock injects the clock (rate-limit math, token expiry, OAuth 1.0a
// timestamps).
func WithClock(f func() time.Time) Option { return func(c *Client) { c.now = f } }

// WithNonce injects the OAuth 1.0a nonce generator.
func WithNonce(f func() string) Option { return func(c *Client) { c.nonce = f } }

// WithErrOut sets where notes (rate-limit waits, verbose traces) go.
func WithErrOut(w io.Writer) Option { return func(c *Client) { c.errOut = w } }

// WithVerbose traces each request (method, URL, scheme, status; never
// credentials) to the ErrOut writer.
func WithVerbose(v bool) Option { return func(c *Client) { c.verbose = v } }

// WithOAuth2TokenURL overrides the refresh endpoint (default base + /2/oauth2/token).
func WithOAuth2TokenURL(u string) Option { return func(c *Client) { c.oauth2TokenURL = u } }

// WithBearerTokenURL overrides the app-only token endpoint (default base + /oauth2/token).
func WithBearerTokenURL(u string) Option { return func(c *Client) { c.bearerTokenURL = u } }

// New returns a Client reading credentials from store. A bad base URL is
// reported by the first call.
func New(store auth.Store, opts ...Option) *Client {
	c := &Client{
		store:   store,
		version: "dev",
		sleep:   sleepCtx,
		now:     time.Now,
		errOut:  os.Stderr,
	}
	c.hc = cloneClient(nil, DefaultTimeout)
	c.streamHC = cloneClient(nil, 0)
	if env := os.Getenv("XCLI_BASE_URL"); env != "" {
		c.setBase(env)
	} else {
		c.setBase(DefaultBaseURL)
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// String never prints credentials.
func (c *Client) String() string {
	if c.base == nil {
		return "client.Client{}"
	}
	return "client.Client{base=" + c.base.String() + "}"
}

// Format makes every verb redact (the client caches tokens).
func (c *Client) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(c.String())) }

// BaseURL returns the configured base URL.
func (c *Client) BaseURL() string {
	if c.base == nil {
		return ""
	}
	return c.base.String()
}

func cloneClient(hc *http.Client, timeout time.Duration) *http.Client {
	out := &http.Client{Timeout: timeout}
	if hc != nil {
		out.Transport = hc.Transport
		out.Jar = hc.Jar
	}
	out.CheckRedirect = checkRedirect
	return out
}

var errForeignRedirect = errors.New("redirect refused")

// checkRedirect follows only GET/HEAD redirects that stay on the same
// scheme+host; anything else returns the 3xx response itself, so
// credentials never reach another host and writes are never re-sent.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errForeignRedirect
	}
	orig := via[0]
	if orig.Method != http.MethodGet && orig.Method != http.MethodHead {
		return http.ErrUseLastResponse
	}
	if !strings.EqualFold(req.URL.Host, orig.URL.Host) || req.URL.Scheme != orig.URL.Scheme {
		return errForeignRedirect
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) setBase(raw string) {
	u, err := parseBase(raw)
	c.base, c.initErr = u, err
}

func parseBase(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, xerr.Usagef("invalid base URL %q (XCLI_BASE_URL): want https://host", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, xerr.Usagef("invalid base URL (XCLI_BASE_URL): no credentials, query or fragment allowed")
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, xerr.Usagef("refusing non-https base URL %q: plain http is allowed only for loopback hosts", raw)
	}
	return u, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// IsXHost reports whether host is x.com, twitter.com or a subdomain.
func IsXHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, d := range []string{"x.com", "twitter.com"} {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// buildURL resolves req.Path (+ Query) against the base URL, enforcing the
// host allow-list.
func (c *Client) buildURL(path string, query url.Values) (*url.URL, error) {
	if c.initErr != nil {
		return nil, c.initErr
	}
	var u *url.URL
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		p, err := url.Parse(path)
		if err != nil || p.Host == "" {
			return nil, xerr.Usagef("invalid URL %q", path)
		}
		if p.User != nil {
			return nil, xerr.Usagef("URLs with embedded credentials are not allowed")
		}
		sameAsBase := strings.EqualFold(p.Host, c.base.Host) && p.Scheme == c.base.Scheme
		switch {
		case sameAsBase:
		case IsXHost(p.Hostname()) && p.Scheme == "https":
		default:
			return nil, xerr.Usagef("refusing to send a request to %s://%s: absolute URLs must be https on x.com, twitter.com (or a subdomain) or the configured base URL %s", p.Scheme, p.Host, c.base.String())
		}
		p.Fragment = ""
		u = p
	} else {
		if path == "" {
			return nil, xerr.Usagef("request path is empty")
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		ref, err := url.Parse(path)
		if err != nil || ref.Host != "" || ref.Scheme != "" {
			return nil, xerr.Usagef("invalid request path %q", path)
		}
		u = &url.URL{Scheme: c.base.Scheme, Host: c.base.Host, Path: c.base.Path + ref.Path, RawQuery: ref.RawQuery}
		if ref.RawPath != "" {
			u.RawPath = c.base.EscapedPath() + ref.RawPath
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, xerr.Usagef("invalid query string in %q", path)
	}
	for k, vs := range query {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	u.RawQuery = auth.EncodeQuery(q)
	return u, nil
}

// encodedBody is a request body that can be re-sent.
type encodedBody struct {
	data        []byte
	contentType string
	form        url.Values // signed by OAuth 1.0a
}

func buildBody(req *xapi.Request) (*encodedBody, error) {
	kinds := 0
	if req.JSONBody != nil {
		kinds++
	}
	if req.Form != nil {
		kinds++
	}
	if req.Multipart != nil {
		kinds++
	}
	if req.RawBody != nil {
		kinds++
	}
	if kinds > 1 {
		return nil, xerr.Usagef("a request can carry only one body kind (JSON, form, multipart or raw)")
	}
	switch {
	case req.JSONBody != nil:
		var b []byte
		switch v := req.JSONBody.(type) {
		case json.RawMessage:
			b = v
		default:
			var err error
			b, err = json.Marshal(v)
			if err != nil {
				return nil, xerr.Usagef("encoding the JSON body failed: %s", err)
			}
		}
		return &encodedBody{data: b, contentType: "application/json"}, nil
	case req.Form != nil:
		return &encodedBody{data: []byte(auth.EncodeQuery(req.Form)), contentType: "application/x-www-form-urlencoded", form: req.Form}, nil
	case req.Multipart != nil:
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for _, p := range req.Multipart {
			h := textproto.MIMEHeader{}
			disp := fmt.Sprintf(`form-data; name="%s"`, escapeQuotes(p.Name))
			if p.Filename != "" {
				disp += fmt.Sprintf(`; filename="%s"`, escapeQuotes(p.Filename))
			}
			h.Set("Content-Disposition", disp)
			switch {
			case p.ContentType != "":
				h.Set("Content-Type", p.ContentType)
			case p.Filename != "":
				h.Set("Content-Type", "application/octet-stream")
			}
			pw, err := w.CreatePart(h)
			if err != nil {
				return nil, err
			}
			if _, err := pw.Write(p.Data); err != nil {
				return nil, err
			}
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		return &encodedBody{data: buf.Bytes(), contentType: w.FormDataContentType()}, nil
	case req.RawBody != nil:
		ct := req.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		return &encodedBody{data: req.RawBody, contentType: ct}, nil
	}
	return nil, nil
}

func escapeQuotes(s string) string {
	return strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "").Replace(s)
}

func idempotent(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// prepared is everything needed to (re)build an http.Request.
type prepared struct {
	method string
	u      *url.URL
	body   *encodedBody
	req    *xapi.Request
	scheme xapi.Scheme
}

func (c *Client) prepare(req *xapi.Request) (*prepared, error) {
	if req == nil {
		return nil, xerr.Usagef("nil request")
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	u, err := c.buildURL(req.Path, req.Query)
	if err != nil {
		return nil, err
	}
	body, err := buildBody(req)
	if err != nil {
		return nil, err
	}
	scheme, err := c.ResolveSchemeFor(req.Operation, req.Schemes, req.Scopes, req.Auth)
	if err != nil {
		if e, ok := xerr.As(err); ok {
			e.Method, e.Path = method, u.Path
		}
		return nil, err
	}
	return &prepared{method: method, u: u, body: body, req: req, scheme: scheme}, nil
}

func (c *Client) userAgent() string { return "xcli/" + c.version }

func (c *Client) newHTTPRequest(ctx context.Context, p *prepared) (*http.Request, error) {
	var rd io.Reader
	if p.body != nil {
		rd = bytes.NewReader(p.body.data)
	}
	hr, err := http.NewRequestWithContext(ctx, p.method, p.u.String(), rd)
	if err != nil {
		return nil, xerr.Usagef("building the request failed")
	}
	for k, v := range p.req.Headers {
		hr.Header.Set(k, v)
	}
	hr.Header.Set("User-Agent", c.userAgent())
	if p.body != nil {
		hr.Header.Set("Content-Type", p.body.contentType)
	}
	if err := c.authorize(ctx, hr, p); err != nil {
		return nil, err
	}
	return hr, nil
}

func (c *Client) tracef(format string, a ...any) {
	if c.verbose && c.errOut != nil {
		fmt.Fprintf(c.errOut, "xcli: "+format+"\n", a...)
	}
}

func (c *Client) notef(format string, a ...any) {
	if c.errOut != nil {
		fmt.Fprintf(c.errOut, "xcli: "+format+"\n", a...)
	}
}

// Do sends req and returns the response, or an *xerr.Error.
func (c *Client) Do(ctx context.Context, req *xapi.Request) (*xapi.Response, error) {
	p, err := c.prepare(req)
	if err != nil {
		return nil, err
	}
	retries, waited, refreshed := 0, false, false
	for {
		hr, err := c.newHTTPRequest(ctx, p)
		if err != nil {
			return nil, err
		}
		c.tracef("%s %s (auth: %s)", p.method, redactURL(p.u), p.scheme)
		resp, err := c.hc.Do(hr)
		if err != nil {
			if ctx.Err() != nil {
				return nil, xerr.Networkf(ctx.Err(), "%s %s canceled", p.method, p.u.Path)
			}
			if idempotent(p.method) && retries < maxRetries && !errors.Is(err, errForeignRedirect) {
				retries++
				d := time.Duration(1<<(retries-1)) * time.Second
				c.tracef("connection error, retry %d in %s", retries, d)
				if serr := c.sleep(ctx, d); serr != nil {
					return nil, xerr.Networkf(serr, "%s %s canceled", p.method, p.u.Path)
				}
				continue
			}
			return nil, c.transportError(p, err)
		}
		c.tracef("-> %d", resp.StatusCode)
		rl := parseRateLimit(resp.Header)

		switch {
		case resp.StatusCode == http.StatusUnauthorized && p.scheme == xapi.OAuth2 && !refreshed && c.canRefresh():
			drain(resp)
			refreshed = true
			if err := c.refreshOAuth2(ctx); err != nil {
				return nil, err
			}
			continue
		case resp.StatusCode == http.StatusTooManyRequests:
			body := readLimited(resp)
			rerr := c.rateLimitError(p, resp, body, rl)
			if req.WaitOnRateLimit && !waited {
				waited = true
				wait := c.rateLimitWait(rerr)
				c.notef("rate limited on %s %s; waiting %s until reset, then retrying once", p.method, p.u.Path, wait.Round(time.Second))
				if serr := c.sleep(ctx, wait); serr != nil {
					return nil, xerr.Networkf(serr, "%s %s canceled while waiting for the rate limit", p.method, p.u.Path)
				}
				continue
			}
			return nil, rerr
		case resp.StatusCode >= 500 && idempotent(p.method) && retries < maxRetries:
			drain(resp)
			retries++
			d := time.Duration(1<<(retries-1)) * time.Second
			c.tracef("server error %d, retry %d in %s", resp.StatusCode, retries, d)
			if serr := c.sleep(ctx, d); serr != nil {
				return nil, xerr.Networkf(serr, "%s %s canceled", p.method, p.u.Path)
			}
			continue
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			drain(resp)
			return nil, &xerr.Error{Kind: xerr.KindAPI, Status: resp.StatusCode, Method: p.method, Path: p.u.Path,
				Message: fmt.Sprintf("%s %s returned a redirect (HTTP %d) that xcli does not follow with credentials attached", p.method, p.u.Path, resp.StatusCode)}
		case resp.StatusCode >= 400:
			body := readLimited(resp)
			return nil, apiError(p, resp.StatusCode, resp.Header, body)
		}

		out := &xapi.Response{Status: resp.StatusCode, Header: resp.Header, Scheme: p.scheme, RateLimit: rl}
		defer resp.Body.Close()
		if req.Sink != nil {
			if _, err := io.Copy(req.Sink, resp.Body); err != nil {
				return nil, xerr.Networkf(err, "reading the response of %s %s", p.method, p.u.Path)
			}
			return out, nil
		}
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, xerr.Networkf(err, "reading the response of %s %s", p.method, p.u.Path)
		}
		out.Body = b
		return out, nil
	}
}

func (c *Client) transportError(p *prepared, err error) error {
	if errors.Is(err, errForeignRedirect) {
		return xerr.Usagef("%s %s redirected to another host (or too many times); xcli does not follow it with credentials attached", p.method, p.u.Path)
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // drop the URL from the text; we print our own
	}
	if e, ok := xerr.As(err); ok {
		return e
	}
	return xerr.Networkf(err, "%s %s%s failed", p.method, p.u.Host, p.u.Path)
}

func redactURL(u *url.URL) string {
	return u.String() // OAuth credentials never travel in the URL
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
	resp.Body.Close()
}

func readLimited(resp *http.Response) []byte {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	return b
}

func parseRateLimit(h http.Header) *xapi.RateLimit {
	l, lerr := strconv.Atoi(h.Get("x-rate-limit-limit"))
	r, rerr := strconv.Atoi(h.Get("x-rate-limit-remaining"))
	reset, serr := strconv.ParseInt(h.Get("x-rate-limit-reset"), 10, 64)
	if lerr != nil && rerr != nil && serr != nil {
		return nil
	}
	return &xapi.RateLimit{Limit: l, Remaining: r, Reset: reset}
}

func (c *Client) rateLimitError(p *prepared, resp *http.Response, body []byte, rl *xapi.RateLimit) *xerr.Error {
	e := apiError(p, resp.StatusCode, resp.Header, body)
	e.Kind = xerr.KindRateLimit
	now := c.now()
	if rl != nil && rl.Reset > 0 {
		e.ResetAt = rl.Reset
		if d := rl.Reset - now.Unix(); d > 0 {
			e.RetryAfter = int(d)
		}
	}
	if ra := strings.TrimSpace(resp.Header.Get("retry-after")); ra != "" {
		if n, err := strconv.Atoi(ra); err == nil && n >= 0 {
			e.RetryAfter = n
		} else if t, err := http.ParseTime(ra); err == nil {
			if d := int(t.Sub(now).Seconds()); d > 0 {
				e.RetryAfter = d
			}
		}
		if e.ResetAt == 0 && e.RetryAfter > 0 {
			e.ResetAt = now.Unix() + int64(e.RetryAfter)
		}
	}
	msg := fmt.Sprintf("rate limited (HTTP 429) on %s %s", p.method, p.u.Path)
	if e.ResetAt > 0 {
		msg += fmt.Sprintf("; resets at %s", time.Unix(e.ResetAt, 0).UTC().Format(time.RFC3339))
		if e.RetryAfter > 0 {
			msg += fmt.Sprintf(" (in %ds)", e.RetryAfter)
		}
	}
	msg += "; retry later, or pass --wait to sleep until the reset and retry once"
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	e.Message = msg
	return e
}

func (c *Client) rateLimitWait(e *xerr.Error) time.Duration {
	var d time.Duration
	switch {
	case e.RetryAfter > 0:
		d = time.Duration(e.RetryAfter) * time.Second
	case e.ResetAt > 0:
		d = time.Unix(e.ResetAt, 0).Sub(c.now())
	}
	d += time.Second // reset is inclusive of its second
	if d > MaxRateLimitWait {
		d = MaxRateLimitWait
	}
	return d
}

// apiError decodes problem+json and {"errors":[...]} bodies.
func apiError(p *prepared, status int, h http.Header, body []byte) *xerr.Error {
	e := &xerr.Error{Kind: xerr.KindAPI, Status: status, Method: p.method, Path: p.u.Path}
	var doc struct {
		Title  string            `json:"title"`
		Detail string            `json:"detail"`
		Type   string            `json:"type"`
		Errors []json.RawMessage `json:"errors"`
		// OAuth-style errors
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' && json.Unmarshal(trimmed, &doc) == nil {
		e.Title, e.Detail, e.Errors = doc.Title, doc.Detail, doc.Errors
		if e.Title == "" && doc.Error != "" {
			e.Title = doc.Error
		}
		if e.Detail == "" && doc.ErrorDescription != "" {
			e.Detail = doc.ErrorDescription
		}
		if doc.Type != "" {
			e.With("type", doc.Type)
		}
		if e.Detail == "" && len(doc.Errors) > 0 {
			var first struct {
				Message string `json:"message"`
				Detail  string `json:"detail"`
				Title   string `json:"title"`
			}
			if json.Unmarshal(doc.Errors[0], &first) == nil {
				switch {
				case first.Detail != "":
					e.Detail = first.Detail
				case first.Message != "":
					e.Detail = first.Message
				case first.Title != "" && e.Title == "":
					e.Title = first.Title
				}
			}
		}
	} else if len(trimmed) > 0 {
		s := string(trimmed)
		if len(s) > 500 {
			s = s[:500] + "..."
		}
		e.Detail = s
	}
	msg := fmt.Sprintf("X API error %d %s on %s %s", status, http.StatusText(status), p.method, p.u.Path)
	switch {
	case e.Title != "" && e.Detail != "":
		msg += ": " + e.Title + ": " + e.Detail
	case e.Detail != "":
		msg += ": " + e.Detail
	case e.Title != "":
		msg += ": " + e.Title
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		e.With("auth_scheme", string(p.scheme))
		if status == http.StatusUnauthorized {
			msg += fmt.Sprintf(" (auth scheme %s; check the credentials with `xcli auth status`)", p.scheme)
		}
	}
	e.Message = msg
	return e
}
