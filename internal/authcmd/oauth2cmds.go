package authcmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// ---------------------------------------------------------------- login

type scopeRequest struct {
	scopes, forNames   string
	add, readonly      bool
	noRefresh          bool
	specScopes         []string
	existing           []string // granted scopes of the stored token (for --add)
	existingKnown      bool
	explicitSelections bool
}

// selectScopes computes the scopes a login asks for.
func selectScopes(d Deps, r *scopeRequest) ([]string, error) {
	var want []string
	if strings.TrimSpace(r.scopes) != "" {
		s, err := parseScopes(r.scopes, r.specScopes)
		if err != nil {
			return nil, err
		}
		want = append(want, s...)
		r.explicitSelections = true
	}
	if strings.TrimSpace(r.forNames) != "" {
		for _, name := range splitList(r.forNames) {
			s, err := scopesFor(d, name)
			if err != nil {
				return nil, err
			}
			want = append(want, s...)
		}
		r.explicitSelections = true
	}
	if !r.explicitSelections {
		want = append(want, auth.MinimalScopes...)
	}
	if r.readonly {
		want = auth.ReadOnlyScopes(want)
		if len(auth.MissingFrom(want, []string{auth.OfflineAccess})) == 0 {
			return nil, xerr.Usagef("--readonly left no scopes to request (the selection has only write scopes)")
		}
	}
	if r.add {
		want = append(want, r.existing...)
	}
	out := auth.UnionScopes(want)
	if r.noRefresh {
		var keep []string
		for _, s := range out {
			if s != auth.OfflineAccess {
				keep = append(keep, s)
			}
		}
		out = keep
	} else {
		out = auth.UnionScopes(out, []string{auth.OfflineAccess})
	}
	return out, nil
}

// scopesFor resolves one --for name: a preset, else an operation.
func scopesFor(d Deps, name string) ([]string, error) {
	if p, ok := auth.ScopePresets[strings.ToLower(name)]; ok {
		return p, nil
	}
	if d.Operation == nil {
		return nil, xerr.Usagef("unknown preset %q (presets: %s); operation names need the API spec, which is not available", name, strings.Join(auth.PresetNames, ", "))
	}
	op, err := d.Operation(name)
	if err != nil {
		msg := err.Error()
		if e, ok := xerr.As(err); ok {
			msg = e.Message
		}
		return nil, xerr.Usagef("%q is neither a preset (%s) nor a known operation: %s", name, strings.Join(auth.PresetNames, ", "), msg)
	}
	if !containsScheme(op.Schemes, xapi.OAuth2) {
		return nil, xerr.Usagef("%s does not accept OAuth 2.0 (it accepts %s), so no OAuth 2.0 login is needed for it; see `xcli auth check %s`", op.ID, schemeList(op.Schemes), op.ID)
	}
	return op.Scopes, nil
}

func containsScheme(list []xapi.Scheme, s xapi.Scheme) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func schemeList(list []xapi.Scheme) string {
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, s := range list {
		parts[i] = string(s)
	}
	return strings.Join(parts, ", ")
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loginCmd(d Deps) *cobra.Command {
	var (
		clientID, scopes, forNames, authURL, tokenURL string
		port                                          int
		noBrowser, secretStdin, add, readonly, noRef  bool
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "OAuth 2.0 user login (PKCE), least privilege: ask only for what a feature needs",
		Long: fmt.Sprintf(`Authorize xcli with OAuth 2.0 (authorization code + PKCE, S256).

Most operations also accept OAuth 1.0a (xcli auth setup); OAuth 2.0 is only
needed for the few that do not (check with `+"`xcli auth check <operation>`"+`).
Grant access in small pieces:

  xcli auth login --client-id ID             minimal: %s (+ offline.access)
  xcli auth login --for bookmarks            a feature preset (see `+"`xcli auth scopes`"+`)
  xcli auth login --for createUsersBookmark  exactly what one operation needs
  xcli auth login --add --for likes          extend the current grant

Without --add a login REPLACES the current grant (scopes not requested again
are dropped). --add merges the new scopes with the granted ones and
re-authorizes for the union. --readonly keeps only *.read scopes of the
selection. offline.access (refresh token) is always requested unless
--no-refresh. --scopes a,b (or all) names scopes directly.

Needs the app's OAuth 2.0 Client ID and the callback URL
http://127.0.0.1:<port>/callback (default port %d) registered in the app's
"User authentication settings". The client ID is remembered; a confidential
client's secret can be stored with --client-secret-stdin or
X_OAUTH2_CLIENT_SECRET.

--dry-run describes the change and exits 0 without opening a browser,
starting a callback server, sending a request or storing credentials.`, strings.Join(auth.MinimalScopes, ", "), auth.DefaultLoginPort),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRun(cmd) {
				return d.preview(cmd, "request OAuth 2.0 authorization and store the granted credentials")
			}
			st, err := d.store()
			if err != nil {
				return err
			}
			if clientID == "" {
				if clientID, err = st.Get(auth.KeyOAuth2ClientID); err != nil {
					return err
				}
			}
			if clientID == "" {
				return xerr.Usagef("no OAuth 2.0 client ID: run `xcli auth login --client-id <CLIENT_ID>` (developer.x.com > your app > Keys and tokens > OAuth 2.0 Client ID)")
			}
			if secretStdin {
				line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
				if err != nil && !errors.Is(err, io.EOF) {
					return xerr.Usagef("reading the client secret from stdin failed")
				}
				s := strings.TrimSpace(line)
				if s == "" {
					return xerr.Usagef("--client-secret-stdin: no secret on stdin")
				}
				if err := d.BeforeCredentialChange(); err != nil {
					return err
				}
				if err := st.Set(auth.KeyOAuth2ClientSecret, s); err != nil {
					return err
				}
			}
			secret, err := st.Get(auth.KeyOAuth2ClientSecret)
			if err != nil {
				return err
			}
			var specToken string
			var specScopes []string
			if d.Security != nil {
				// The spec's authorize URL is deliberately ignored: it lists
				// api.x.com/2/oauth2/authorize, which answers 403 in a browser
				// (issue #1). The consent page lives at auth.DefaultAuthorizeURL.
				_, specToken, specScopes = d.Security()
			}
			authURL = firstNonEmpty(authURL, auth.DefaultAuthorizeURL)
			tokenURL = firstNonEmpty(tokenURL, specToken, auth.DefaultTokenURL)

			req := &scopeRequest{scopes: scopes, forNames: forNames, add: add, readonly: readonly, noRefresh: noRef, specScopes: specScopes}
			var prev *auth.OAuth2Token
			if add {
				if prev, err = auth.LoadOAuth2Token(st); err != nil {
					return err
				}
				switch {
				case prev == nil:
					fmt.Fprintln(d.errOut(), "note: --add: no OAuth 2.0 grant is stored yet, so this is a first login")
				case len(prev.Scope) == 0:
					fmt.Fprintln(d.errOut(), "note: --add: the stored grant does not record its scopes; only the requested scopes are asked for")
				default:
					req.existing, req.existingKnown = prev.Scope, true
				}
			}
			want, err := selectScopes(d, req)
			if err != nil {
				return err
			}
			if add && !req.explicitSelections {
				return xerr.Usagef("--add needs something to add: --for NAME or --scopes a,b")
			}
			msg := "Requesting OAuth 2.0 scopes: " + strings.Join(want, " ")
			if req.existingKnown {
				if added := auth.MissingFrom(want, req.existing); len(added) > 0 {
					msg += "\n(adds " + strings.Join(added, ", ") + " to the current grant)"
				} else {
					msg += "\n(the current grant already has all of these; re-authorizing anyway)"
				}
			} else if !add {
				if old, _ := auth.LoadOAuth2Token(st); old != nil {
					if lost := auth.MissingFrom(old.Scope, want); len(lost) > 0 {
						msg += "\n(replaces the current grant; these granted scopes will be dropped: " + strings.Join(lost, ", ") + "; use --add to keep them)"
					}
				}
			}
			if noRef {
				msg += "\nnote: --no-refresh: no refresh token; log in again when the access token expires (2 hours)"
			}
			fmt.Fprintln(d.errOut(), msg)

			opts := auth.LoginOptions{
				Config:  auth.OAuth2Config{ClientID: clientID, ClientSecret: secret, AuthURL: authURL, TokenURL: tokenURL, Scopes: want},
				Port:    port,
				Timeout: loginTimeout,
				Listening: func(redirect string) {
					fmt.Fprintf(d.errOut(), "Waiting for the authorization on %s (it must be registered as a callback URL in the app's settings).\n", redirect)
				},
				ShowURL: func(u string) {
					fmt.Fprintf(d.errOut(), "Open this URL in a browser to authorize xcli:\n%s\n", u)
				},
			}
			if !noBrowser {
				opts.OpenBrowser = openBrowser
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			tok, err := auth.Login(ctx, opts)
			if err != nil {
				return err
			}
			// Store what X granted (the token response), not what was asked.
			fromServer := len(tok.Scope) > 0
			if !fromServer {
				tok.Scope = want
				fmt.Fprintln(d.errOut(), "note: X did not return the granted scopes; recorded the requested ones")
			}
			res := map[string]any{"scheme": "oauth2", "scopes": tok.Scope, "scopes_from_server": fromServer,
				"refreshable": tok.RefreshToken != "", "presets": auth.CoveredPresets(tok.Scope)}
			if notGranted := auth.MissingFrom(want, tok.Scope); fromServer && len(notGranted) > 0 {
				res["not_granted"] = notGranted
				fmt.Fprintf(d.errOut(), "warning: X did not grant: %s\n", strings.Join(notGranted, ", "))
			}
			if req.existingKnown {
				if lost := auth.MissingFrom(req.existing, tok.Scope); len(lost) > 0 {
					res["lost"] = lost
					fmt.Fprintf(d.errOut(), "warning: the new grant no longer includes previously granted: %s\n", strings.Join(lost, ", "))
				}
				res["added"] = auth.MissingFrom(tok.Scope, req.existing)
			}
			if err := d.BeforeCredentialChange(); err != nil {
				return err
			}
			if err := st.Set(auth.KeyOAuth2ClientID, clientID); err != nil {
				return err
			}
			if err := auth.SaveOAuth2Token(st, tok); err != nil {
				return err
			}
			res["backend"] = st.Backend()
			text := fmt.Sprintf("Logged in with OAuth 2.0 (%s backend).\ngranted: %s\n", st.Backend(), strings.Join(tok.Scope, " "))
			if tok.ExpiresAt != 0 {
				exp := time.Unix(tok.ExpiresAt, 0).UTC().Format(time.RFC3339)
				res["expires_at"] = exp
				text += "access token expires " + exp + "\n"
			}
			return d.emit(res, text)
		},
	}
	f := cmd.Flags()
	f.StringVar(&clientID, "client-id", "", "OAuth 2.0 client ID (stored for later logins and token refresh)")
	f.StringVar(&forNames, "for", "", "grant what features or operations need: preset names (xcli auth scopes) or operationIds, comma-separated")
	f.StringVar(&scopes, "scopes", "", `comma-separated scopes, or "all" for every scope in the API spec`)
	f.BoolVar(&add, "add", false, "add to the current grant instead of replacing it (re-authorizes for the union)")
	f.BoolVar(&readonly, "readonly", false, "keep only the read scopes (*.read) of the selection")
	f.BoolVar(&noRef, "no-refresh", false, "do not request offline.access (no refresh token)")
	f.IntVar(&port, "port", auth.DefaultLoginPort, "loopback port for the callback http://127.0.0.1:<port>/callback")
	f.BoolVar(&noBrowser, "no-browser", false, "print the authorize URL instead of opening a browser")
	f.BoolVar(&secretStdin, "client-secret-stdin", false, "read a confidential client's secret from stdin and store it")
	f.StringVar(&authURL, "authorize-url", "", "override the authorize URL (default: "+auth.DefaultAuthorizeURL+")")
	f.StringVar(&tokenURL, "token-url", "", "override the token URL (default: from the API spec, else "+auth.DefaultTokenURL+")")
	_ = f.MarkHidden("authorize-url")
	_ = f.MarkHidden("token-url")
	return cmd
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseScopes parses --scopes: a comma list, or "all" (every spec scope).
// Names are checked against the spec when it is available.
func parseScopes(flag string, spec []string) ([]string, error) {
	flag = strings.TrimSpace(flag)
	if strings.EqualFold(flag, "all") {
		if len(spec) == 0 {
			return nil, xerr.Usagef("--scopes all: the API spec lists no OAuth 2.0 scopes; pass them explicitly")
		}
		return auth.UnionScopes(spec), nil
	}
	out := auth.UnionScopes(splitList(flag))
	if len(spec) > 0 {
		if bad := auth.MissingFrom(out, spec); len(bad) > 0 {
			return nil, xerr.Usagef("unknown OAuth 2.0 scope(s): %s (see `xcli auth scopes`)", strings.Join(bad, ", "))
		}
	}
	return out, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func systemOpen(u string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", u)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		c = exec.Command("xdg-open", u)
	}
	return c.Start()
}

// ---------------------------------------------------------------- scopes

type presetView struct {
	Name    string   `json:"name"`
	Scopes  []string `json:"scopes"`
	Granted bool     `json:"granted"`
}

type scopeView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Granted     bool   `json:"granted"`
}

type scopesReport struct {
	Presets []presetView `json:"presets"`
	Scopes  []scopeView  `json:"scopes"`
	Granted []string     `json:"granted"`
	Note    string       `json:"note,omitempty"`
}

func scopesCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "scopes",
		Short: "List OAuth 2.0 presets and scopes, marking what is granted (no network)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rep := scopesReport{Granted: []string{}}
			if st, err := d.store(); err == nil {
				tok, terr := auth.LoadOAuth2Token(st)
				switch {
				case terr != nil:
					rep.Note = "granted scopes unknown: " + terr.Error()
				case tok != nil:
					rep.Granted = append(rep.Granted, tok.Scope...)
				}
			} else {
				rep.Note = "granted scopes unknown: " + err.Error()
			}
			var spec []string
			if d.Security != nil {
				_, _, spec = d.Security()
			}
			if len(spec) == 0 {
				for s := range auth.ScopeDescriptions {
					spec = append(spec, s)
				}
			}
			sort.Strings(spec)
			for _, p := range auth.PresetNames {
				sc := auth.ScopePresets[p]
				rep.Presets = append(rep.Presets, presetView{p, sc, len(auth.MissingFrom(sc, rep.Granted)) == 0 && len(rep.Granted) > 0})
			}
			for _, s := range spec {
				rep.Scopes = append(rep.Scopes, scopeView{s, auth.ScopeDescriptions[s], containsStr(rep.Granted, s)})
			}
			var b strings.Builder
			mark := func(ok bool) string {
				if ok {
					return "[x]"
				}
				return "[ ]"
			}
			b.WriteString("Presets (xcli auth login --for NAME; --add to extend the grant):\n")
			for _, p := range rep.Presets {
				fmt.Fprintf(&b, "  %s %-11s %s\n", mark(p.Granted), p.Name, strings.Join(p.Scopes, " "))
			}
			b.WriteString("\nScopes (xcli auth login --scopes a,b):\n")
			for _, s := range rep.Scopes {
				fmt.Fprintf(&b, "  %s %-21s %s\n", mark(s.Granted), s.Name, s.Description)
			}
			if rep.Note != "" {
				b.WriteString("\nnote: " + rep.Note + "\n")
			}
			return d.emit(rep, b.String())
		},
	}
}

// ---------------------------------------------------------------- check

type checkReport struct {
	Operation       string   `json:"operation"`
	Method          string   `json:"method,omitempty"`
	Path            string   `json:"path,omitempty"`
	AcceptedSchemes []string `json:"accepted_schemes"`
	Scopes          []string `json:"scopes"`
	Usable          bool     `json:"usable"`
	Scheme          string   `json:"scheme,omitempty"`
	MissingScopes   []string `json:"missing_scopes"`
	Fix             string   `json:"fix,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

func checkCmd(d Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "check <operation>",
		Short: "Say whether an operation can run with the stored credentials, and what to add if not (no network)",
		Long: `Check, without any network call, whether an operation can run now and with
which auth scheme. If it cannot, print what is missing and the one command
that adds it. Exit status is 0 either way; read "usable" (--json).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if d.Operation == nil {
				return xerr.Usagef("auth check needs the API spec, which is not available")
			}
			op, err := d.Operation(args[0])
			if err != nil {
				return err
			}
			if d.Client == nil {
				return xerr.Authf("no client available")
			}
			c, err := d.Client()
			if err != nil {
				return err
			}
			var scheme xapi.Scheme
			if r, ok := c.(xapi.OperationResolver); ok {
				scheme, err = r.ResolveSchemeFor(op.ID, op.Schemes, op.Scopes, xapi.Auto)
			} else {
				scheme, err = c.ResolveScheme(op.Schemes, op.Scopes, xapi.Auto)
			}
			rep := checkReport{Operation: op.ID, Method: op.Method, Path: op.Path, AcceptedSchemes: []string{},
				Scopes: append([]string{}, op.Scopes...), MissingScopes: []string{}}
			for _, s := range op.Schemes {
				rep.AcceptedSchemes = append(rep.AcceptedSchemes, string(s))
			}
			if err == nil {
				rep.Usable, rep.Scheme = true, string(scheme)
			} else {
				e, ok := xerr.As(err)
				if !ok || e.Kind != xerr.KindAuth {
					return err
				}
				rep.Reason = e.Message
				if f, ok := e.Details["fix"].(string); ok {
					rep.Fix = f
				}
				if m, ok := e.Details["missing_scopes"].([]string); ok {
					rep.MissingScopes = m
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "%s (%s %s) accepts %s", rep.Operation, rep.Method, rep.Path, strings.Join(rep.AcceptedSchemes, ", "))
			if len(rep.Scopes) > 0 {
				fmt.Fprintf(&b, "; OAuth 2.0 scopes: %s", strings.Join(rep.Scopes, " "))
			}
			b.WriteString("\n")
			if rep.Usable {
				fmt.Fprintf(&b, "usable now with %s\n", rep.Scheme)
			} else {
				fmt.Fprintf(&b, "not usable now: %s\n", rep.Reason)
				if len(rep.MissingScopes) > 0 {
					fmt.Fprintf(&b, "missing scopes: %s\n", strings.Join(rep.MissingScopes, " "))
				}
				if rep.Fix != "" {
					fmt.Fprintf(&b, "fix: %s\n", rep.Fix)
				}
			}
			return d.emit(rep, b.String())
		},
	}
}

// ---------------------------------------------------------------- logout

type removal struct {
	Key    string `json:"key"`
	Scheme string `json:"scheme"`
}

func logoutCmd(d Deps) *cobra.Command {
	var o1, o2, bearer, all bool
	cmd := &cobra.Command{
		Use:   "logout",
		Short: "Remove stored credentials, one scheme at a time (--oauth1, --oauth2, --bearer) or --all; needs --yes",
		Long: `Remove stored credentials. Each scheme can be removed on its own:

  --oauth1  the four OAuth 1.0a keys (a bearer token derived from them stays
            unless --bearer is given too)
  --oauth2  revoke the OAuth 2.0 token at /2/oauth2/revoke (best effort) and
            delete it; the client ID is kept for the next login
  --bearer  the stored app-only bearer token
  --all     all of the above plus the OAuth 2.0 client ID and secret

--dry-run lists the proposed removals and exits 0 without revoking or
deleting anything, even with --yes. Without either flag, xcli prints what
would be removed and exits 3. Values set through X_* environment variables
cannot be removed here.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !o1 && !o2 && !bearer && !all {
				return xerr.Usagef("say what to remove: --oauth1, --oauth2, --bearer or --all")
			}
			st, err := d.store()
			if err != nil {
				return err
			}
			type piece struct {
				on     bool
				scheme string
				keys   []string
			}
			pieces := []piece{
				{o1 || all, "oauth1", auth.OAuth1Keys},
				{o2 || all, "oauth2", []string{auth.KeyOAuth2Token}},
				{bearer || all, "bearer", []string{auth.KeyBearerToken}},
				{all, "oauth2-client", []string{auth.KeyOAuth2ClientID, auth.KeyOAuth2ClientSecret}},
			}
			var plan []removal
			var kept []string
			for _, p := range pieces {
				for _, k := range p.keys {
					v, err := st.Get(k)
					if err != nil {
						return err
					}
					if v == "" {
						continue
					}
					if st.Source(k) == auth.BackendEnv {
						kept = append(kept, fmt.Sprintf("%s (set by %s in the environment)", k, auth.EnvVars[k]))
						continue
					}
					if p.on {
						plan = append(plan, removal{k, p.scheme})
					}
				}
			}
			if !all {
				if v, _ := st.Get(auth.KeyBearerToken); v != "" && !bearer && st.Source(auth.KeyBearerToken) != auth.BackendEnv {
					kept = append(kept, "bearer_token (app-only token; remove with --bearer)")
				}
				if v, _ := st.Get(auth.KeyOAuth2ClientID); v != "" && o2 {
					kept = append(kept, "oauth2_client_id (kept for the next login; remove with --all)")
				}
			}
			keys := make([]string, len(plan))
			for i, p := range plan {
				keys[i] = p.Key
			}
			yes := d.Yes != nil && d.Yes()
			if f := cmd.Flags().Lookup("yes"); f != nil && f.Value.String() == "true" {
				yes = true
			}
			dry := dryRun(cmd)
			if !yes || dry {
				revoke := slices.Contains(keys, auth.KeyOAuth2Token)
				var b strings.Builder
				if len(plan) == 0 {
					b.WriteString("auth logout: nothing stored to remove")
				} else {
					b.WriteString("auth logout would remove: " + strings.Join(keys, ", "))
					if revoke {
						b.WriteString(" (and revoke the OAuth 2.0 token at X)")
					}
				}
				if len(kept) > 0 {
					b.WriteString("; would keep: " + strings.Join(kept, "; "))
				}
				if dry {
					if kept == nil {
						kept = []string{}
					}
					return d.emit(map[string]any{
						"dry_run": true, "command": "auth logout", "would_remove": keys,
						"would_keep": kept, "would_revoke": revoke,
					}, b.String()+"\n")
				}
				fmt.Fprintln(d.errOut(), b.String())
				return xerr.Confirmationf("%s. Rerun with --yes to remove.", b.String()).
					With("would_remove", keys).With("would_keep", kept)
			}
			// Invalidate before any partial removal, but a broken cache must
			// never prevent revocation or deletion of stored credentials.
			cacheErr := d.BeforeCredentialChange()
			res := map[string]any{"removed": keys, "kept": kept}
			if o2 || all {
				revoked, note := revokeOAuth2(cmd.Context(), d, st)
				res["revoked"] = revoked
				if note != "" {
					fmt.Fprintln(d.errOut(), "note: "+note)
				}
			}
			for _, k := range keys {
				if err := st.Delete(k); err != nil {
					return err
				}
			}
			if cacheErr != nil {
				if len(keys) == 0 {
					return cacheErr
				}
				return (&xerr.Error{
					Kind:    xerr.KindError,
					Message: "selected stored credentials were removed, but the cached identity was not cleared from state.json",
					Err:     cacheErr,
				}).With("removed", keys).With("fix", "Make state.json readable and its directory writable before setting up another account.")
			}
			text := "Removed: none (nothing stored)\n"
			if len(keys) > 0 {
				text = "Removed: " + strings.Join(keys, ", ") + "\n"
			}
			if len(kept) > 0 {
				text += "Kept: " + strings.Join(kept, "; ") + "\n"
			}
			// keys comes from make, so "removed" is already [] when nothing
			// was stored; only kept can be nil.
			if kept == nil {
				res["kept"] = []string{}
			}
			return d.emit(res, text)
		},
	}
	cmd.Flags().BoolVar(&o1, "oauth1", false, "remove the OAuth 1.0a keys")
	cmd.Flags().BoolVar(&o2, "oauth2", false, "revoke and remove the OAuth 2.0 token")
	cmd.Flags().BoolVar(&bearer, "bearer", false, "remove the stored bearer token")
	cmd.Flags().BoolVar(&all, "all", false, "remove every stored credential")
	return cmd
}
