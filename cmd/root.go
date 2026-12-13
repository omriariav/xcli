// Package cmd is xcli's command tree: the root with its persistent flags,
// the built-in commands (version, ops, describe, call, api, spec, auth),
// one command per OpenAPI operation grouped by tag, and the curated
// commands registered by phase-2 packages.
package cmd

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// Command group ids shown in the root help.
const (
	groupCore    = "core"
	groupCurated = "curated"
	groupAPI     = "api"
)

// builtinNames are the top-level commands cmd defines itself.
var builtinNames = []string{"ops", "describe", "call", "api", "auth", "spec", "version", "preview", "guard", "help", "completion"}

// knownGroups are the generated group names of the embedded spec. They are
// fixed here (a test keeps them equal to the embedded registry's groups)
// so the curated-name clash check needs no spec parsing at startup.
var knownGroups = []string{
	"account", "account-activity", "activity", "articles", "bots", "broadcasts",
	"calls", "chat", "communities", "community-notes", "compliance", "connections",
	"direct-messages", "general", "lists", "media", "news", "posts", "spaces",
	"stream", "trends", "usage", "users", "webhooks",
}

// deps are the factories behind the App and the commands; tests replace
// them.
type deps struct {
	newClient    func(a *app.App) (xapi.Requester, error)
	newStore     func() (auth.Store, error)
	loadRegistry func() (*spec.Registry, error)
	authCommand  func(a *app.App) *cobra.Command
	specURL      string
	httpClient   *http.Client
}

func defaultDeps() deps {
	return deps{
		newClient: func(a *app.App) (xapi.Requester, error) {
			st, err := a.Store()
			if err != nil {
				return nil, err
			}
			return client.New(st,
				client.WithVersion(Version),
				client.WithErrOut(a.ErrOut),
				client.WithVerbose(a.Opts.Verbose),
			), nil
		},
		newStore:     auth.NewStore,
		loadRegistry: spec.Load,
		authCommand:  newAuthCommand,
		specURL:      spec.SpecURL,
		httpClient:   &http.Client{},
	}
}

// Execute runs xcli with the process's arguments and exits with the code
// of the outcome.
func Execute() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, defaultDeps(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
	return nil
}

// run builds the command tree and executes args. It returns the exit code;
// every error has already been printed to stderr as one line of JSON.
func run(ctx context.Context, d deps, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// The PreToolUse hook runs before every shell command: answer it before
	// building anything (no registry, store, client or state).
	if len(args) == 2 && args[0] == "guard" && args[1] == "claude-code" {
		return guardClaudeCode(stdin, stdout)
	}
	a := &app.App{Out: stdout, ErrOut: stderr, In: stdin, NewStore: d.newStore, LoadRegistry: d.loadRegistry}
	a.NewClient = func() (xapi.Requester, error) { return d.newClient(a) }
	root := newRoot(a, d)
	if needsGroups(root, args) {
		reg, err := a.Registry()
		if err != nil {
			return report(stderr, err)
		}
		addGroups(root, a, reg)
	}
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	return report(stderr, root.ExecuteContext(ctx))
}

// report prints err (if any) and returns its exit code. A dry run that
// stopped before sending is a success.
func report(w io.Writer, err error) int {
	if err == nil || errors.Is(err, app.ErrDryRun) {
		return 0
	}
	if _, ok := xerr.As(err); !ok {
		if isCobraUsageError(err) {
			err = &xerr.Error{Kind: xerr.KindUsage, Message: oneLine(err.Error()), Err: err}
		}
	}
	printer.Error(w, err)
	return xerr.ExitCode(err)
}

var cobraUsagePrefixes = []string{
	"unknown command ",
	"unknown flag: ",
	"unknown shorthand flag: ",
	"flag needs an argument: ",
	"invalid argument ",
	"required flag(s) ",
	"accepts ",
	"requires at least ",
	"requires at most ",
	"invalid choice",
	"if any flags in the group ",
	"bad flag syntax: ",
}

func isCobraUsageError(err error) bool {
	msg := err.Error()
	for _, p := range cobraUsagePrefixes {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}
	return false
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func newRoot(a *app.App, d deps) *cobra.Command {
	root := &cobra.Command{
		Use:   "xcli",
		Short: "Unofficial command-line client for the X API v2",
		Long: `xcli is an unofficial command-line client for the X API v2.
Built by Omri Ariav (https://github.com/omriariav/xcli).
Not affiliated with, endorsed by or supported by X Corp.

Every operation in X's OpenAPI spec is a command: "xcli <group> <command>"
or "xcli call <operationId>". Find them with "xcli ops --search TEXT" and
read one with "xcli describe <operationId>". Requests that change data
(any method but GET) are only sent with --yes; --dry-run prints any
request without sending it, and "xcli preview <command>" does the same
with a guarantee: it never sends and never writes anything.

Results go to stdout as JSON; errors go to stderr as one line of JSON, and
the exit code says what failed: 1 error, 2 usage, 3 confirmation required,
4 auth, 5 API, 6 rate limit, 7 network.`,
		Version:       versionString(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetVersionTemplate("xcli {{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &xerr.Error{Kind: xerr.KindUsage, Message: oneLine(err.Error()), Err: err}
	})
	pf := root.PersistentFlags()
	pf.BoolVar(&a.Opts.JSON, "json", false, "print raw JSON instead of markdown (curated commands)")
	pf.Var(&schemeFlag{a: a}, "auth", "auth scheme: auto, oauth1, oauth2, bearer or none")
	pf.BoolVar(&a.Opts.DryRun, "dry-run", false, "print the request instead of sending it (no network I/O)")
	pf.BoolVar(&a.Opts.Yes, "yes", false, "send requests that change data (any method but GET)")
	pf.BoolVar(&a.Opts.Wait, "wait", false, "on a rate limit, wait for the reset (up to 15 minutes) and retry once")
	pf.BoolVar(&a.Opts.Verbose, "verbose", false, "log requests to stderr (no secrets)")

	root.AddGroup(
		&cobra.Group{ID: groupCore, Title: "Core commands:"},
		&cobra.Group{ID: groupAPI, Title: "API operation groups (one command per operation):"},
	)
	root.SetHelpCommandGroupID(groupCore)
	root.SetCompletionCommandGroupID(groupCore)

	for _, c := range []*cobra.Command{
		newVersionCommand(a),
		newOpsCommand(a),
		newDescribeCommand(a),
		newCallCommand(a),
		newAPICommand(a),
		newSpecCommand(a, d),
		newPreviewCommand(d),
		newGuardCommand(),
	} {
		c.GroupID = groupCore
		root.AddCommand(c)
	}
	if d.authCommand != nil {
		ac := d.authCommand(a)
		ac.GroupID = groupCore
		root.AddCommand(ac)
	}
	if addCurated(root, a) > 0 {
		root.AddGroup(&cobra.Group{ID: groupCurated, Title: "Everyday commands:"})
	}
	// The help command is created now (not lazily at execution; it needs
	// the subcommands above) so it can be marked previewable: `xcli preview
	// help post` just prints help.
	root.InitDefaultHelpCmd()
	for _, c := range root.Commands() {
		if c.Name() == "help" {
			markPreviewable(c)
		}
	}
	return root
}

// schemeFlag binds --auth to App.Opts.Auth with validation.
type schemeFlag struct{ a *app.App }

func (s *schemeFlag) String() string {
	if s.a == nil || s.a.Opts.Auth == "" {
		return string(xapi.Auto)
	}
	return string(s.a.Opts.Auth)
}

func (s *schemeFlag) Set(v string) error {
	sc, err := app.ParseScheme(v)
	if err != nil {
		return err
	}
	s.a.Opts.Auth = sc
	return nil
}

func (s *schemeFlag) Type() string { return "scheme" }

// needsGroups reports whether the command line may address a generated
// group, so the registry must be loaded and the groups added. It is false
// for --version and for the built-in and curated commands that do not
// need them, which keeps their startup free of spec parsing.
func needsGroups(root *cobra.Command, args []string) bool {
	first := firstPositional(args)
	if first == "" {
		for _, a := range args {
			if a == "--version" || a == "-v" {
				return false
			}
		}
		return true
	}
	switch first {
	case "help", "completion", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return true
	}
	for _, c := range root.Commands() {
		if c.Name() == first || c.HasAlias(first) {
			return false
		}
	}
	return true
}

// firstPositional returns the first argument that is not a persistent
// flag or a persistent flag's value, or "" if a non-persistent flag comes
// first or there is none.
func firstPositional(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return a
		}
		name := strings.TrimLeft(a, "-")
		if j := strings.IndexByte(name, '='); j >= 0 {
			continue
		}
		if name == "auth" {
			i++ // its value
		}
	}
	return ""
}
