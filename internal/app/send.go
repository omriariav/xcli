package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// ErrDryRun is returned by Send (and so by Call, Paginate and Stream) when
// --dry-run printed the request instead of sending it. Commands return it
// unchanged; cmd turns it into exit code 0.
var ErrDryRun = errors.New("dry run: request printed, not sent")

// Send is the only way a request reaches the API. It
//
//   - fills the request's schemes and scopes from op (op may be nil),
//   - applies --auth and --wait,
//   - with --dry-run prints the preview to Out and returns ErrDryRun
//     without any network I/O,
//   - refuses any method but GET without --yes: the preview goes into a
//     confirmation error (exit 3) and nothing is sent.
func (a *App) Send(ctx context.Context, op *spec.Operation, req *xapi.Request) (*xapi.Response, error) {
	if err := a.gate(op, req); err != nil {
		return nil, err
	}
	c, err := a.Client()
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, req)
}

// Stream is Send for streaming operations: the same gate, then
// Requester.Stream.
func (a *App) Stream(ctx context.Context, op *spec.Operation, req *xapi.Request, onLine func([]byte) error) error {
	if err := a.gate(op, req); err != nil {
		return err
	}
	c, err := a.Client()
	if err != nil {
		return err
	}
	return c.Stream(ctx, req, onLine)
}

// gate is the single implementation of the mutation guard and --dry-run.
func (a *App) gate(op *spec.Operation, req *xapi.Request) error {
	if req == nil {
		return xerr.Usagef("no request")
	}
	if a.dryRun() {
		p := a.PreviewFor(op, req)
		p.DryRun = true
		if err := printer.JSON(a.out(), p); err != nil {
			return err
		}
		return ErrDryRun
	}
	a.prepare(op, req)
	if req.Method != http.MethodGet && !a.Opts.Yes {
		p := a.Preview(op, req)
		return xerr.Confirmationf("%s %s changes data on X and was not sent: re-run with --yes to send it, or --dry-run to only preview it", req.Method, req.Path).
			With("request", p)
	}
	return nil
}

// Blocked reports whether a request with this method would be stopped by
// the guard or the dry run, so callers can skip work (such as resolving
// "me") that only matters for a request that will really be sent.
func (a *App) Blocked(method string) bool {
	return a.dryRun() || (strings.ToUpper(method) != http.MethodGet && !a.Opts.Yes)
}

func (a *App) prepare(op *spec.Operation, req *xapi.Request) {
	req.Method = strings.ToUpper(req.Method)
	if req.Method == "" {
		req.Method = http.MethodGet
	}
	if op != nil {
		if req.Operation == "" {
			req.Operation = op.ID
		}
		if req.Schemes == nil {
			req.Schemes = op.Schemes
		}
		if req.Scopes == nil {
			req.Scopes = op.Scopes
		}
	}
	if req.Auth == "" || req.Auth == xapi.Auto {
		req.Auth = a.Opts.Auth
		if req.Auth == "" {
			req.Auth = xapi.Auto
		}
		// An operation the spec lists without security needs no credentials.
		if req.Auth == xapi.Auto && len(req.Schemes) == 1 && req.Schemes[0] == xapi.None {
			req.Auth = xapi.None
		}
	}
	if a.Opts.Wait {
		req.WaitOnRateLimit = true
	}
}

// PreviewFor is the preview Send would show for req without sending it:
// it applies the same defaults as Send (operation id, schemes, scopes,
// --auth, --wait) to req and resolves the scheme the same way, so auth
// hints name the operation (`xcli auth login --for <operationId>`).
// Commands that preview several requests at once (a thread, an upload)
// use it instead of copying Send's defaulting.
func (a *App) PreviewFor(op *spec.Operation, req *xapi.Request) Preview {
	a.prepare(op, req)
	return a.Preview(op, req)
}

// Preview is what --dry-run prints and what a confirmation error carries.
// It never holds credentials.
type Preview struct {
	DryRun      bool              `json:"dry_run,omitempty"`
	Operation   string            `json:"operation,omitempty"`
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Path        string            `json:"path"`
	Query       map[string]any    `json:"query,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Body        any               `json:"body,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Auth        xapi.Scheme       `json:"auth"`
	AuthError   string            `json:"auth_error,omitempty"`
	Schemes     []xapi.Scheme     `json:"accepted_schemes,omitempty"`
	Scopes      []string          `json:"scopes,omitempty"`
	Warnings    []string          `json:"warnings,omitempty"`
	// CostHint is set only for a create-post request whose text contains
	// a link (costhint.go).
	CostHint *CostHint `json:"cost_hint,omitempty"`
}

// Preview describes req without sending it. The auth scheme is resolved
// from the local credential store only (Requester.ResolveScheme makes no
// network calls); if it cannot be resolved the reason is shown instead.
func (a *App) Preview(op *spec.Operation, req *xapi.Request) Preview {
	p := Preview{
		Method:   req.Method,
		Path:     req.Path,
		Schemes:  req.Schemes,
		Scopes:   req.Scopes,
		Warnings: a.Warnings(),
	}
	if op != nil {
		p.Operation = op.ID
	}
	full := req.Path
	if !strings.Contains(full, "://") {
		if !strings.HasPrefix(full, "/") {
			full = "/" + full
		}
		full = a.previewBase() + full
	}
	if len(req.Query) > 0 {
		// The client puts the query on the wire RFC 3986-encoded and sorted
		// by key; auth.EncodeQuery is that exact encoding.
		full += "?" + auth.EncodeQuery(redactValues(req.Query))
		p.Query = flatten(redactValues(req.Query))
	}
	p.URL = full
	switch {
	case req.JSONBody != nil:
		p.ContentType = "application/json"
		p.Body = req.JSONBody
		p.CostHint = costHint(p.Operation, req)
	case req.Form != nil:
		p.ContentType = "application/x-www-form-urlencoded"
		p.Body = flatten(redactValues(req.Form))
	case len(req.Multipart) > 0:
		p.ContentType = "multipart/form-data"
		parts := make([]map[string]any, 0, len(req.Multipart))
		for _, part := range req.Multipart {
			m := map[string]any{"name": part.Name}
			if part.Filename != "" {
				m["filename"] = part.Filename
				m["bytes"] = len(part.Data)
				if part.ContentType != "" {
					m["content_type"] = part.ContentType
				}
			} else if sensitiveKey(part.Name) {
				m["value"] = "***"
			} else {
				m["value"] = string(part.Data)
			}
			parts = append(parts, m)
		}
		p.Body = parts
	case req.RawBody != nil:
		p.ContentType = req.ContentType
		p.Body = map[string]any{"bytes": len(req.RawBody)}
	}
	if len(req.Headers) > 0 {
		p.Headers = map[string]string{}
		for k, v := range req.Headers {
			if strings.EqualFold(k, "content-type") || strings.EqualFold(k, "accept") {
				p.Headers[k] = v
			} else {
				p.Headers[k] = "***"
			}
		}
	}
	p.Auth = req.Auth
	if req.Auth == xapi.None {
		return p
	}
	c, err := a.Client()
	if err == nil {
		var s xapi.Scheme
		s, err = resolveScheme(c, req.Operation, req.Schemes, req.Scopes, req.Auth)
		if err == nil {
			p.Auth = s
		}
	}
	if err != nil {
		p.Auth = "unresolved"
		p.AuthError = err.Error()
	}
	return p
}

var sensitiveNames = []string{"secret", "password", "access_token", "refresh_token", "oauth_token", "api_key", "bearer"}

func sensitiveKey(k string) bool {
	k = strings.ToLower(k)
	for _, s := range sensitiveNames {
		if strings.Contains(k, s) {
			return true
		}
	}
	return false
}

func redactValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		if sensitiveKey(k) {
			out[k] = []string{"***"}
			continue
		}
		out[k] = append([]string(nil), vs...)
	}
	return out
}

func flatten(v url.Values) map[string]any {
	out := make(map[string]any, len(v))
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(v[k]) == 1 {
			out[k] = v[k][0]
		} else {
			out[k] = v[k]
		}
	}
	return out
}

// previewBase is the API base URL shown in previews: the real client's
// normalised base when it exposes one (it reads XCLI_BASE_URL itself),
// else App.BaseURL / $XCLI_BASE_URL / DefaultBaseURL. Building the client
// reads no network.
func (a *App) previewBase() string {
	if a.BaseURL == "" {
		if c, err := a.Client(); err == nil {
			if b, ok := c.(interface{ BaseURL() string }); ok && b.BaseURL() != "" {
				return strings.TrimRight(b.BaseURL(), "/")
			}
		}
	}
	return a.baseURL()
}

// resolveScheme names the operation in auth-selection errors when the
// requester supports it (xapi.OperationResolver), so the fix reads
// `xcli auth login --for <operationId>`; else it is plain ResolveScheme.
func resolveScheme(c xapi.Requester, operation string, schemes []xapi.Scheme, scopes []string, auth xapi.Scheme) (xapi.Scheme, error) {
	if r, ok := c.(xapi.OperationResolver); ok && operation != "" {
		return r.ResolveSchemeFor(operation, schemes, scopes, auth)
	}
	return c.ResolveScheme(schemes, scopes, auth)
}
