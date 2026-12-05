// Package engage holds the one-call engagement commands (like, repost,
// bookmark, follow, mute, block, hide-reply) and direct messages. Their
// value is reference resolution: a post given as a URL or id, a user given
// as me, @handle, handle or id.
package engage

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// refKind says what the command's argument refers to.
type refKind int

const (
	refPost refKind = iota
	refUser
)

// action is one row of the table every simple wrapper is built from.
type action struct {
	Name   string  // command name, also the "action" in the output
	Short  string  // help line
	Op     string  // operationId
	Kind   refKind // what the positional argument is
	Self   string  // path parameter that receives the authenticated user ("me"); "" if none
	Target string  // path parameter that receives the resolved reference; "" if it goes in the body
	Body   string  // body field that receives the resolved reference; "" if none
	Extra  map[string]any
	Method string // HTTP method, to know whether the guard blocks it
}

// The single definition table: the fourteen simple commands cannot drift
// apart because they are all built from these rows.
var actions = []action{
	{Name: "like", Short: "Like a post", Op: "likePost", Kind: refPost, Self: "id", Body: "tweet_id", Method: http.MethodPost},
	{Name: "unlike", Short: "Remove your like from a post", Op: "unlikePost", Kind: refPost, Self: "id", Target: "tweet_id", Method: http.MethodDelete},
	{Name: "repost", Short: "Repost a post", Op: "repostPost", Kind: refPost, Self: "id", Body: "tweet_id", Method: http.MethodPost},
	{Name: "unrepost", Short: "Undo your repost of a post", Op: "unrepostPost", Kind: refPost, Self: "id", Target: "source_tweet_id", Method: http.MethodDelete},
	{Name: "bookmark", Short: "Bookmark a post (OAuth 2.0 only)", Op: "createUsersBookmark", Kind: refPost, Self: "id", Body: "tweet_id", Method: http.MethodPost},
	{Name: "unbookmark", Short: "Remove a post from your bookmarks (OAuth 2.0 only)", Op: "deleteUsersBookmark", Kind: refPost, Self: "id", Target: "tweet_id", Method: http.MethodDelete},
	{Name: "follow", Short: "Follow a user", Op: "followUser", Kind: refUser, Self: "id", Body: "target_user_id", Method: http.MethodPost},
	{Name: "unfollow", Short: "Unfollow a user", Op: "unfollowUser", Kind: refUser, Self: "source_user_id", Target: "target_user_id", Method: http.MethodDelete},
	{Name: "mute", Short: "Mute a user", Op: "muteUser", Kind: refUser, Self: "id", Body: "target_user_id", Method: http.MethodPost},
	{Name: "unmute", Short: "Unmute a user", Op: "unmuteUser", Kind: refUser, Self: "source_user_id", Target: "target_user_id", Method: http.MethodDelete},
	{Name: "block", Short: "Block a user (also removes any follow in both directions)", Op: "usersIdBlock", Kind: refUser, Self: "id", Body: "target_user_id", Method: http.MethodPost},
	{Name: "unblock", Short: "Unblock a user (does not restore a removed follow)", Op: "usersIdUnblock", Kind: refUser, Self: "source_user_id", Target: "target_user_id", Method: http.MethodDelete},
	{Name: "hide-reply", Short: "Hide a reply to one of your posts", Op: "hidePostsReply", Kind: refPost, Target: "tweet_id", Extra: map[string]any{"hidden": true}, Method: http.MethodPut},
	{Name: "unhide-reply", Short: "Unhide a reply to one of your posts", Op: "hidePostsReply", Kind: refPost, Target: "tweet_id", Extra: map[string]any{"hidden": false}, Method: http.MethodPut},
}

// Commands returns the engage commands.
func Commands(a *app.App) []*cobra.Command {
	var out []*cobra.Command
	for _, act := range actions {
		out = append(out, newAction(a, act))
	}
	out = append(out, newDM(a))
	return out
}

func argRef(kind refKind) string {
	if kind == refPost {
		return "<post>"
	}
	return "<user>"
}

func newAction(a *app.App, act action) *cobra.Command {
	long := act.Short + ".\n"
	if act.Kind == refPost {
		long += "\n<post> is an x.com or twitter.com status URL or a numeric id."
	} else {
		long += "\n<user> is me, @handle, handle or a numeric id. A handle costs one billed user read (cached for 24h)."
	}
	long += "\nThe request is sent only with --yes; without it the preview is printed (exit 3). --dry-run previews with no network I/O."
	return &cobra.Command{
		Use:   act.Name + " " + argRef(act.Kind),
		Short: act.Short,
		Long:  long,
		Args:  exactArgs(1, act.Name+" "+argRef(act.Kind)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd.Context(), a, act, args[0])
		},
	}
}

func exactArgs(n int, use string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != n {
			return xerr.Usagef("usage: xcli %s (got %d argument(s))", use, len(args))
		}
		return nil
	}
}

var handleRe = regexp.MustCompile(`^@?[A-Za-z0-9_]{1,15}$`)

// resolveUser turns a user reference into what goes on the wire. When the
// guard or a dry run will stop the request anyway, nothing is looked up
// (the reference stays as typed, as the core does for path parameters), but
// its syntax is still checked.
func resolveUser(ctx context.Context, a *app.App, method, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if a.Blocked(method) {
		if ref != "" && !strings.EqualFold(ref, "me") && !handleRe.MatchString(ref) {
			return "", xerr.Usagef("not a user reference: %q (use me, @handle or a numeric id)", ref)
		}
		if ref == "" {
			return "", xerr.Usagef("empty user reference")
		}
		return ref, nil
	}
	return a.UserID(ctx, ref)
}

func run(ctx context.Context, a *app.App, act action, ref string) error {
	var target string
	var err error
	if act.Kind == refPost {
		target, err = app.ParsePostID(ref)
	} else {
		target, err = resolveUser(ctx, a, act.Method, ref)
	}
	if err != nil {
		return err
	}
	in := app.CallInput{PathParams: map[string]string{}}
	if act.Self != "" {
		// "me" is resolved by App.Request, and only for a request that will
		// really be sent.
		in.PathParams[act.Self] = "me"
	}
	if act.Target != "" {
		in.PathParams[act.Target] = target
	}
	body := map[string]any{}
	if act.Body != "" {
		body[act.Body] = target
	}
	for k, v := range act.Extra {
		body[k] = v
	}
	if len(body) > 0 {
		in.JSONBody = body
	}
	payload, err := a.Call(ctx, act.Op, in)
	if err != nil {
		return err
	}
	return writeResult(a, act.Name, target, payload)
}

// writeResult prints {"ok":true,"action":...,"target":...,"data":...} as
// one compact line.
func writeResult(a *app.App, action, target string, payload map[string]any) error {
	res := map[string]any{"ok": true, "action": action, "target": target}
	if d, ok := payload["data"]; ok {
		res["data"] = d
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(res); err != nil {
		return err
	}
	_, err := a.Out.Write(buf.Bytes())
	return err
}
