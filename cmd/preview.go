package cmd

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// previewSentence is the guarantee `xcli preview` gives; help and tests use it.
const previewSentence = "never sends a request and never writes credentials, state or files"

// newPreviewCommand is `xcli preview <command> [args...]`: it runs the
// command in a fresh command tree whose App is in preview mode (see
// App.StartPreview), so its output is the command's --dry-run output and
// nothing can be sent or written whatever the arguments say.
func newPreviewCommand(d deps) *cobra.Command {
	c := &cobra.Command{
		Use:   "preview <command> [args...]",
		Short: "Show what a command would send; it " + previewSentence,
		Long: `Run any request-making xcli command as a preview: it prints what the command prints with --dry-run (exit 0).
xcli preview ` + previewSentence + `; --yes and --dry-run=false are refused.
Commands with no request to preview (auth, spec, ops, describe, completion, cache, preview itself) are refused.
A post whose text contains a link gets a "cost_hint" in its preview: the links found and the measured cost of a post with a link against a plain one.`,
		Example: `  xcli preview post "hello"
  xcli preview follow @xdevelopers
  xcli preview call createPosts --set text=hi`,
		DisableFlagParsing: true,
		ValidArgsFunction: func(c *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveDefault
			}
			var out []cobra.Completion
			for _, sub := range c.Root().Commands() {
				if !sub.Hidden && hasPreviewable(sub) {
					out = append(out, cobra.CompletionWithDesc(sub.Name(), sub.Short))
				}
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		},
	}
	c.RunE = func(c *cobra.Command, args []string) error {
		if len(args) == 0 {
			return xerr.Usagef("xcli preview needs a command to preview: xcli preview <command> [args...] (see xcli preview --help)")
		}
		if firstPositional(args) == "" && hasHelpFlag(args) {
			return c.Help()
		}
		switch firstPositional(args) {
		case cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
			// Cobra adds these at execution, so they cannot be marked.
			return xerr.Usagef("xcli preview: shell completion has no request to preview; complete \"xcli preview ...\" instead")
		}
		return runPreview(c, d, args)
	}
	return c
}

func hasHelpFlag(args []string) bool {
	for _, x := range args {
		if x == "--" {
			return false
		}
		if x == "-h" || x == "--help" {
			return true
		}
	}
	return false
}

// runPreview executes args in a new root whose App is in preview mode and
// whose HTTP client for non-API downloads refuses every request.
func runPreview(c *cobra.Command, d deps, args []string) error {
	a := &app.App{Out: c.OutOrStdout(), ErrOut: c.ErrOrStderr(), In: c.InOrStdin(), NewStore: d.newStore, LoadRegistry: d.loadRegistry}
	a.StartPreview()
	pd := d
	pd.httpClient = &http.Client{Transport: refusingTransport{}}
	a.NewClient = func() (xapi.Requester, error) { return pd.newClient(a) }
	root := newRoot(a, pd)
	if needsGroups(root, args) {
		reg, err := a.Registry()
		if err != nil {
			return err
		}
		addGroups(root, a, reg)
	}
	guardPreview(root, a)
	root.SetArgs(args)
	root.SetIn(c.InOrStdin())
	root.SetOut(c.OutOrStdout())
	root.SetErr(c.ErrOrStderr())
	return root.ExecuteContext(c.Context())
}

// guardPreview prepares a command tree for preview mode. A runnable command
// marked with app.PreviewAnnotation runs after checkPreviewFlags; any other
// runnable command (including ones added later and not marked) is refused.
func guardPreview(root *cobra.Command, a *app.App) {
	// Cobra adds the completion command lazily, after this walk would run;
	// add it now so it is refused like any other unmarked command.
	root.InitDefaultCompletionCmd()
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		if c.Run == nil && c.RunE == nil {
			// The root (e.g. "preview -- post", where everything after --
			// is an argument, not a command) and command groups preview
			// nothing: a usage error, not their help with exit 0.
			c.Args = cobra.ArbitraryArgs
			c.RunE = func(c *cobra.Command, args []string) error {
				return xerr.Usagef("xcli preview needs a command that sends a request (e.g. xcli preview post TEXT); %q with arguments %q is not one", strings.TrimPrefix(c.CommandPath(), c.Root().Name()+" "), args)
			}
			return
		}
		if !previewable(c) {
			c.Args = cobra.ArbitraryArgs // refuse with this message, not an argument-count one
			c.Run = nil
			c.RunE = func(c *cobra.Command, _ []string) error {
				return xerr.Usagef("xcli preview: %q has no request to preview (it reads or changes only local data); run it without preview", strings.TrimPrefix(c.CommandPath(), c.Root().Name()+" "))
			}
			return
		}
		run, runE := c.Run, c.RunE
		c.Run = nil
		c.RunE = func(c *cobra.Command, args []string) error {
			if err := checkPreviewFlags(c, a); err != nil {
				return err
			}
			if runE != nil {
				return runE(c, args)
			}
			run(c, args)
			return nil
		}
	}
	walk(root)
}

// checkPreviewFlags refuses flags that ask to send, then forces the dry run
// on (after all flag parsing, so nothing later on the line can undo it).
// A no-op outside preview mode.
func checkPreviewFlags(c *cobra.Command, a *app.App) error {
	if !a.Previewing() {
		return nil
	}
	if f := c.Flags().Lookup("yes"); f != nil && f.Changed && f.Value.String() != "false" {
		return xerr.Usagef("xcli preview never sends a request: --yes is not allowed (run the command without preview to send it)")
	}
	if f := c.Flags().Lookup("dry-run"); f != nil && f.Changed && f.Value.String() != "true" {
		return xerr.Usagef("xcli preview never sends a request: --dry-run=%s is not allowed", f.Value.String())
	}
	a.ForcePreview()
	return nil
}

func previewable(c *cobra.Command) bool {
	return c.Annotations[app.PreviewAnnotation] == "true"
}

// hasPreviewable reports whether c or a command under it is previewable.
func hasPreviewable(c *cobra.Command) bool {
	if previewable(c) {
		return true
	}
	for _, sub := range c.Commands() {
		if hasPreviewable(sub) {
			return true
		}
	}
	return false
}

// markPreviewable sets app.PreviewAnnotation on c unless c already says
// otherwise.
func markPreviewable(c *cobra.Command) {
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	if _, ok := c.Annotations[app.PreviewAnnotation]; !ok {
		c.Annotations[app.PreviewAnnotation] = "true"
	}
}

// refusingTransport fails every HTTP request (spec downloads, OAuth token
// exchanges) made while previewing.
type refusingTransport struct{}

func (refusingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, app.PreviewRefusal(fmt.Sprintf("sends a request (%s %s)", r.Method, r.URL.Redacted()))
}
