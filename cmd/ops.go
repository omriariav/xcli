package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

func newOpsCommand(a *app.App) *cobra.Command {
	var group, search, scheme string
	var mutating, readOnly bool
	c := &cobra.Command{
		Use:   "ops",
		Short: "List API operations: group command  METHOD path  [schemes]  summary",
		Example: `  xcli ops --group users
  xcli ops --search bookmark
  xcli ops --scheme bearer --read-only --json`,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if mutating && readOnly {
				return xerr.Usagef("--mutating and --read-only exclude each other")
			}
			var want xapi.Scheme
			if scheme != "" {
				s, err := app.ParseScheme(scheme)
				if err != nil {
					return err
				}
				want = s
			}
			reg, err := a.Registry()
			if err != nil {
				return err
			}
			q := strings.ToLower(search)
			var out []*spec.Operation
			for _, op := range reg.Operations() {
				if group != "" && op.Group != spec.Kebab(group) {
					continue
				}
				if mutating && !op.Mutating || readOnly && op.Mutating {
					continue
				}
				if want != "" && want != xapi.Auto && !hasScheme(op, want) {
					continue
				}
				if q != "" && !matchesSearch(op, q) {
					continue
				}
				out = append(out, op)
			}
			if group != "" && len(out) == 0 && !contains(reg.Groups(), spec.Kebab(group)) {
				return xerr.Usagef("unknown group %q", group).With("groups", reg.Groups())
			}
			if a.Opts.JSON {
				list := make([]opSummary, 0, len(out))
				for _, op := range out {
					list = append(list, summarize(op))
				}
				return printer.JSON(a.Out, list)
			}
			tw := tabwriter.NewWriter(a.Out, 0, 0, 2, ' ', 0)
			for _, op := range out {
				fmt.Fprintf(tw, "%s\t%s\t%s %s\t[%s]\t%s\n", op.Group, op.Command, op.Method, op.Path, schemeList(op), op.Summary)
			}
			return tw.Flush()
		},
	}
	f := c.Flags()
	f.StringVar(&group, "group", "", "only this group (e.g. users, direct-messages)")
	f.StringVar(&search, "search", "", "case-insensitive text to find in id, path, summary or description")
	f.StringVar(&scheme, "scheme", "", "only operations that accept this scheme: oauth1, oauth2, bearer, none")
	f.BoolVar(&mutating, "mutating", false, "only operations that change data (not GET)")
	f.BoolVar(&readOnly, "read-only", false, "only GET operations")
	return c
}

func hasScheme(op *spec.Operation, s xapi.Scheme) bool {
	for _, x := range op.Schemes {
		if x == s {
			return true
		}
	}
	return false
}

func matchesSearch(op *spec.Operation, q string) bool {
	for _, s := range []string{op.ID, op.Command, op.Path, op.Summary, op.Description, op.Group} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func newDescribeCommand(a *app.App) *cobra.Command {
	var depth int
	c := &cobra.Command{
		Use:   "describe <operation>",
		Short: "Show an operation's parameters, body schema, auth, pagination and an example",
		Example: `  xcli describe createPosts
  xcli describe get-users-bookmarks --json`,
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 1 {
				return xerr.Usagef("describe needs exactly one operation, e.g. xcli describe getUsersMe")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			reg, err := a.Registry()
			if err != nil {
				return err
			}
			op, err := reg.Get(args[0])
			if err != nil {
				return err
			}
			d := describe(reg, op, depth)
			if a.Opts.JSON {
				return printer.JSON(a.Out, d)
			}
			return writeDescription(a, op, d)
		},
	}
	c.Flags().IntVar(&depth, "depth", 3, "how many levels of nested schema $refs to expand")
	return c
}

type paramDoc struct {
	Name        string   `json:"name"`
	Flag        string   `json:"flag"`
	In          string   `json:"in"`
	Required    bool     `json:"required"`
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	ItemsEnum   []string `json:"items_enum,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	Default     any      `json:"default,omitempty"`
	Schema      string   `json:"schema,omitempty"`
	AcceptsMe   bool     `json:"accepts_me_or_handle,omitempty"`
}

type bodyDoc struct {
	Required     bool     `json:"required"`
	ContentTypes []string `json:"content_types"`
	SchemaRef    string   `json:"schema_ref,omitempty"`
	Schema       any      `json:"schema,omitempty"`
}

type description struct {
	opSummary
	Description  string     `json:"description,omitempty"`
	CallForm     string     `json:"call"`
	Params       []paramDoc `json:"parameters"`
	Body         *bodyDoc   `json:"body,omitempty"`
	PageParam    string     `json:"page_param,omitempty"`
	ResponseRef  string     `json:"response_schema,omitempty"`
	Example      string     `json:"example"`
	ExampleViaID string     `json:"example_call"`
}

func describe(reg *spec.Registry, op *spec.Operation, depth int) description {
	d := description{
		opSummary:    summarize(op),
		Description:  op.Description,
		CallForm:     "xcli call " + op.ID,
		PageParam:    op.PageParam,
		ResponseRef:  op.ResponseRef,
		Example:      exampleInvocation(op, false),
		ExampleViaID: exampleInvocation(op, true),
		Params:       []paramDoc{},
	}
	for _, p := range op.Params {
		d.Params = append(d.Params, paramDoc{
			Name: p.Name, Flag: "--" + p.Flag, In: p.In, Required: p.Required, Type: p.Type,
			Description: p.Description, Enum: p.Enum, ItemsEnum: p.ItemsEnum,
			Minimum: p.Minimum, Maximum: p.Maximum, Default: p.Default, Schema: p.SchemaRef,
			AcceptsMe: p.In == "path" && p.SchemaRef == "UserId",
		})
	}
	if op.Body != nil {
		bd := &bodyDoc{Required: op.Body.Required, ContentTypes: op.Body.ContentTypes, SchemaRef: op.Body.SchemaRef}
		if op.Body.SchemaRef != "" {
			if s, err := reg.Schema(op.Body.SchemaRef, depth); err == nil {
				bd.Schema = s
			}
		}
		d.Body = bd
		if op.Body.Required {
			if skel := bodySkeleton(bd.Schema); skel != "" {
				d.Example = strings.Replace(d.Example, "--body @body.json", "--body "+shellQuote(skel), 1)
				d.ExampleViaID = strings.Replace(d.ExampleViaID, "--body @body.json", "--body "+shellQuote(skel), 1)
			}
		}
	}
	return d
}

// bodySkeleton is a minimal JSON body with the schema's required top-level
// properties filled with placeholders, or "" when there is nothing useful.
func bodySkeleton(schema any) string {
	m, ok := schema.(map[string]any)
	if !ok {
		return ""
	}
	req, _ := m["required"].([]any)
	props, _ := m["properties"].(map[string]any)
	if len(req) == 0 || props == nil {
		return ""
	}
	out := map[string]any{}
	for _, r := range req {
		name, _ := r.(string)
		p, _ := props[name].(map[string]any)
		switch t, _ := p["type"].(string); t {
		case "integer", "number":
			out[name] = 0
		case "boolean":
			out[name] = false
		case "array":
			out[name] = []any{}
		case "object":
			out[name] = map[string]any{}
		default:
			out[name] = "<" + name + ">"
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

func writeDescription(a *app.App, op *spec.Operation, d description) error {
	w := a.Out
	fmt.Fprintf(w, "%s: %s\n", op.ID, firstNonEmpty(op.Summary, op.ID))
	fmt.Fprintf(w, "  %s %s\n", op.Method, op.Path)
	fmt.Fprintf(w, "  command: xcli %s %s   (or: xcli call %s)\n", op.Group, op.Command, op.ID)
	fmt.Fprintf(w, "  auth: %s\n", schemeList(op))
	if len(op.Scopes) > 0 {
		fmt.Fprintf(w, "  oauth2 scopes: %s\n", strings.Join(op.Scopes, ", "))
	}
	if op.Mutating {
		fmt.Fprintln(w, "  changes data: sent only with --yes")
	}
	if op.PageParam != "" {
		fmt.Fprintf(w, "  paginated: --all / --limit N / --max-pages N (token param %s)\n", op.PageParam)
	}
	if op.Streaming {
		fmt.Fprintln(w, "  streaming: one line per event; --max-events N, --duration SECONDS")
	}
	if op.Binary {
		fmt.Fprintln(w, "  binary response: --output FILE (- for stdout)")
	}
	if op.ResponseRef != "" {
		fmt.Fprintf(w, "  response schema: %s\n", op.ResponseRef)
	}
	if op.Description != "" && op.Description != op.Summary {
		fmt.Fprintf(w, "\n%s\n", op.Description)
	}
	fmt.Fprintln(w, "\nParameters:")
	if len(op.Params) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for i := range op.Params {
		p := &op.Params[i]
		fmt.Fprintf(tw, "  --%s\t%s\t%s\n", p.Flag, p.Type, paramUsage(p))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "  -p name=value sets any parameter by its spec name; an undeclared name is sent as a query parameter.\n  Values outside the spec's lists or ranges are sent with a warning (--strict makes them errors).")
	if d.Body != nil {
		req := "optional"
		if d.Body.Required {
			req = "required"
		}
		fmt.Fprintf(w, "\nBody (%s; %s): %s\n", req, strings.Join(d.Body.ContentTypes, " | "), firstNonEmpty(d.Body.SchemaRef, "inline"))
		fmt.Fprintln(w, "  --body JSON | --body @file | --body -   and   --set dotted.path=value")
		if op.HasContentType("multipart/form-data") {
			fmt.Fprintln(w, "  multipart: --form name=value, --file name=@path")
		}
		if d.Body.Schema != nil {
			b, err := json.MarshalIndent(d.Body.Schema, "  ", "  ")
			if err == nil {
				fmt.Fprintf(w, "  %s\n", b)
			}
		}
	}
	fmt.Fprintf(w, "\nExample:\n  %s\n", d.Example)
	return nil
}
