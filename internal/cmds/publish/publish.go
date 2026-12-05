// Package publish holds the commands that publish on X: post, thread,
// count, delete and upload.
//
// Several of them send more than one request (a thread is one request per
// part; a post with media uploads it first). Such a command builds the
// whole list of requests first and, without --yes (or with --dry-run),
// shows the preview of every one of them and sends none: a sequence can
// never go out partially for want of confirmation. With --yes each request
// still goes through App.Send, so the core's guard applies to every one.
package publish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// env is what every command of the package shares; tests replace sleep,
// maxPolls and segment.
type env struct {
	a        *app.App
	sleep    func(ctx context.Context, d time.Duration) error
	maxPolls int
	segment  int // bytes per appendMediaUpload segment
}

const (
	defaultMaxPolls = 60
	defaultSegment  = 1 << 20 // 1 MiB: the API accepts up to 8 MB, but each request has the client's 30s timeout
)

func newEnv(a *app.App) *env {
	return &env{a: a, sleep: sleepCtx, maxPolls: defaultMaxPolls, segment: defaultSegment}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Commands returns the publish commands.
func Commands(a *app.App) []*cobra.Command { return newEnv(a).commands() }

func (e *env) commands() []*cobra.Command {
	return []*cobra.Command{e.postCmd(), e.threadCmd(), e.countCmd(), e.deleteCmd(), e.uploadCmd()}
}

func (e *env) out() io.Writer {
	if e.a.Out != nil {
		return e.a.Out
	}
	return io.Discard
}

// writeCompact prints v as one line of JSON (write commands' output).
func (e *env) writeCompact(v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := e.out().Write(buf.Bytes())
	return err
}

func postURL(id string) string { return "https://x.com/i/status/" + id }

// ---- text input ----

// readText returns the text from the positional argument or --from-file
// (never both). given is false when neither was used. From a file (or
// stdin with "-"): a leading byte-order mark is dropped, CRLF becomes LF
// and trailing newlines are stripped.
func (e *env) readText(args []string, fromFile string) (text string, given bool, err error) {
	if len(args) > 1 {
		return "", false, xerr.Usagef("expected one TEXT argument, got %d: quote the text, or better, write it to a file and pass --from-file PATH", len(args))
	}
	if len(args) == 1 && fromFile != "" {
		return "", false, xerr.Usagef("pass the text either as an argument or with --from-file, not both")
	}
	switch {
	case fromFile != "":
		data, err := e.readFile(fromFile)
		if err != nil {
			return "", false, err
		}
		if !utf8.Valid(data) {
			return "", false, xerr.Usagef("--from-file %s is not valid UTF-8", fromFile)
		}
		s := strings.TrimPrefix(string(data), "\uFEFF")
		s = strings.ReplaceAll(s, "\r\n", "\n")
		return strings.TrimRight(s, "\r\n"), true, nil
	case len(args) == 1:
		if !utf8.ValidString(args[0]) {
			return "", false, xerr.Usagef("the text is not valid UTF-8")
		}
		return args[0], true, nil
	}
	return "", false, nil
}

func (e *env) readFile(path string) ([]byte, error) {
	if path == "-" {
		r := e.a.In
		if r == nil {
			r = os.Stdin
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, xerr.Usagef("cannot read stdin: %v", err)
		}
		return data, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, xerr.Usagef("cannot read --from-file: %v", err)
	}
	return data, nil
}

// warnShellQuoting flags the corruption post.py's users hit when text was
// built through nested shell quoting (every apostrophe became ”' ).
func (e *env) warnShellQuoting(text string) {
	if strings.Contains(text, "'''") || strings.Contains(text, `'\''`) {
		e.a.Warn("the text contains ''' or '\\'' which usually means shell quoting went wrong; write the text to a file and pass --from-file PATH")
	}
}

// checkText validates one post's text against limit and returns its
// weighted length.
func checkText(what, text string, limit int) (int, error) {
	c := weigh(text)
	if len(c.Invalid) > 0 {
		return c.Weighted, xerr.Usagef("%s contains characters X rejects: %s", what, strings.Join(invalidList(c.Invalid), ", "))
	}
	if c.Weighted > limit {
		return c.Weighted, xerr.Usagef("%s is %d weighted characters; the limit is %d", what, c.Weighted, limit).
			With("weighted_length", c.Weighted).With("limit", limit)
	}
	return c.Weighted, nil
}

// ---- requests, preview and guard ----

// call is one request of a command, described before it is built so the
// same description serves the preview and the real send.
type call struct {
	step  string // shown in the preview, e.g. "part 2/3"
	op    string // operationId
	path  map[string]string
	query url.Values
	json  any
	parts []xapi.Part
}

// build turns c into a request. For a preview the path is filled without
// escaping, so placeholders such as {media_id} stay readable.
func (e *env) build(ctx context.Context, c call, preview bool) (*spec.Operation, *xapi.Request, error) {
	op, req, err := e.a.Request(ctx, c.op, app.CallInput{PathParams: c.path, Query: c.query, JSONBody: c.json})
	if err != nil {
		return nil, nil, err
	}
	if preview {
		p := op.Path
		for k, v := range c.path {
			p = strings.ReplaceAll(p, "{"+k+"}", v)
		}
		req.Path = p
	}
	if c.parts != nil {
		req.Multipart = c.parts
	}
	return op, req, nil
}

// send builds and sends c through App.Send and decodes the payload.
func (e *env) send(ctx context.Context, c call) (map[string]any, error) {
	op, req, err := e.build(ctx, c, false)
	if err != nil {
		return nil, err
	}
	resp, err := e.a.Send(ctx, op, req)
	if err != nil {
		return nil, err
	}
	return app.Decode(resp)
}

// stepPreview is one request of a multi-request preview.
type stepPreview struct {
	Step string `json:"step"`
	app.Preview
}

// guard decides whether a sequence may run. It returns nil only when every
// request will really be sent (--yes, no --dry-run). Otherwise it previews
// all of them and returns app.ErrDryRun (after printing, for --dry-run) or
// a confirmation error carrying the previews; no request is sent either
// way. A one-request sequence is left to App.Send, whose guard reports it
// exactly as for any other command.
func (e *env) guard(ctx context.Context, what string, calls []call) error {
	writes := 0
	for _, c := range calls {
		if c.mutating(e) {
			writes++
		}
	}
	if len(calls) <= 1 || !e.a.Blocked(http.MethodPost) {
		return nil
	}
	previews := make([]stepPreview, 0, len(calls))
	for _, c := range calls {
		op, req, err := e.build(ctx, c, true)
		if err != nil {
			return err
		}
		// The same defaults and scheme resolution as App.Send, so the auth
		// hint names the operation.
		p := e.a.PreviewFor(op, req)
		p.Warnings = nil
		previews = append(previews, stepPreview{Step: c.step, Preview: p})
	}
	warnings := e.a.Warnings()
	if e.a.Opts.DryRun {
		out := map[string]any{"dry_run": true, "requests": previews}
		if len(warnings) > 0 {
			out["warnings"] = warnings
		}
		if err := printer.JSON(e.out(), out); err != nil {
			return err
		}
		return app.ErrDryRun
	}
	err := xerr.Confirmationf("%s sends %d requests that change data on X; none was sent: re-run with --yes to send them all, or --dry-run to only preview them", what, writes).
		With("requests", previews)
	if len(warnings) > 0 {
		err = err.With("warnings", warnings)
	}
	return err
}

func (c call) mutating(e *env) bool {
	reg, err := e.a.Registry()
	if err != nil {
		return true
	}
	op, err := reg.Get(c.op)
	if err != nil {
		return true
	}
	return op.Method != http.MethodGet
}

// progressError adds what was already done to err (keeping its kind, so
// the exit code still says what failed) and prefixes its message.
func progressError(err error, prefix string, details map[string]any) error {
	var out *xerr.Error
	if e, ok := xerr.As(err); ok {
		cp := *e
		cp.Details = map[string]any{}
		for k, v := range e.Details {
			cp.Details[k] = v
		}
		cp.Message = prefix + ": " + e.Error()
		cp.Err = err
		out = &cp
	} else {
		out = &xerr.Error{Kind: xerr.KindError, Message: prefix + ": " + err.Error(), Err: err}
	}
	for k, v := range details {
		out.With(k, v)
	}
	return out
}

// dataField returns payload.data[key] as a string ("" when absent).
func dataField(payload map[string]any, key string) string {
	d, _ := payload["data"].(map[string]any)
	if d == nil {
		return ""
	}
	switch v := d[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case float64:
		return fmt.Sprintf("%.0f", v)
	}
	return ""
}

// missingData is the error for a 2xx response without the expected id.
func missingData(op string, payload map[string]any) error {
	e := &xerr.Error{Kind: xerr.KindAPI, Message: op + " returned no id"}
	if errs, ok := payload["errors"]; ok {
		e = e.With("api_errors", errs)
	}
	return e
}
