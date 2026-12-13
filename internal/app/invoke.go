package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// BodyInput holds the body flags: --body (JSON text, @file or - for stdin),
// --set dotted.path=value, --form name=value and --file name=@path.
type BodyInput struct {
	Body  string
	Sets  []string
	Forms []string
	Files []string
}

func (b BodyInput) empty() bool {
	return b.Body == "" && len(b.Sets) == 0 && len(b.Forms) == 0 && len(b.Files) == 0
}

// Invocation is one run of a generic operation command (`xcli call` and
// `xcli <group> <command>`).
type Invocation struct {
	Op *spec.Operation
	// Values maps a parameter's spec name to the raw values given through
	// its flag and -p. A -p name the operation does not declare is kept
	// under that name and sent as a query parameter (see Invoke).
	Values map[string][]string
	BodyInput
	All       bool
	MaxPages  int
	Limit     int
	MaxEvents int
	Duration  time.Duration
	Output    string
	// Strict turns spec mismatches (enum, bounds, undeclared -p names)
	// from warnings into usage errors.
	Strict bool
}

// ParseParamAssignments turns repeated -p name=value into values keyed by
// spec parameter name. A name may be the spec name or the flag name. A
// name the operation does not declare is kept as given; Invoke sends it as
// a query parameter with a warning (or rejects it with --strict).
func ParseParamAssignments(op *spec.Operation, assigns []string, into map[string][]string) error {
	for _, a := range assigns {
		k, v, ok := strings.Cut(a, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return xerr.Usagef("-p wants name=value, got %q", a)
		}
		k = strings.TrimSpace(k)
		if p := op.Param(k); p != nil {
			k = p.Name
		}
		into[k] = append(into[k], v)
	}
	return nil
}

// Invoke validates the input, builds the request, sends it through Send /
// Stream / Paginate and prints the result to Out.
func (a *App) Invoke(ctx context.Context, inv *Invocation) error {
	op := inv.Op
	// 1. Required parameters, before anything else.
	var missing []string
	for _, p := range op.Params {
		if p.Required && len(nonEmpty(inv.Values[p.Name])) == 0 {
			missing = append(missing, "--"+p.Flag)
		}
	}
	if len(missing) > 0 {
		return xerr.Usagef("%s: missing required %s", op.ID, plural(missing, "flag")+" "+strings.Join(missing, ", "))
	}
	// 2. Types, enums, bounds.
	pathParams := map[string]string{}
	query := url.Values{}
	for _, p := range op.Params {
		vals, ok := inv.Values[p.Name]
		if !ok {
			continue
		}
		v, warns, err := ValidateParam(op, &p, vals, inv.Strict)
		if err != nil {
			return err
		}
		for _, w := range warns {
			a.Warn("%s", w)
		}
		if p.In == "path" {
			pathParams[p.Name] = v
		} else {
			query.Set(p.Name, v)
		}
	}
	// Names the operation does not declare (from -p): the spec may lag the
	// API, or the caller uses a legacy name such as tweet.fields.
	for _, k := range SortedKeys(inv.Values) {
		if op.Param(k) != nil {
			continue
		}
		vals := nonEmpty(inv.Values[k])
		if inv.Strict {
			names := make([]string, 0, len(op.Params))
			for _, q := range op.Params {
				names = append(names, q.Name)
			}
			return xerr.Usagef("%s has no parameter %q (--strict; drop it to send it as a query parameter anyway)", op.ID, k).With("parameters", names)
		}
		if len(vals) == 0 {
			return xerr.Usagef("%s: -p %s needs a value", op.ID, k)
		}
		a.Warn("%s: parameter %q is not in the spec; sent anyway as a query parameter", op.ID, k)
		query.Set(k, strings.Join(vals, ","))
	}
	// 3. Body.
	if op.Body == nil && !inv.empty() {
		return xerr.Usagef("%s takes no request body", op.ID)
	}
	if op.Body != nil && op.Body.Required && inv.empty() {
		return xerr.Usagef("%s needs a request body: pass --body JSON, --body @file, --body - or --set key=value", op.ID).
			With("schema", op.Body.SchemaRef)
	}
	if inv.Limit < 0 || inv.MaxPages < 0 || inv.MaxEvents < 0 {
		return xerr.Usagef("--limit, --max-pages and --max-events must not be negative")
	}
	if op.Binary && inv.Output == "" && !a.dryRun() {
		return xerr.Usagef("%s returns binary data: pass --output FILE (or --output - for stdout)", op.ID)
	}

	in := CallInput{PathParams: pathParams, Query: query}
	_, req, err := a.Request(ctx, op.ID, in)
	if err != nil {
		return err
	}
	if err := a.ApplyBody(op, inv.BodyInput, req); err != nil {
		return err
	}

	switch {
	case op.Streaming:
		return a.runStream(ctx, op, req, inv)
	case op.Binary:
		return a.runBinary(ctx, op, req, inv.Output)
	case op.PageParam != "" && (inv.All || inv.Limit > 0):
		maxPages := inv.MaxPages
		if maxPages == 0 {
			maxPages = DefaultMaxPages
		}
		if !inv.All && inv.Limit == 0 {
			maxPages = 1
		}
		in.JSONBody = req.JSONBody
		payload, err := a.Paginate(ctx, op.ID, in, inv.Limit, maxPages)
		if err != nil {
			return err
		}
		return printer.JSON(a.out(), payload)
	}
	resp, err := a.Send(ctx, op, req)
	if err != nil {
		return err
	}
	return PrintResponse(a.out(), resp)
}

// PrintResponse prints an API payload as indented JSON, keeping key order.
// An empty body prints {"status": N}.
func PrintResponse(w io.Writer, resp *xapi.Response) error {
	if resp == nil || len(strings.TrimSpace(string(resp.Body))) == 0 {
		status := 0
		if resp != nil {
			status = resp.Status
		}
		return printer.JSON(w, map[string]any{"status": status})
	}
	return printer.RawJSON(w, resp.Body)
}

func (a *App) runStream(ctx context.Context, op *spec.Operation, req *xapi.Request, inv *Invocation) error {
	if inv.Duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, inv.Duration)
		defer cancel()
	}
	n := 0
	w := a.out()
	err := a.Stream(ctx, op, req, func(line []byte) error {
		if _, err := w.Write(append(append([]byte(nil), line...), '\n')); err != nil {
			return err
		}
		if f, ok := w.(interface{ Sync() error }); ok {
			_ = f.Sync()
		}
		n++
		if inv.MaxEvents > 0 && n >= inv.MaxEvents {
			return xapi.ErrStopStream
		}
		return nil
	})
	if errors.Is(err, xapi.ErrStopStream) || (err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())) {
		return nil
	}
	if err != nil && inv.Duration > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}
	return err
}

func (a *App) runBinary(ctx context.Context, op *spec.Operation, req *xapi.Request, output string) error {
	if a.dryRun() {
		_, err := a.Send(ctx, op, req)
		return err
	}
	// Run the gate before touching the output file.
	if a.Blocked(req.Method) {
		_, err := a.Send(ctx, op, req)
		return err
	}
	if output == "-" {
		req.Sink = a.out()
		_, err := a.Send(ctx, op, req)
		return err
	}
	if a.Previewing() {
		return PreviewRefusal("writes an --output file")
	}
	tmp := output + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return xerr.Usagef("cannot write %s: %v", output, err)
	}
	cw := &countWriter{w: f}
	req.Sink = cw
	resp, err := a.Send(ctx, op, req)
	cerr := f.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if cerr != nil {
		os.Remove(tmp)
		return cerr
	}
	if err := os.Rename(tmp, output); err != nil {
		os.Remove(tmp)
		return err
	}
	out := map[string]any{"output": output, "bytes": cw.n}
	if resp != nil {
		out["status"] = resp.Status
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			out["content_type"] = ct
		}
	}
	return printer.JSON(a.out(), out)
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// ValidateParam checks raw values against a parameter's type, enum and
// bounds and returns the single wire value (arrays comma-joined).
//
// The spec guides values but is not the authority: its enums are sometimes
// incomplete and the API accepts values it does not list. So an enum or
// minimum/maximum mismatch is returned as a warning and the value is still
// sent; with strict it is a usage error instead. A value of the wrong type
// (non-integer for an integer, unparseable boolean) is always a usage
// error.
func ValidateParam(op *spec.Operation, p *spec.Param, vals []string, strict bool) (string, []string, error) {
	vals = nonEmpty(vals)
	if len(vals) == 0 {
		return "", nil, xerr.Usagef("%s: --%s needs a value", op.ID, p.Flag)
	}
	if p.Type != "array" && len(vals) > 1 {
		return "", nil, xerr.Usagef("%s: --%s given %d times; it takes one value", op.ID, p.Flag, len(vals))
	}
	var warnings []string
	// soft records a spec mismatch: a warning, or with strict a usage error.
	soft := func(allowed []string, format string, a ...any) error {
		msg := fmt.Sprintf(format, a...)
		if strict {
			e := xerr.Usagef("%s: %s (--strict; drop it to send the value anyway)", op.ID, msg)
			if len(allowed) > 0 {
				e = e.With("allowed", allowed)
			}
			return e
		}
		warnings = append(warnings, fmt.Sprintf("%s: %s; sent anyway (see: xcli describe %s)", op.ID, msg, op.ID))
		return nil
	}
	v := strings.TrimSpace(vals[0])
	switch p.Type {
	case "array":
		var items []string
		for _, raw := range vals {
			for _, it := range strings.Split(raw, ",") {
				if it = strings.TrimSpace(it); it != "" {
					items = append(items, it)
				}
			}
		}
		if len(items) == 0 {
			return "", nil, xerr.Usagef("%s: --%s needs at least one value", op.ID, p.Flag)
		}
		if len(p.ItemsEnum) > 0 {
			for _, it := range items {
				if !contains(p.ItemsEnum, it) {
					if err := soft(p.ItemsEnum, "--%s value %q is not in the spec's list", p.Flag, it); err != nil {
						return "", nil, err
					}
				}
			}
		}
		return strings.Join(items, ","), warnings, nil
	case "integer":
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return "", nil, xerr.Usagef("%s: --%s wants an integer, got %q", op.ID, p.Flag, v)
		}
		if err := bounds(p, float64(n), soft); err != nil {
			return "", nil, err
		}
		return strconv.FormatInt(n, 10), warnings, nil
	case "number":
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return "", nil, xerr.Usagef("%s: --%s wants a number, got %q", op.ID, p.Flag, v)
		}
		if err := bounds(p, f, soft); err != nil {
			return "", nil, err
		}
		return v, warnings, nil
	case "boolean":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return "", nil, xerr.Usagef("%s: --%s wants true or false, got %q", op.ID, p.Flag, v)
		}
		return strconv.FormatBool(b), warnings, nil
	}
	if len(p.Enum) > 0 && !contains(p.Enum, v) {
		if err := soft(p.Enum, "--%s value %q is not in the spec's list", p.Flag, v); err != nil {
			return "", nil, err
		}
	}
	return v, warnings, nil
}

func bounds(p *spec.Param, f float64, soft func([]string, string, ...any) error) error {
	if p.Minimum != nil && f < *p.Minimum {
		if err := soft(nil, "--%s value %v is below the spec's minimum %v", p.Flag, f, *p.Minimum); err != nil {
			return err
		}
	}
	if p.Maximum != nil && f > *p.Maximum {
		if err := soft(nil, "--%s value %v is above the spec's maximum %v", p.Flag, f, *p.Maximum); err != nil {
			return err
		}
	}
	if len(p.Enum) > 0 && !contains(p.Enum, strconv.FormatFloat(f, 'f', -1, 64)) {
		if err := soft(p.Enum, "--%s value %v is not in the spec's list", p.Flag, f); err != nil {
			return err
		}
	}
	return nil
}

// ApplyBody puts the body flags on req. op may be nil (`xcli api`), in
// which case JSON and multipart are both accepted.
//
//   - --form / --file build a multipart body; the operation must accept
//     multipart/form-data, and they cannot be mixed with --body / --set.
//   - an operation whose only body type is not JSON (e.g.
//     application/octet-stream) takes --body @file / --body - as raw bytes.
//   - otherwise --body is parsed as JSON and every --set is applied on top.
func (a *App) ApplyBody(op *spec.Operation, in BodyInput, req *xapi.Request) error {
	if in.empty() {
		return nil
	}
	id := "request"
	if op != nil {
		id = op.ID
	}
	if len(in.Forms) > 0 || len(in.Files) > 0 {
		if in.Body != "" || len(in.Sets) > 0 {
			return xerr.Usagef("%s: use either --form/--file (multipart) or --body/--set (JSON), not both", id)
		}
		if op != nil && !op.HasContentType("multipart/form-data") {
			return xerr.Usagef("%s does not accept multipart/form-data: use --body or --set", id).With("content_types", op.Body.ContentTypes)
		}
		parts, err := buildParts(in.Forms, in.Files)
		if err != nil {
			return err
		}
		req.Multipart = parts
		return nil
	}
	if op != nil && op.Body != nil && !op.HasContentType("application/json") && len(op.Body.ContentTypes) > 0 {
		if len(in.Sets) > 0 {
			return xerr.Usagef("%s takes a %s body: --set does not apply; use --body @file", id, op.Body.ContentTypes[0])
		}
		data, err := a.readBodyArg(in.Body)
		if err != nil {
			return err
		}
		req.RawBody = data
		req.ContentType = op.Body.ContentTypes[0]
		return nil
	}
	var body any
	if in.Body != "" {
		data, err := a.readBodyArg(in.Body)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &body); err != nil {
			return xerr.Usagef("%s: --body is not valid JSON: %v", id, err)
		}
	}
	if len(in.Sets) > 0 {
		if body == nil {
			body = map[string]any{}
		}
		obj, ok := body.(map[string]any)
		if !ok {
			return xerr.Usagef("%s: --set needs the body to be a JSON object", id)
		}
		for _, s := range in.Sets {
			if err := SetPath(obj, s); err != nil {
				return err
			}
		}
	}
	if body == nil {
		body = map[string]any{}
	}
	req.JSONBody = body
	return nil
}

func (a *App) readBodyArg(arg string) ([]byte, error) {
	switch {
	case arg == "-":
		r := a.In
		if r == nil {
			r = os.Stdin
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, xerr.Usagef("cannot read body from stdin: %v", err)
		}
		return data, nil
	case strings.HasPrefix(arg, "@"):
		data, err := os.ReadFile(arg[1:])
		if err != nil {
			return nil, xerr.Usagef("cannot read body file: %v", err)
		}
		return data, nil
	}
	return []byte(arg), nil
}

func buildParts(forms, files []string) ([]xapi.Part, error) {
	var parts []xapi.Part
	for _, f := range forms {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" {
			return nil, xerr.Usagef("--form wants name=value, got %q", f)
		}
		parts = append(parts, xapi.Part{Name: k, Data: []byte(v)})
	}
	for _, f := range files {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k == "" || !strings.HasPrefix(v, "@") || len(v) < 2 {
			return nil, xerr.Usagef("--file wants name=@path, got %q", f)
		}
		path := v[1:]
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, xerr.Usagef("cannot read --file %s: %v", k, err)
		}
		ct := mime.TypeByExtension(filepath.Ext(path))
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		parts = append(parts, xapi.Part{Name: k, Filename: filepath.Base(path), ContentType: ct, Data: data})
	}
	return parts, nil
}

// SetPath applies one --set dotted.path=value to obj. The value is parsed
// as JSON when it parses, else used as a string. Missing objects on the
// path are created; a numeric segment indexes an existing array.
func SetPath(obj map[string]any, assign string) error {
	k, raw, ok := strings.Cut(assign, "=")
	if !ok || k == "" {
		return xerr.Usagef("--set wants path=value, got %q", assign)
	}
	var val any
	if err := json.Unmarshal([]byte(raw), &val); err != nil {
		val = raw
	}
	segs := strings.Split(k, ".")
	var cur any = obj
	for i, seg := range segs {
		last := i == len(segs)-1
		switch node := cur.(type) {
		case map[string]any:
			if last {
				node[seg] = val
				return nil
			}
			next, ok := node[seg]
			if !ok || next == nil {
				next = map[string]any{}
				node[seg] = next
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(seg)
			if err != nil || idx < 0 || idx >= len(node) {
				return xerr.Usagef("--set %s: %q is not an index of the array at that point", k, seg)
			}
			if last {
				node[idx] = val
				return nil
			}
			cur = node[idx]
		default:
			return xerr.Usagef("--set %s: %s is not an object", k, strings.Join(segs[:i], "."))
		}
	}
	return nil
}

func nonEmpty(vs []string) []string {
	var out []string
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

func plural(items []string, word string) string {
	if len(items) == 1 {
		return word
	}
	return word + "s"
}

// SortedKeys is a small helper for deterministic output.
func SortedKeys[M ~map[string]V, V any](m M) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
