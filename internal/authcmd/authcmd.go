// Package authcmd implements `xcli auth status|setup|bearer|login|logout`.
// It depends only on auth, xapi, xerr and cobra; the CLI wires it in via
// New(Deps).
package authcmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// Deps are the CLI's services, injected so this package needs nothing from
// the cmd/app layer.
type Deps struct {
	Store    func() (auth.Store, error)
	Client   func() (xapi.Requester, error)
	Security func() (authorizeURL, tokenURL string, scopes []string) // from the spec; may return zero values
	// Operation looks an operation up in the spec by any name the registry
	// accepts (operationId, camelCase, kebab-case). nil = no spec available.
	Operation func(name string) (*OperationInfo, error)
	Out       io.Writer
	ErrOut    io.Writer
	JSON      func() bool
	// Yes reports the global --yes flag (required by `auth logout`).
	Yes func() bool
	// BeforeCredentialChange invalidates cached identity before an explicit
	// change, including changes that may fail partway through.
	BeforeCredentialChange func() error
}

// OperationInfo is what auth needs to know about a spec operation.
type OperationInfo struct {
	ID, Method, Path string
	Schemes          []xapi.Scheme
	Scopes           []string
}

var (
	errNoTTY    = errors.New("no terminal")
	errCanceled = errors.New("canceled")
)

// Test hooks.
var (
	// promptGUI asks for a secret in a native hidden dialog; nil when the
	// platform has none.
	promptGUI = osascriptPrompt
	// promptTerminal reads a secret from the terminal without echo.
	promptTerminal = terminalPrompt
	// openBrowser opens a URL in the user's browser.
	openBrowser = systemOpen
	// loginTimeout bounds the wait for the browser callback.
	loginTimeout = 5 * time.Minute
	// stdinFile is the terminal used by promptTerminal.
	stdinFile = os.Stdin
	// guiAvailable reports whether native dialogs can be shown.
	guiAvailable = func() bool {
		if runtime.GOOS != "darwin" {
			return false
		}
		_, err := exec.LookPath("osascript")
		return err == nil
	}
	// stdinIsTerminal reports whether hidden terminal input is possible.
	stdinIsTerminal = func() bool { return isTerminal(stdinFile) }
)

func (d Deps) out() io.Writer {
	if d.Out != nil {
		return d.Out
	}
	return os.Stdout
}

func (d Deps) errOut() io.Writer {
	if d.ErrOut != nil {
		return d.ErrOut
	}
	return os.Stderr
}

func (d Deps) json() bool { return d.JSON != nil && d.JSON() }

func (d Deps) store() (auth.Store, error) {
	if d.Store == nil {
		return auth.NewStore()
	}
	return d.Store()
}

func (d Deps) emit(v any, text string) error {
	if d.json() {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(d.out(), string(b))
		return err
	}
	_, err := fmt.Fprint(d.out(), text)
	return err
}

func dryRun(cmd *cobra.Command) bool {
	dry, _ := cmd.Flags().GetBool("dry-run")
	return dry
}

// Use fixed descriptions only. No prompts, credential reads or login flow
// are needed to describe a change.
func (d Deps) preview(cmd *cobra.Command, action string) error {
	return d.emit(map[string]any{
		"dry_run": true, "command": "auth " + cmd.Name(), "action": action,
	}, "Would "+action+".\n")
}

// New returns the `auth` command.
func New(d Deps) *cobra.Command {
	if d.BeforeCredentialChange == nil {
		d.BeforeCredentialChange = func() error { return nil }
	}
	root := &cobra.Command{
		Use:   "auth",
		Short: "Manage X API credentials (OAuth 1.0a, OAuth 2.0, app-only bearer)",
		Long: `Manage the credentials xcli uses.

  oauth1  OAuth 1.0a user context: four keys from developer.x.com (xcli auth setup)
  oauth2  OAuth 2.0 user context, granted in small pieces as features need
          them (xcli auth login --for bookmarks, then --add for more)
  bearer  app-only bearer token (xcli auth bearer)

Credentials live in the OS keychain (service "x-api"), or in
$XCLI_HOME/credentials.json when no keychain is available; X_* environment
variables override both. XCLI_CRED_BACKEND=auto|keyring|file|env selects the
backend.

For setup, login, bearer and logout, --dry-run previews the change and exits
0 without sending requests or changing credentials.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	root.AddCommand(statusCmd(d), setupCmd(d), bearerCmd(d), loginCmd(d), scopesCmd(d), checkCmd(d), logoutCmd(d))
	return root
}

// ---------------------------------------------------------------- status

type schemeStatus struct {
	Configured bool `json:"configured"`
	// Unknown: some values could not be read (keychain approval needed).
	Unknown bool   `json:"unknown,omitempty"`
	Source  string `json:"source,omitempty"`
	// oauth1
	Missing []string `json:"missing,omitempty"`
	// oauth2
	ClientID         bool                `json:"client_id_configured,omitempty"`
	ScopesByResource map[string][]string `json:"scopes_by_resource,omitempty"`
	Presets          []string            `json:"presets,omitempty"`
	Confidential     bool                `json:"confidential_client,omitempty"`
	Scopes           []string            `json:"scopes,omitempty"`
	ExpiresAt        string              `json:"expires_at,omitempty"`
	Expired          *bool               `json:"expired,omitempty"`
	Refreshable      *bool               `json:"refreshable,omitempty"`
	// bearer
	Derivable *bool  `json:"derivable,omitempty"`
	Fix       string `json:"fix,omitempty"`
}

type statusReport struct {
	Backend string `json:"backend"`
	// Keyring is set when a keyring read failed (e.g. "locked: approval
	// needed", "unavailable: no UI possible ..."); Fix/Warning say what to do.
	Keyring string                  `json:"keyring,omitempty"`
	Fix     string                  `json:"fix,omitempty"`
	Warning string                  `json:"warning,omitempty"`
	Schemes map[string]schemeStatus `json:"schemes"`
}

func boolp(b bool) *bool { return &b }

func statusCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show which auth schemes are configured (no network, no secret values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := d.store()
			if err != nil {
				return err
			}
			rep, err := buildStatus(st, time.Now())
			if err != nil {
				return err
			}
			return d.emit(rep, formatStatus(rep))
		},
	}
}

func buildStatus(st auth.Store, now time.Time) (*statusReport, error) {
	rep := &statusReport{Backend: st.Backend(), Schemes: map[string]schemeStatus{}}
	// get reads a key; a keychain that is waiting for approval is recorded
	// on the report (unknown=true) instead of failing the whole command.
	get := func(key string) (string, bool, error) {
		v, err := st.Get(key)
		if err != nil {
			if auth.IsKeyringUnreadable(err) {
				if rep.Keyring == "" {
					rep.Keyring, rep.Fix, rep.Warning = "unreadable", auth.KeyringBypassFix, err.Error()
					if e, ok := xerr.As(err); ok {
						if v, ok := e.Details["keychain"].(string); ok {
							rep.Keyring = v
						}
						if v, ok := e.Details["fix"].(string); ok {
							rep.Fix = v
						}
					}
				}
				return "", true, nil
			}
			return "", false, err
		}
		return v, false, nil
	}

	// oauth1
	var o1 schemeStatus
	sources := map[string]bool{}
	for _, k := range auth.OAuth1Keys {
		v, unknown, err := get(k)
		if err != nil {
			return nil, err
		}
		if unknown {
			o1.Unknown = true
			continue
		}
		if v == "" {
			o1.Missing = append(o1.Missing, k)
			continue
		}
		sources[st.Source(k)] = true
	}
	o1.Configured = len(o1.Missing) == 0 && !o1.Unknown
	o1.Source = joinSources(sources)
	switch {
	case o1.Unknown:
		o1.Fix = rep.Fix
	case !o1.Configured:
		o1.Fix = "xcli auth setup"
	}
	rep.Schemes["oauth1"] = o1

	// oauth2
	var o2 schemeStatus
	id, u1, err := get(auth.KeyOAuth2ClientID)
	if err != nil {
		return nil, err
	}
	secret, u2, err := get(auth.KeyOAuth2ClientSecret)
	if err != nil {
		return nil, err
	}
	_, u3, err := get(auth.KeyOAuth2Token)
	if err != nil {
		return nil, err
	}
	o2.Unknown = u1 || u2 || u3
	o2.ClientID, o2.Confidential = id != "", secret != ""
	var tok *auth.OAuth2Token
	if !u3 {
		tok, err = auth.LoadOAuth2Token(st)
		if err != nil {
			o2.Fix = "xcli auth logout --oauth2 && xcli auth login"
		}
	}
	switch {
	case tok != nil:
		o2.Configured = true
		o2.Source = st.Source(auth.KeyOAuth2Token)
		o2.Scopes = tok.Scope
		o2.ScopesByResource = auth.GroupScopes(tok.Scope)
		o2.Presets = auth.CoveredPresets(tok.Scope)
		if o2.Presets == nil {
			o2.Presets = []string{}
		}
		if tok.ExpiresAt != 0 {
			o2.ExpiresAt = time.Unix(tok.ExpiresAt, 0).UTC().Format(time.RFC3339)
			o2.Expired = boolp(tok.Expired(now))
		}
		o2.Refreshable = boolp(tok.RefreshToken != "" && id != "")
	case o2.Fix != "":
	case u3:
		o2.Fix = rep.Fix
	case id == "":
		o2.Fix = "xcli auth login --client-id <CLIENT_ID>"
	default:
		o2.Fix = "xcli auth login"
	}
	rep.Schemes["oauth2"] = o2

	// bearer
	var b schemeStatus
	bt, ub, err := get(auth.KeyBearerToken)
	if err != nil {
		return nil, err
	}
	k, uk, _ := get(auth.KeyAPIKey)
	s, us, _ := get(auth.KeyAPISecret)
	derivable := k != "" && s != ""
	b.Derivable = boolp(derivable)
	switch {
	case bt != "":
		b.Configured, b.Source = true, st.Source(auth.KeyBearerToken)
	case derivable:
		b.Configured, b.Source = true, "derived from api_key/api_secret on first use"
	case ub || uk || us:
		b.Unknown, b.Fix = true, rep.Fix
	default:
		b.Fix = "xcli auth bearer --token-stdin"
	}
	rep.Schemes["bearer"] = b
	return rep, nil
}

func formatGrouped(g map[string][]string) string {
	keys := make([]string, 0, len(g))
	for k := range g {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "(" + strings.Join(g[k], ",") + ")"
	}
	return strings.Join(parts, " ")
}

func joinSources(m map[string]bool) string {
	var out []string
	for s := range m {
		if s != "" {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "+")
}

func formatStatus(r *statusReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "credential backend: %s\n", r.Backend)
	if r.Keyring != "" {
		fmt.Fprintf(&b, "keyring: %s\n%s\n", r.Keyring, r.Warning)
	}
	yes := func(st schemeStatus) string {
		switch {
		case st.Configured:
			return "configured"
		case st.Unknown:
			return "unknown (keyring unreadable, see above)"
		}
		return "not configured"
	}
	o1 := r.Schemes["oauth1"]
	fmt.Fprintf(&b, "oauth1  %s", yes(o1))
	if o1.Source != "" {
		fmt.Fprintf(&b, " (source: %s)", o1.Source)
	}
	if len(o1.Missing) > 0 && len(o1.Missing) < 4 {
		fmt.Fprintf(&b, "; missing %s", strings.Join(o1.Missing, ", "))
	}
	if o1.Fix != "" {
		fmt.Fprintf(&b, "; run `%s`", o1.Fix)
	}
	b.WriteString("\n")
	o2 := r.Schemes["oauth2"]
	fmt.Fprintf(&b, "oauth2  %s", yes(o2))
	if o2.Source != "" {
		fmt.Fprintf(&b, " (source: %s)", o2.Source)
	}
	if o2.Configured {
		if o2.ExpiresAt != "" {
			state := "valid until"
			if o2.Expired != nil && *o2.Expired {
				state = "expired at"
			}
			fmt.Fprintf(&b, "; access token %s %s", state, o2.ExpiresAt)
		}
		if o2.Refreshable != nil {
			fmt.Fprintf(&b, "; refreshable: %t", *o2.Refreshable)
		}
		fmt.Fprintf(&b, "\n        scopes: %s", formatGrouped(o2.ScopesByResource))
		if len(o2.Presets) > 0 {
			fmt.Fprintf(&b, "\n        presets covered: %s", strings.Join(o2.Presets, ", "))
		}
	}
	if o2.Fix != "" {
		fmt.Fprintf(&b, "; run `%s`", o2.Fix)
	}
	b.WriteString("\n")
	bs := r.Schemes["bearer"]
	fmt.Fprintf(&b, "bearer  %s", yes(bs))
	if bs.Source != "" {
		fmt.Fprintf(&b, " (source: %s)", bs.Source)
	}
	if bs.Fix != "" {
		fmt.Fprintf(&b, "; run `%s`", bs.Fix)
	}
	b.WriteString("\n")
	return b.String()
}

// ---------------------------------------------------------------- setup

var setupLabels = map[string]string{
	auth.KeyAPIKey:            "Consumer Key (API Key):",
	auth.KeyAPISecret:         "Consumer Secret (API Key Secret):",
	auth.KeyAccessToken:       "Access Token:",
	auth.KeyAccessTokenSecret: "Access Token Secret:",
}

func setupCmd(d Deps) *cobra.Command {
	var fromEnv bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Store the four OAuth 1.0a keys (hidden prompts; values never appear in argv or output)",
		Long: `Store the OAuth 1.0a user-context keys from developer.x.com > your app >
Keys and tokens: Consumer Key + Secret, and an Access Token + Secret with
Read and Write permission.

On macOS the values are asked for in native hidden dialogs, so they never pass
through a terminal transcript or an agent's conversation. Elsewhere they are
read from the terminal without echo. --from-env copies X_API_KEY,
X_API_SECRET, X_ACCESS_TOKEN and X_ACCESS_TOKEN_SECRET instead.

--dry-run describes the change and exits 0 without prompting or storing keys.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRun(cmd) {
				if fromEnv {
					return d.preview(cmd, "copy the four OAuth 1.0a keys from the environment into the credential store")
				}
				return d.preview(cmd, "prompt for and store the four OAuth 1.0a keys")
			}
			st, err := d.store()
			if err != nil {
				return err
			}
			vals := map[string]string{}
			if fromEnv {
				var missing []string
				for _, k := range auth.OAuth1Keys {
					v := strings.TrimSpace(os.Getenv(auth.EnvVars[k]))
					if v == "" {
						missing = append(missing, auth.EnvVars[k])
					}
					vals[k] = v
				}
				if len(missing) > 0 {
					return xerr.Usagef("--from-env needs all four variables; missing: %s", strings.Join(missing, ", "))
				}
			} else {
				prompt, how, err := choosePrompt()
				if err != nil {
					return err
				}
				fmt.Fprintf(d.errOut(), "Enter the OAuth 1.0a keys from developer.x.com > your app > Keys and tokens (%s).\n", how)
				for _, k := range auth.OAuth1Keys {
					v, err := prompt(setupLabels[k])
					if err != nil {
						return err
					}
					v = strings.TrimSpace(v)
					if v == "" {
						return xerr.Usagef("setup canceled: %s was empty; nothing was stored", strings.TrimSuffix(setupLabels[k], ":"))
					}
					vals[k] = v
				}
			}
			if err := d.BeforeCredentialChange(); err != nil {
				return err
			}
			for _, k := range auth.OAuth1Keys {
				if err := st.Set(k, vals[k]); err != nil {
					return err
				}
			}
			res := map[string]any{"stored": auth.OAuth1Keys, "scheme": "oauth1", "backend": st.Backend()}
			return d.emit(res, fmt.Sprintf("Stored OAuth 1.0a credentials (%s backend). Check with `xcli auth status`.\n", st.Backend()))
		},
	}
	cmd.Flags().BoolVar(&fromEnv, "from-env", false, "copy the X_API_KEY, X_API_SECRET, X_ACCESS_TOKEN, X_ACCESS_TOKEN_SECRET environment variables into the store")
	return cmd
}

// choosePrompt picks native dialogs on macOS, else a no-echo terminal.
func choosePrompt() (func(string) (string, error), string, error) {
	if promptGUI != nil && guiAvailable() {
		return func(label string) (string, error) {
			v, err := promptGUI(label)
			switch {
			case err == nil:
				return v, nil
			case errors.Is(err, errCanceled):
				return "", xerr.Usagef("setup canceled; nothing was stored")
			case promptTerminal != nil && stdinIsTerminal():
				// No GUI session (e.g. over ssh): fall back to the terminal.
				return promptTerminal(label)
			}
			return "", xerr.Usagef("could not show the macOS dialog (no GUI session?) and there is no terminal; export the X_* variables and run `xcli auth setup --from-env`")
		}, "macOS dialogs", nil
	}
	if promptTerminal == nil || !stdinIsTerminal() {
		return nil, "", xerr.Usagef("no terminal to read the keys from without echo; run `xcli auth setup` in an interactive terminal, or export X_API_KEY, X_API_SECRET, X_ACCESS_TOKEN, X_ACCESS_TOKEN_SECRET and run `xcli auth setup --from-env`")
	}
	return promptTerminal, "input is hidden", nil
}

// osascriptPrompt shows a hidden-answer dialog. The label is a fixed
// string; the secret comes back on stdout and never appears in argv.
func osascriptPrompt(label string) (string, error) {
	script := fmt.Sprintf(`display dialog %q with title "xcli: X API setup" default answer "" with hidden answer`, label)
	out, err := exec.Command("osascript", "-e", script, "-e", "text returned of result").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.Contains(string(ee.Stderr), "-128") {
			return "", errCanceled
		}
		return "", fmt.Errorf("no dialog could be shown")
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

var termReader *bufio.Reader

func terminalPrompt(label string) (string, error) {
	if !isTerminal(stdinFile) {
		return "", errNoTTY
	}
	if termReader == nil {
		termReader = bufio.NewReader(stdinFile)
	}
	fmt.Fprint(os.Stderr, label+" ")
	v, err := readHiddenLine(stdinFile, termReader)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", xerr.Usagef("reading from the terminal failed; nothing was stored")
	}
	return v, nil
}

// ---------------------------------------------------------------- bearer

func bearerCmd(d Deps) *cobra.Command {
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "bearer",
		Short: "Derive (default) or store an app-only bearer token",
		Long: `Without flags, derive an app-only bearer token from the stored Consumer
Key/Secret (POST /oauth2/token, client_credentials) and store it.
With --token-stdin, read the token (developer.x.com > your app > Bearer
Token) from standard input and store it, e.g.
  pbpaste | xcli auth bearer --token-stdin

--dry-run describes the change and exits 0 without reading stdin, requesting
a token or storing one.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRun(cmd) {
				if fromStdin {
					return d.preview(cmd, "read an app-only bearer token from stdin and store it")
				}
				return d.preview(cmd, "derive and store an app-only bearer token")
			}
			st, err := d.store()
			if err != nil {
				return err
			}
			var tok, how string
			if fromStdin {
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil && !errors.Is(err, io.EOF) {
					return xerr.Usagef("reading the token from stdin failed")
				}
				tok = strings.TrimSpace(line)
				if tok == "" {
					return xerr.Usagef("no token on stdin; pipe it in, e.g. `pbpaste | xcli auth bearer --token-stdin`")
				}
				how = "from stdin"
			} else {
				k, err := st.Get(auth.KeyAPIKey)
				if err != nil {
					return err
				}
				s, err := st.Get(auth.KeyAPISecret)
				if err != nil {
					return err
				}
				if k == "" || s == "" {
					return xerr.Authf("deriving a bearer token needs the Consumer Key and Secret; run `xcli auth setup` first, or store a token with `xcli auth bearer --token-stdin`")
				}
				if d.Client == nil {
					return xerr.Authf("no HTTP client available")
				}
				c, err := d.Client()
				if err != nil {
					return err
				}
				form, basic := auth.BearerTokenForm(k, s)
				resp, err := c.Do(cmd.Context(), &xapi.Request{
					Method:  "POST",
					Path:    auth.BearerTokenPath,
					Form:    form,
					Headers: map[string]string{"Authorization": basic},
					Auth:    xapi.None,
				})
				if err != nil {
					if e, ok := xerr.As(err); ok && e.Kind == xerr.KindAPI {
						e.Kind = xerr.KindAuth
						e.Message = "deriving an app-only bearer token failed: " + e.Message
					}
					return err
				}
				if tok, err = auth.ParseBearerResponse(resp.Body); err != nil {
					return err
				}
				how = "derived from the Consumer Key/Secret"
			}
			if err := d.BeforeCredentialChange(); err != nil {
				return err
			}
			if err := st.Set(auth.KeyBearerToken, tok); err != nil {
				return err
			}
			res := map[string]any{"stored": []string{auth.KeyBearerToken}, "scheme": "bearer", "backend": st.Backend()}
			return d.emit(res, fmt.Sprintf("Stored the app-only bearer token (%s; %s backend).\n", how, st.Backend()))
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "token-stdin", false, "read the bearer token from standard input instead of deriving it")
	return cmd
}

// revokeOAuth2 revokes the stored token (refresh token first, which ends
// the grant, then the access token). Failures are reported, not fatal.
func revokeOAuth2(ctx context.Context, d Deps, st auth.Store) (bool, string) {
	tok, err := auth.LoadOAuth2Token(st)
	if err != nil {
		return false, "not revoked at X (the stored token could not be read: " + err.Error() + ")"
	}
	if tok == nil {
		return false, ""
	}
	id, err := st.Get(auth.KeyOAuth2ClientID)
	if err != nil {
		return false, "not revoked at X (the client ID could not be read: " + err.Error() + "); the token was deleted locally"
	}
	secret, err := st.Get(auth.KeyOAuth2ClientSecret)
	if err != nil {
		return false, "not revoked at X (the client secret could not be read); the token was deleted locally"
	}
	if id == "" {
		return false, "not revoked at X (no client ID stored); the token was deleted locally"
	}
	if d.Client == nil {
		return false, "not revoked at X (no HTTP client); the token was deleted locally"
	}
	c, err := d.Client()
	if err != nil {
		return false, "not revoked at X: " + err.Error()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	type target struct{ token, hint string }
	var targets []target
	if tok.RefreshToken != "" {
		targets = append(targets, target{tok.RefreshToken, "refresh_token"})
	}
	if tok.AccessToken != "" {
		targets = append(targets, target{tok.AccessToken, "access_token"})
	}
	ok := true
	var firstErr string
	for _, t := range targets {
		form, basic := auth.RevokeForm(id, secret, t.token, t.hint)
		req := &xapi.Request{Method: "POST", Path: auth.RevokePath, Form: form, Auth: xapi.None}
		if basic != "" {
			req.Headers = map[string]string{"Authorization": basic}
		}
		if _, err := c.Do(ctx, req); err != nil {
			ok = false
			if firstErr == "" {
				firstErr = err.Error()
			}
		}
	}
	if !ok {
		return false, "revoking at X failed (" + firstErr + "); the token was deleted locally"
	}
	return true, ""
}
