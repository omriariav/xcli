package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// noArgs rejects positional arguments with a usage error.
func noArgs(c *cobra.Command, args []string) error {
	if len(args) > 0 {
		return xerr.Usagef("%s takes no arguments, got %q", c.CommandPath(), strings.Join(args, " "))
	}
	return nil
}

// groupArgs makes a parent command report an unknown subcommand as a usage
// error instead of printing its help and exiting 0.
func groupArgs(c *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	e := xerr.Usagef("unknown command %q for %q", args[0], c.CommandPath())
	if s := c.SuggestionsFor(args[0]); len(s) > 0 {
		e = e.With("did_you_mean", s)
	}
	return e
}

func groupHelp(c *cobra.Command, _ []string) error { return c.Help() }

// addGroups adds one command per group with one subcommand per operation.
// A group whose name is taken by a built-in or curated command (possible
// only with a newer spec) is skipped; its operations stay reachable
// through `xcli call`.
func addGroups(root *cobra.Command, a *app.App, reg *spec.Registry) {
	taken := map[string]bool{}
	for _, c := range root.Commands() {
		taken[c.Name()] = true
	}
	byGroup := map[string][]*spec.Operation{}
	for _, op := range reg.Operations() {
		byGroup[op.Group] = append(byGroup[op.Group], op)
	}
	for _, g := range reg.Groups() {
		if taken[g] {
			if a.Opts.Verbose {
				printer.Note(a.ErrOut, "spec group %q clashes with a command; use `xcli call` for its operations", g)
			}
			continue
		}
		ops := byGroup[g]
		tag := g
		if len(ops) > 0 && len(ops[0].Tags) > 0 {
			tag = ops[0].Tags[0]
		}
		gc := &cobra.Command{
			Use:     g,
			Short:   fmt.Sprintf("%s operations (%d)", tag, len(ops)),
			GroupID: groupAPI,
			Args:    groupArgs,
			RunE:    groupHelp,
		}
		for _, op := range ops {
			gc.AddCommand(newOperationCommand(a, op, op.Command))
		}
		root.AddCommand(gc)
	}
}

// opFlags names the runner's own flags (besides one flag per parameter).
const (
	flagParam     = "param"
	flagBody      = "body"
	flagSet       = "set"
	flagForm      = "form"
	flagFile      = "file"
	flagAll       = "all"
	flagMaxPages  = "max-pages"
	flagLimit     = "limit"
	flagMaxEvents = "max-events"
	flagDuration  = "duration"
	flagOutput    = "output"
	flagStrict    = "strict"
)

// newOperationCommand builds the command for one operation. `xcli <group>
// <command>` and `xcli call <operationId>` both run it.
func newOperationCommand(a *app.App, op *spec.Operation, use string) *cobra.Command {
	c := &cobra.Command{
		Use:         use,
		Short:       shortSummary(op),
		Long:        longDescription(op),
		Example:     "  " + exampleInvocation(op, false),
		Args:        noArgs,
		Annotations: map[string]string{"operationId": op.ID, app.PreviewAnnotation: "true"},
	}
	f := c.Flags()
	f.SortFlags = false
	for i := range op.Params {
		p := &op.Params[i]
		usage := paramUsage(p)
		if p.Type == "array" {
			f.StringArray(p.Flag, nil, usage)
		} else {
			// Booleans take an explicit value too (--flag true), so a
			// value after the flag is never mistaken for an argument.
			f.String(p.Flag, "", usage)
		}
	}
	f.StringArrayP(flagParam, "p", nil, "set a parameter by its spec name: -p name=value (repeatable; an undeclared name is sent as a query parameter with a warning)")
	f.Bool(flagStrict, false, "treat spec mismatches (enum, min/max, undeclared -p names) as usage errors instead of warnings")
	if op.Body != nil {
		f.String(flagBody, "", "request body: JSON text, @file, or - for stdin")
		f.StringArray(flagSet, nil, "set a body field: --set dotted.path=value (value parsed as JSON if it parses; repeatable)")
		if op.HasContentType("multipart/form-data") {
			f.StringArray(flagForm, nil, "multipart form field: --form name=value (repeatable)")
			f.StringArray(flagFile, nil, "multipart file: --file name=@path (repeatable)")
		}
	}
	if op.PageParam != "" {
		f.Bool(flagAll, false, "follow meta.next_token through up to --max-pages pages")
		f.Int(flagMaxPages, app.DefaultMaxPages, "page limit for --all / --limit")
		f.Int(flagLimit, 0, "stop after N items (follows pages; sizes max_results)")
	}
	if op.Streaming {
		f.Int(flagMaxEvents, 0, "stop after N events (0 = no limit)")
		f.Int(flagDuration, 0, "stop after N seconds (0 = no limit)")
	}
	if op.Binary {
		f.String(flagOutput, "", "write the binary response to FILE (- for stdout); required")
	}
	c.RunE = func(c *cobra.Command, _ []string) error {
		inv, err := invocationFromFlags(c, op)
		if err != nil {
			return err
		}
		return a.Invoke(c.Context(), inv)
	}
	return c
}

func invocationFromFlags(c *cobra.Command, op *spec.Operation) (*app.Invocation, error) {
	f := c.Flags()
	inv := &app.Invocation{Op: op, Values: map[string][]string{}}
	for i := range op.Params {
		p := &op.Params[i]
		fl := f.Lookup(p.Flag)
		if fl == nil || !fl.Changed {
			continue
		}
		if p.Type == "array" {
			vs, _ := f.GetStringArray(p.Flag)
			inv.Values[p.Name] = append(inv.Values[p.Name], vs...)
		} else {
			v, _ := f.GetString(p.Flag)
			inv.Values[p.Name] = append(inv.Values[p.Name], v)
		}
	}
	inv.Strict, _ = f.GetBool(flagStrict)
	assigns, _ := f.GetStringArray(flagParam)
	if err := app.ParseParamAssignments(op, assigns, inv.Values); err != nil {
		return nil, err
	}
	if op.Body != nil {
		inv.Body, _ = f.GetString(flagBody)
		inv.Sets, _ = f.GetStringArray(flagSet)
		if f.Lookup(flagForm) != nil {
			inv.Forms, _ = f.GetStringArray(flagForm)
			inv.Files, _ = f.GetStringArray(flagFile)
		}
	}
	if op.PageParam != "" {
		inv.All, _ = f.GetBool(flagAll)
		inv.MaxPages, _ = f.GetInt(flagMaxPages)
		inv.Limit, _ = f.GetInt(flagLimit)
	}
	if op.Streaming {
		inv.MaxEvents, _ = f.GetInt(flagMaxEvents)
		secs, _ := f.GetInt(flagDuration)
		if secs < 0 {
			return nil, xerr.Usagef("--duration must not be negative")
		}
		inv.Duration = time.Duration(secs) * time.Second
	}
	if op.Binary {
		inv.Output, _ = f.GetString(flagOutput)
	}
	return inv, nil
}

func shortSummary(op *spec.Operation) string {
	s := op.Summary
	if s == "" {
		s = op.ID
	}
	return fmt.Sprintf("%s  [%s %s]", s, op.Method, op.Path)
}

func schemeList(op *spec.Operation) string {
	parts := make([]string, len(op.Schemes))
	for i, s := range op.Schemes {
		parts[i] = string(s)
	}
	return strings.Join(parts, ", ")
}

func longDescription(op *spec.Operation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", firstNonEmpty(op.Summary, op.ID))
	if op.Description != "" && op.Description != op.Summary {
		fmt.Fprintf(&b, "%s\n\n", op.Description)
	}
	fmt.Fprintf(&b, "Operation: %s   %s %s\n", op.ID, op.Method, op.Path)
	fmt.Fprintf(&b, "Auth: %s", schemeList(op))
	if len(op.Scopes) > 0 {
		fmt.Fprintf(&b, "   OAuth 2.0 scopes: %s", strings.Join(op.Scopes, ", "))
	}
	b.WriteString("\n")
	if op.Mutating {
		b.WriteString("Changes data: sent only with --yes (preview with --dry-run).\n")
	}
	if op.PageParam != "" {
		fmt.Fprintf(&b, "Paginated: one page by default; --all or --limit N follow %s.\n", op.PageParam)
	}
	if op.Streaming {
		b.WriteString("Streaming: prints one line per event; bound it with --max-events or --duration.\n")
	}
	if op.Binary {
		b.WriteString("Binary response: needs --output FILE.\n")
	}
	if op.Body != nil {
		req := "optional"
		if op.Body.Required {
			req = "required"
		}
		fmt.Fprintf(&b, "Body (%s, %s): %s  (see: xcli describe %s)\n", req, strings.Join(op.Body.ContentTypes, " | "), firstNonEmpty(op.Body.SchemaRef, "inline schema"), op.ID)
	}
	return strings.TrimRight(b.String(), "\n")
}

func paramUsage(p *spec.Param) string {
	var parts []string
	if p.Description != "" {
		parts = append(parts, truncate(p.Description, 110))
	}
	var tags []string
	tags = append(tags, p.In)
	if p.Required {
		tags = append(tags, "required")
	}
	if p.SchemaRef == "UserId" && p.In == "path" {
		tags = append(tags, "accepts me / @handle")
	}
	if p.Type == "array" {
		tags = append(tags, "comma-separated")
	}
	if len(p.Enum) > 0 {
		tags = append(tags, "spec values: "+listPreview(p.Enum, 8))
	}
	if len(p.ItemsEnum) > 0 {
		tags = append(tags, "spec values: "+listPreview(p.ItemsEnum, 8))
	}
	if p.Minimum != nil || p.Maximum != nil {
		lo, hi := "", ""
		if p.Minimum != nil {
			lo = fmt.Sprint(*p.Minimum)
		}
		if p.Maximum != nil {
			hi = fmt.Sprint(*p.Maximum)
		}
		tags = append(tags, "spec range "+lo+".."+hi)
	}
	if p.Default != nil {
		tags = append(tags, fmt.Sprintf("API default %v", p.Default))
	}
	if p.Flag != spec.FlagName(p.Name) {
		tags = append(tags, "spec name "+p.Name)
	}
	parts = append(parts, "("+strings.Join(tags, "; ")+")")
	return strings.Join(parts, " ")
}

func listPreview(vs []string, n int) string {
	if len(vs) <= n {
		return strings.Join(vs, ", ")
	}
	return strings.Join(vs[:n], ", ") + fmt.Sprintf(", ... (%d total)", len(vs))
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// exampleValue is a placeholder for a required parameter in examples.
func exampleValue(p *spec.Param) string {
	switch {
	case p.SchemaRef == "UserId":
		return "me"
	case len(p.Enum) > 0:
		return p.Enum[0]
	case len(p.ItemsEnum) > 0:
		return p.ItemsEnum[0]
	case p.Type == "integer" || p.Type == "number":
		if p.Default != nil {
			return fmt.Sprint(p.Default)
		}
		if p.Minimum != nil {
			return fmt.Sprint(*p.Minimum)
		}
		return "10"
	case p.Type == "boolean":
		return "true"
	}
	return "<" + p.Name + ">"
}

func exampleInvocation(op *spec.Operation, viaCall bool) string {
	var b strings.Builder
	if viaCall {
		fmt.Fprintf(&b, "xcli call %s", op.ID)
	} else {
		fmt.Fprintf(&b, "xcli %s %s", op.Group, op.Command)
	}
	for i := range op.Params {
		p := &op.Params[i]
		if !p.Required {
			continue
		}
		fmt.Fprintf(&b, " --%s %s", p.Flag, shellQuote(exampleValue(p)))
	}
	if op.Body != nil && op.Body.Required {
		b.WriteString(" --body @body.json")
	}
	if op.Binary {
		b.WriteString(" --output out.bin")
	}
	if op.Streaming {
		b.WriteString(" --max-events 10")
	}
	if op.Mutating {
		b.WriteString(" --yes")
	}
	return b.String()
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == ',' || r == '@' || r == '/' || r == ':' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// newCallCommand is `xcli call <operation> [flags]`. Flag parsing is
// deferred until the operation is known, then the operation's own command
// (the same one the generated group uses) parses and runs.
func newCallCommand(a *app.App) *cobra.Command {
	c := &cobra.Command{
		Use:   "call <operation> [flags]",
		Short: "Run any API operation by operationId (camelCase or kebab-case)",
		Long: `Run any API operation by its operationId, e.g. "xcli call getUsersMe".
The flags are the operation's parameters, exactly as for the generated
"xcli <group> <command>" form; "xcli call <operation> --help" lists them.`,
		Example:            "  xcli call getUsersByUsername --username xdevelopers\n  xcli call createPosts --body '{\"text\":\"hello\"}' --dry-run",
		DisableFlagParsing: true,
		Annotations:        map[string]string{app.PreviewAnnotation: "true"},
	}
	c.RunE = func(c *cobra.Command, args []string) error {
		opName, rest, err := splitCallArgs(args)
		if err != nil {
			return err
		}
		if opName == "" {
			for _, x := range rest {
				if x == "--help" || x == "-h" {
					return c.Help()
				}
			}
			return xerr.Usagef("call needs an operation: xcli call <operationId> [flags] (find one with: xcli ops --search TEXT)")
		}
		reg, err := a.Registry()
		if err != nil {
			return err
		}
		op, err := reg.Get(opName)
		if err != nil {
			return err
		}
		sub := newOperationCommand(a, op, op.ID)
		c.AddCommand(sub)
		sub.SetContext(c.Context())
		sub.InitDefaultHelpFlag()
		if err := sub.ParseFlags(rest); err != nil {
			return &xerr.Error{Kind: xerr.KindUsage, Message: oneLine(err.Error()), Err: err}
		}
		if help, _ := sub.Flags().GetBool("help"); help {
			return sub.Help()
		}
		if err := noArgs(sub, sub.Flags().Args()); err != nil {
			return err
		}
		// The operation's flags (persistent ones included) were parsed
		// only now: re-check them under preview.
		if err := checkPreviewFlags(sub, a); err != nil {
			return err
		}
		return sub.RunE(sub, sub.Flags().Args())
	}
	return c
}

// splitCallArgs finds the operation name: the first argument that is not a
// persistent flag or its value. Everything else is returned for flag
// parsing. A non-persistent flag before the operation is a usage error.
func splitCallArgs(args []string) (string, []string, error) {
	persistent := map[string]bool{"json": true, "auth": true, "dry-run": true, "yes": true, "wait": true, "verbose": true, "help": true, "h": true}
	var rest []string
	for i := 0; i < len(args); i++ {
		x := args[i]
		if x == "--" {
			rest = append(rest, args[i:]...)
			return "", rest, nil
		}
		if !strings.HasPrefix(x, "-") {
			return x, append(rest, args[i+1:]...), nil
		}
		name := strings.TrimLeft(x, "-")
		hasValue := strings.Contains(name, "=")
		if hasValue {
			name = name[:strings.IndexByte(name, '=')]
		}
		if !persistent[name] {
			return "", nil, xerr.Usagef("put the operation first: xcli call <operationId> %s ...", x)
		}
		rest = append(rest, x)
		if name == "auth" && !hasValue && i+1 < len(args) {
			i++
			rest = append(rest, args[i])
		}
	}
	return "", rest, nil
}

// opSummary is the JSON form of an operation in `ops` and `describe`.
type opSummary struct {
	ID        string        `json:"id"`
	Group     string        `json:"group"`
	Command   string        `json:"command"`
	Method    string        `json:"method"`
	Path      string        `json:"path"`
	Summary   string        `json:"summary,omitempty"`
	Schemes   []xapi.Scheme `json:"schemes"`
	Scopes    []string      `json:"scopes,omitempty"`
	Mutating  bool          `json:"mutating"`
	Paginated bool          `json:"paginated,omitempty"`
	Streaming bool          `json:"streaming,omitempty"`
	Binary    bool          `json:"binary,omitempty"`
}

func summarize(op *spec.Operation) opSummary {
	return opSummary{
		ID: op.ID, Group: op.Group, Command: op.Command, Method: op.Method, Path: op.Path,
		Summary: op.Summary, Schemes: op.Schemes, Scopes: op.Scopes, Mutating: op.Mutating,
		Paginated: op.PageParam != "", Streaming: op.Streaming, Binary: op.Binary,
	}
}
