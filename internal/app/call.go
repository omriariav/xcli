package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// CallInput is the input of Call and Paginate.
type CallInput struct {
	PathParams map[string]string
	Query      url.Values
	JSONBody   any
	// QuietNextToken (Paginate only) suppresses the stderr note naming the
	// next page token when Paginate stops early. meta.next_token stays in
	// the payload either way; set it when the caller shows the token
	// itself (a curated markdown footer).
	QuietNextToken bool
	// ReportMore adds meta.more when results remain, including rows cut
	// from a minimum-size final page that has no next_token.
	ReportMore bool
}

// BuildPath fills op's path template. Every value is percent-encoded as one
// path segment; a missing value is a usage error.
func BuildPath(op *spec.Operation, values map[string]string) (string, error) {
	var b strings.Builder
	rest := op.Path
	for {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			b.WriteString(rest)
			break
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			b.WriteString(rest)
			break
		}
		name := rest[i+1 : i+j]
		v, ok := values[name]
		if !ok || v == "" {
			flag := name
			if p := op.Param(name); p != nil {
				flag = p.Flag
			}
			return "", xerr.Usagef("%s: missing required path parameter %s (--%s)", op.ID, name, flag)
		}
		b.WriteString(rest[:i])
		b.WriteString(url.PathEscape(v))
		rest = rest[i+j+1:]
	}
	return b.String(), nil
}

// Request builds the request for an operation. Path parameters whose
// schema is UserId accept "me" and "@handle". For a request that will really
// be sent they are resolved to numeric ids (App.UserID). For one that will
// not (a dry run, or a write the guard refuses) nothing is looked up: cached
// ids are used, anything else shows as a UserPlaceholder (left unescaped in
// the previewed path) with a warning.
func (a *App) Request(ctx context.Context, operationID string, in CallInput) (*spec.Operation, *xapi.Request, error) {
	reg, err := a.Registry()
	if err != nil {
		return nil, nil, err
	}
	op, err := reg.Get(operationID)
	if err != nil {
		return nil, nil, err
	}
	pp := make(map[string]string, len(in.PathParams))
	for k, v := range in.PathParams {
		pp[k] = v
	}
	blocked := a.Blocked(op.Method)
	for _, p := range op.Params {
		if p.In != "path" || p.SchemaRef != "UserId" {
			continue
		}
		if v, ok := pp[p.Name]; ok {
			id, err := a.UserIDFor(ctx, op.Method, v)
			if err != nil {
				return nil, nil, err
			}
			pp[p.Name] = id
		}
	}
	path, err := BuildPath(op, pp)
	if err != nil {
		return nil, nil, err
	}
	if blocked {
		for _, v := range pp {
			if IsUserPlaceholder(v) {
				path = strings.ReplaceAll(path, url.PathEscape(v), v)
			}
		}
	}
	req := &xapi.Request{Method: op.Method, Path: path, JSONBody: in.JSONBody}
	if len(in.Query) > 0 {
		req.Query = url.Values{}
		for k, vs := range in.Query {
			req.Query[k] = append([]string(nil), vs...)
		}
	}
	return op, req, nil
}

// Call sends one operation and returns its decoded JSON payload.
func (a *App) Call(ctx context.Context, operationID string, in CallInput) (map[string]any, error) {
	op, req, err := a.Request(ctx, operationID, in)
	if err != nil {
		return nil, err
	}
	resp, err := a.Send(ctx, op, req)
	if err != nil {
		return nil, err
	}
	return Decode(resp)
}

// Decode turns a response body into a JSON object. An empty body is an
// empty object; a payload that is not an object is wrapped as {"data": v}.
func Decode(resp *xapi.Response) (map[string]any, error) {
	if resp == nil || len(bytes.TrimSpace(resp.Body)) == 0 {
		return map[string]any{}, nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(resp.Body))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, &xerr.Error{Kind: xerr.KindAPI, Status: resp.Status, Message: "response is not JSON: " + err.Error(), Err: err}
	}
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return map[string]any{"data": v}, nil
}

// DefaultMaxPages bounds Paginate when maxPages <= 0.
const DefaultMaxPages = 10

// Paginate follows meta.next_token through an operation's pages and
// returns ONE merged payload: data concatenated, includes.* merged and
// de-duplicated (by id; media by media_key), errors concatenated, and meta
// = {result_count, pages, next_token?}. limit > 0 stops after that many
// items and sizes max_results within the parameter's bounds (unless the
// caller set max_results). maxPages <= 0 means DefaultMaxPages. When it
// stops while more results exist, meta.next_token is kept and one line on
// ErrOut names it (unless in.QuietNextToken).
func (a *App) Paginate(ctx context.Context, operationID string, in CallInput, limit, maxPages int) (map[string]any, error) {
	if maxPages <= 0 {
		maxPages = DefaultMaxPages
	}
	reg, err := a.Registry()
	if err != nil {
		return nil, err
	}
	op, err := reg.Get(operationID)
	if err != nil {
		return nil, err
	}
	if op.PageParam == "" {
		return a.Call(ctx, op.ID, in)
	}
	q := url.Values{}
	for k, vs := range in.Query {
		q[k] = append([]string(nil), vs...)
	}
	userSized := q.Get("max_results") != ""
	mr := op.Param("max_results")

	var data []any
	includes := map[string][]any{}
	var includeOrder []string
	var errs []any
	var first map[string]any
	pages := 0
	next := ""
	for pages < maxPages {
		if limit > 0 && mr != nil && !userSized {
			q.Set("max_results", strconv.Itoa(clampInt(limit-len(data), mr.Minimum, mr.Maximum)))
		}
		page, err := a.Call(ctx, op.ID, CallInput{PathParams: in.PathParams, Query: q, JSONBody: in.JSONBody})
		if err != nil {
			if pages > 0 {
				printer.Note(a.errOut(), "page %d failed; returning the %d pages fetched before it", pages+1, pages)
				next = q.Get(op.PageParam)
				break
			}
			return nil, err
		}
		pages++
		if first == nil {
			first = page
		}
		switch d := page["data"].(type) {
		case []any:
			data = append(data, d...)
		case nil:
		default:
			if pages == 1 {
				return page, nil // a single object: nothing to merge
			}
		}
		if inc, ok := page["includes"].(map[string]any); ok {
			for k, v := range inc {
				arr, ok := v.([]any)
				if !ok {
					continue
				}
				if _, seen := includes[k]; !seen {
					includeOrder = append(includeOrder, k)
				}
				includes[k] = mergeUnique(includes[k], arr, k)
			}
		}
		if e, ok := page["errors"].([]any); ok {
			errs = append(errs, e...)
		}
		next = ""
		if meta, ok := page["meta"].(map[string]any); ok {
			if t, ok := meta["next_token"].(string); ok {
				next = t
			}
		}
		if next == "" || (limit > 0 && len(data) >= limit) {
			break
		}
		q.Set(op.PageParam, next)
	}
	truncated := limit > 0 && len(data) > limit
	if truncated {
		data = data[:limit]
	}
	out := map[string]any{}
	for k, v := range first {
		if k != "data" && k != "includes" && k != "meta" && k != "errors" {
			out[k] = v
		}
	}
	if data == nil {
		data = []any{}
	}
	out["data"] = data
	if len(includes) > 0 {
		inc := map[string]any{}
		for _, k := range includeOrder {
			inc[k] = includes[k]
		}
		out["includes"] = inc
	}
	if len(errs) > 0 {
		out["errors"] = errs
	}
	meta := map[string]any{"result_count": len(data), "pages": pages}
	if in.ReportMore && (truncated || next != "") {
		meta["more"] = true
	}
	if next != "" {
		meta["next_token"] = next
		if !in.QuietNextToken {
			flag := spec.FlagName(op.PageParam)
			if p := op.Param(op.PageParam); p != nil {
				flag = p.Flag
			}
			printer.Note(a.errOut(), "more results available after %d page(s); continue with --%s %s", pages, flag, next)
		}
	}
	out["meta"] = meta
	return out, nil
}

func clampInt(n int, lo, hi *float64) int {
	if lo != nil && float64(n) < *lo {
		n = int(math.Ceil(*lo))
	}
	if hi != nil && float64(n) > *hi {
		n = int(math.Floor(*hi))
	}
	if n < 1 {
		n = 1
	}
	return n
}

// mergeUnique appends items not already present, keyed by media_key for
// media and id for everything else; items without a key are always kept.
func mergeUnique(have, add []any, kind string) []any {
	key := func(v any) string {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		if kind == "media" {
			if k, ok := m["media_key"]; ok {
				return fmt.Sprint(k)
			}
		}
		if k, ok := m["id"]; ok {
			return fmt.Sprint(k)
		}
		if k, ok := m["media_key"]; ok {
			return fmt.Sprint(k)
		}
		return ""
	}
	seen := map[string]bool{}
	for _, v := range have {
		if k := key(v); k != "" {
			seen[k] = true
		}
	}
	for _, v := range add {
		k := key(v)
		if k != "" {
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		have = append(have, v)
	}
	return have
}
