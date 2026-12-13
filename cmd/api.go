package cmd

import (
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

var apiMethods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodHead: true,
}

func newAPICommand(a *app.App) *cobra.Command {
	var queries []string
	var body app.BodyInput
	var output string
	c := &cobra.Command{
		Use:   "api <METHOD> <path>",
		Short: "Send a raw request to any X API path (escape hatch)",
		Long: `Send a raw request. A method and path that match a known operation use
its auth schemes and scopes; any other path may use every scheme. The
mutation guard applies: anything but GET needs --yes.`,
		Example: `  xcli api GET /2/users/me -q user.fields=created_at
  xcli api POST /2/tweets --set text="hello" --dry-run`,
		Annotations: map[string]string{app.PreviewAnnotation: "true"},
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 2 {
				return xerr.Usagef("api needs METHOD and path, e.g. xcli api GET /2/users/me")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			method := strings.ToUpper(args[0])
			if !apiMethods[method] {
				return xerr.Usagef("unsupported method %q", args[0])
			}
			path := args[1]
			if !strings.HasPrefix(path, "/") && !strings.Contains(path, "://") {
				path = "/" + path
			}
			q := url.Values{}
			if i := strings.IndexByte(path, '?'); i >= 0 {
				parsed, err := url.ParseQuery(path[i+1:])
				if err != nil {
					return xerr.Usagef("bad query string in path: %v", err)
				}
				q = parsed
				path = path[:i]
			}
			for _, kv := range queries {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return xerr.Usagef("-q wants name=value, got %q", kv)
				}
				q.Add(k, v)
			}
			reg, err := a.Registry()
			if err != nil {
				return err
			}
			op := reg.Find(method, path)
			req := &xapi.Request{Method: method, Path: path}
			if len(q) > 0 {
				req.Query = q
			}
			if err := a.ApplyBody(nil, body, req); err != nil {
				return err
			}
			if output != "" && !a.Blocked(method) {
				if output == "-" {
					req.Sink = a.Out
				} else {
					if a.Previewing() {
						return app.PreviewRefusal("writes an --output file")
					}
					f, err := os.OpenFile(output, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
					if err != nil {
						return xerr.Usagef("cannot write %s: %v", output, err)
					}
					defer f.Close()
					req.Sink = f
				}
			}
			resp, err := a.Send(c.Context(), op, req)
			if err != nil {
				return err
			}
			if req.Sink != nil {
				if output == "-" {
					return nil
				}
				return printer.JSON(a.Out, map[string]any{"output": output, "status": resp.Status})
			}
			return app.PrintResponse(a.Out, resp)
		},
	}
	f := c.Flags()
	f.StringArrayVarP(&queries, "query", "q", nil, "query parameter name=value (repeatable)")
	f.StringVar(&body.Body, "body", "", "JSON body: text, @file, or - for stdin")
	f.StringArrayVar(&body.Sets, "set", nil, "set a JSON body field: dotted.path=value (repeatable)")
	f.StringArrayVar(&body.Forms, "form", nil, "multipart field name=value (repeatable)")
	f.StringArrayVar(&body.Files, "file", nil, "multipart file name=@path (repeatable)")
	f.StringVar(&output, "output", "", "write the response body to FILE (- for stdout)")
	return c
}
