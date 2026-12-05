package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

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
// cached in state per auth scheme for HandleTTL.
func (a *App) Me(ctx context.Context) (id, username string, err error) {
	var cu cachedUser
	if a.State().Get(a.meKey(), &cu) && cu.ID != "" && a.fresh(cu.At) {
		return cu.ID, cu.Username, nil
	}
	id, username, _, err = a.RefreshMe(ctx)
	return id, username, err
}

// RefreshMe always calls GET /2/users/me, updates the cached identity that
// Me and UserID("me") read, and returns the id, the username and the full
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
	_ = a.State().Set(a.meKey(), entry)
	if username != "" {
		_ = a.State().Set(handleKey(username), entry)
	}
	return id, username, payload, nil
}

// meKey is the state key of the cached identity: "me:<scheme>" for the
// scheme getUsersMe would use, so switching credentials does not reuse
// another account's id; "me" when no scheme resolves.
func (a *App) meKey() string {
	c, err := a.Client()
	if err != nil {
		return "me"
	}
	reg, err := a.Registry()
	if err != nil {
		return "me"
	}
	op, err := reg.Get("getUsersMe")
	if err != nil {
		return "me"
	}
	auth := a.Opts.Auth
	if auth == "" {
		auth = xapi.Auto
	}
	s, err := resolveScheme(c, op.ID, op.Schemes, op.Scopes, auth)
	if err != nil {
		return "me"
	}
	return "me:" + string(s)
}

// UserID resolves "me", "@handle", "handle" or a numeric id to a numeric
// user id. Handles are cached for HandleTTL. In a dry run nothing is
// looked up: the reference is returned as typed.
func (a *App) UserID(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case ref == "":
		return "", xerr.Usagef("empty user reference")
	case numericRe.MatchString(ref):
		return ref, nil
	case a.Opts.DryRun:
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

func handleKey(h string) string { return "handle:" + strings.ToLower(strings.TrimPrefix(h, "@")) }

func (a *App) fresh(at int64) bool {
	return a.now().Sub(time.Unix(at, 0)) < HandleTTL
}
