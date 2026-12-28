package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

var (
	postURLRe = regexp.MustCompile(`(?i)^(?:https?://)?(?:(?:www|mobile)\.)?(?:x|twitter)\.com/(?:i/web|i|[A-Za-z0-9_]{1,15})/status(?:es)?/(\d{1,19})(?:[/?#].*)?$`)
	numericRe = regexp.MustCompile(`^[0-9]{1,19}$`)
	handleRe  = regexp.MustCompile(`^@?([A-Za-z0-9_]{1,15})$`)
)

// HandleTTL is how long a @handle -> id mapping is cached.
const HandleTTL = 24 * time.Hour

// ParsePostID accepts a numeric post id or an x.com / twitter.com status
// URL and returns the id.
func ParsePostID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if numericRe.MatchString(s) {
		return s, nil
	}
	if m := postURLRe.FindStringSubmatch(s); m != nil {
		return m[1], nil
	}
	return "", xerr.Usagef("not a post id or x.com status URL: %q", s)
}

type cachedUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	At       int64  `json:"at"`
}

// Me returns the authenticated user's id and username (GET /2/users/me),
// cached for HandleTTL only for stored credentials.
func (a *App) Me(ctx context.Context) (id, username string, err error) {
	if cu, ok := a.cachedMe(); ok {
		return cu.ID, cu.Username, nil
	}
	id, username, _, err = a.RefreshMe(ctx)
	return id, username, err
}

// RefreshMe always calls GET /2/users/me, updates the cached identity
// when possible, and returns the id, the username and the full
// payload (for callers that render it, such as whoami). In a dry run it
// returns ErrDryRun after printing the preview, and caches nothing.
func (a *App) RefreshMe(ctx context.Context) (id, username string, payload map[string]any, err error) {
	payload, err = a.Call(ctx, "getUsersMe", CallInput{})
	if err != nil {
		return "", "", nil, err
	}
	data, _ := payload["data"].(map[string]any)
	id, _ = data["id"].(string)
	username, _ = data["username"].(string)
	if id == "" {
		e := &xerr.Error{Kind: xerr.KindAPI, Message: "GET /2/users/me returned no user id"}
		if errs, ok := payload["errors"].([]any); ok && len(errs) > 0 {
			e = e.With("api_errors", errs)
		}
		return "", "", payload, e
	}
	entry := cachedUser{ID: id, Username: username, At: a.now().Unix()}
	if key := a.meKey(); key != "" {
		_ = a.State().Set(key, entry)
	}
	if username != "" {
		_ = a.State().Set(handleKey(username), entry)
	}
	return id, username, payload, nil
}

func (a *App) cachedMe() (cachedUser, bool) {
	var cu cachedUser
	key := a.meKey()
	ok := key != "" && a.State().Get(key, &cu) && cu.ID != "" && a.fresh(cu.At)
	return cu, ok
}

// meKey groups accounts by scheme and credential source. Explicit auth
// commands invalidate these keys through BeforeCredentialChange. Automatic
// token refresh and bearer derivation keep them. Environment overrides can
// change between invocations, so they bypass this cache.
func (a *App) meKey() string {
	c, err := a.Client()
	if err != nil {
		return ""
	}
	reg, err := a.Registry()
	if err != nil {
		return ""
	}
	op, err := reg.Get("getUsersMe")
	if err != nil {
		return ""
	}
	forced := a.Opts.Auth
	if forced == "" {
		forced = xapi.Auto
	}
	s, err := resolveScheme(c, op.ID, op.Schemes, op.Scopes, forced)
	if err != nil {
		return ""
	}
	st, err := a.Store()
	if err != nil {
		return ""
	}
	var source string
	switch s {
	case xapi.OAuth1:
		source = st.Source(auth.KeyAccessToken)
	case xapi.OAuth2:
		source = st.Source(auth.KeyOAuth2Token)
	default:
		return ""
	}
	if source == auth.BackendEnv {
		return ""
	}
	return "me:" + string(s) + ":" + source
}

// UserID resolves "me", "@handle", "handle" or a numeric id to a numeric
// user id. Handles are cached for HandleTTL. In a dry run nothing is looked
// up: see localUserID.
func (a *App) UserID(ctx context.Context, ref string) (string, error) {
	if a.dryRun() {
		return a.localUserID(ref)
	}
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "":
		return "", xerr.Usagef("empty user reference")
	case numericRe.MatchString(ref):
		return ref, nil
	case strings.EqualFold(ref, "me"):
		id, _, err := a.Me(ctx)
		return id, err
	}
	m := handleRe.FindStringSubmatch(ref)
	if m == nil {
		return "", xerr.Usagef("not a user reference: %q (use me, @handle or a numeric id)", ref)
	}
	handle := m[1]
	var cu cachedUser
	if a.State().Get(handleKey(handle), &cu) && cu.ID != "" && a.fresh(cu.At) {
		return cu.ID, nil
	}
	payload, err := a.Call(ctx, "getUsersByUsername", CallInput{PathParams: map[string]string{"username": handle}})
	if err != nil {
		return "", err
	}
	data, _ := payload["data"].(map[string]any)
	id, _ := data["id"].(string)
	if id == "" {
		e := &xerr.Error{Kind: xerr.KindAPI, Status: 404, Message: fmt.Sprintf("user @%s not found", handle)}
		if errs, ok := payload["errors"].([]any); ok && len(errs) > 0 {
			e = e.With("api_errors", errs)
		}
		return "", e
	}
	_ = a.State().Set(handleKey(handle), cachedUser{ID: id, Username: handle, At: a.now().Unix()})
	return id, nil
}

// UserIDFor resolves a user reference for a request with this method: with
// UserID when the request will really be sent, else (a dry run, or a write
// the guard refuses) without any request, as localUserID. Commands that put
// a user id in a body use it so their previews match the core's paths.
func (a *App) UserIDFor(ctx context.Context, method, ref string) (string, error) {
	if a.Blocked(method) {
		return a.localUserID(ref)
	}
	return a.UserID(ctx, ref)
}

// localUserID resolves a user reference without any request, for a request
// that will not be sent (a dry run, or a write the guard refuses): a numeric
// id, a cached "me" and a cached handle resolve; anything else becomes a
// UserPlaceholder plus a warning saying how the real run looks it up. A
// placeholder passed back in is returned unchanged.
func (a *App) localUserID(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "":
		return "", xerr.Usagef("empty user reference")
	case numericRe.MatchString(ref), IsUserPlaceholder(ref):
		return ref, nil
	case strings.EqualFold(ref, "me"):
		if cu, ok := a.cachedMe(); ok {
			return cu.ID, nil
		}
		ph := UserPlaceholder("me")
		a.Warn("%s is not a real id: the authenticated user's id is looked up with GET /2/users/me (getUsersMe) only when the command really sends", ph)
		return ph, nil
	}
	m := handleRe.FindStringSubmatch(ref)
	if m == nil {
		return "", xerr.Usagef("not a user reference: %q (use me, @handle or a numeric id)", ref)
	}
	var cu cachedUser
	if a.State().Get(handleKey(m[1]), &cu) && cu.ID != "" && a.fresh(cu.At) {
		return cu.ID, nil
	}
	ph := UserPlaceholder("@" + m[1])
	a.Warn("%s is not a real id: @%s is looked up with GET /2/users/by/username/%s (getUsersByUsername) only when the command really sends", ph, m[1], m[1])
	return ph, nil
}

var placeholderRe = regexp.MustCompile(`^\{id of (?:me|@[A-Za-z0-9_]{1,15})\}$`)

// UserPlaceholder is what a preview shows in place of a user id it did not
// look up: "{id of @handle}" or "{id of me}". It cannot be mistaken for an
// id and is never sent.
func UserPlaceholder(ref string) string { return "{id of " + ref + "}" }

// IsUserPlaceholder reports whether s is a UserPlaceholder value.
func IsUserPlaceholder(s string) bool { return placeholderRe.MatchString(s) }

func handleKey(h string) string { return "handle:" + strings.ToLower(strings.TrimPrefix(h, "@")) }

func (a *App) fresh(at int64) bool {
	return a.now().Sub(time.Unix(at, 0)) < HandleTTL
}
