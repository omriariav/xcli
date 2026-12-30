// Package read holds xcli's curated read commands: read, timeline,
// mentions, search, user, whoami, bookmarks and likes. They print
// markdown by default (what an agent loads into a conversation) and the
// raw merged API payload with --json.
//
// Cost: X bills per post and per user returned, so every default is
// small, no page is fetched that the limit does not need, and only the
// fields the rendering uses are requested.
package read

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/render"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// Fields and expansions, in the spec's (new) names. The API accepts the
// legacy names too and answers in the style that was asked for; the
// renderers read both spellings.
//
// The post cache stores what these sets return. If you change any of the
// read* or list* sets below, bump postcache.Version (old entries then read
// as misses) and update TestCacheFieldSetsPinned.
const (
	// listPostFields serve every list of posts: enough to show author,
	// time, metrics, kind (reply/quote/repost) and the full text. They
	// also carry every other post field `read` asks for (conversation_id,
	// attachments, article), and listUserFields every user field, so a
	// listed post with no referenced posts and no media renders exactly as
	// `read` would and can be served from the post cache. Fields are not
	// billed objects (measured 2026-12-20: 50 mentions cost $0.08 with and
	// without the extra fields); expansions are, so lists add none.
	listPostFields  = "created_at,author_id,public_metrics,referenced_posts,note_post,entities,conversation_id,attachments,article"
	listExpansions  = "author_id"
	listUserFields  = "username,name,verified"
	readPostFields  = "created_at,author_id,public_metrics,conversation_id,referenced_posts,entities,attachments,article,note_post"
	readUserFields  = "username,name,verified"
	readMediaFields = "type,url,preview_image_url,alt_text"

	// refPostsExpansions brings the referenced posts (replied-to, quoted,
	// reposted) and their authors into includes. Verified live under the
	// new naming; the legacy equivalents are referenced_tweets.id and
	// referenced_tweets.id.author_id. Renderers still fall back to
	// in_reply_to_user_id and x.com/i/status/<id> when an author is
	// missing (deleted or protected account).
	refPostsExpansions = "referenced_posts.id,referenced_posts.id.author_id"

	// readExpansions is what `read` asks for.
	readExpansions = "author_id," + refPostsExpansions + ",in_reply_to_user_id,attachments.media_keys"

	// profileUserFields is the user card. pinned_tweet_id is the legacy
	// name; the spec's user.fields enum no longer lists a pinned field
	// (only the pinned_post_id expansion, which would bill a post), so
	// verify live that the API still returns it.
	profileUserFields = "created_at,description,entities,location,name,protected,public_metrics,url,username,verified,verified_type,pinned_tweet_id"

	defaultLimit = 20
	maxLimit     = 1000
	maxListText  = 600 // runes of text per post in lists
)

// Commands returns the read commands.
func Commands(a *app.App) []*cobra.Command {
	return []*cobra.Command{
		newRead(a),
		newTimeline(a),
		newMentions(a),
		newSearch(a),
		newUser(a),
		newWhoami(a),
		newBookmarks(a),
		newLikes(a),
		newBalance(a),
	}
}

// oneArg requires exactly one argument with a usage error.
func oneArg(name string) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if len(args) != 1 {
			return xerr.Usagef("%s needs exactly one argument: %s", c.CommandPath(), name)
		}
		return nil
	}
}

func noArgs(c *cobra.Command, args []string) error {
	if len(args) > 0 {
		return xerr.Usagef("%s takes no arguments, got %q", c.CommandPath(), strings.Join(args, " "))
	}
	return nil
}

func checkLimit(n int) error {
	if n < 1 || n > maxLimit {
		return xerr.Usagef("--limit must be between 1 and %d, got %d", maxLimit, n)
	}
	return nil
}

// pagesFor bounds the pages Paginate may fetch for a limit.
func pagesFor(limit int) int { return limit/20 + 3 }

// listQuery is the query shared by every list of posts.
func listQuery() url.Values {
	q := url.Values{}
	q.Set("post.fields", listPostFields)
	q.Set("expansions", listExpansions)
	q.Set("user.fields", listUserFields)
	return q
}

// emit prints the payload as JSON with --json, else the markdown.
func emit(a *app.App, payload map[string]any, markdown func() string) error {
	if a.Opts.JSON {
		return printer.JSON(a.Out, payload)
	}
	_, err := io.WriteString(a.Out, markdown())
	return err
}

// postsMarkdown renders a list payload: title with count, the posts, a
// pointer to the next page and any partial errors.
func postsMarkdown(title string, payload map[string]any) string {
	posts := render.Posts(payload)
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (%d)\n\n", title, len(posts))
	b.WriteString(render.PostList(posts, render.NewIndex(payload), render.ListOptions{MaxText: maxListText}))
	if hasRepost(posts) {
		b.WriteString("\n_[repost] text is cut by the API; `xcli read <id>` shows the original in full._\n")
	}
	b.WriteString(footer(payload))
	return b.String()
}

func hasRepost(posts []any) bool {
	for _, v := range posts {
		if m, ok := v.(map[string]any); ok {
			for _, r := range render.RefPosts(m) {
				if r.Type == "reposted" || r.Type == "retweeted" {
					return true
				}
			}
		}
	}
	return false
}

// footer names the next page token and lists partial errors.
func footer(payload map[string]any) string {
	var b strings.Builder
	if meta := render.Obj(payload, "meta"); meta != nil {
		if t := render.Str(meta, "next_token"); t != "" {
			fmt.Fprintf(&b, "\n_More results: pass --pagination-token %s_\n", t)
		}
	}
	b.WriteString(apiWarnings(payload))
	return b.String()
}

func apiWarnings(payload map[string]any) string {
	var b strings.Builder
	for _, v := range render.List(payload, "errors") {
		if e, ok := v.(map[string]any); ok {
			msg := render.Str(e, "detail", "title", "message")
			if msg != "" {
				fmt.Fprintf(&b, "\n_API warning: %s_\n", msg)
			}
		}
	}
	return b.String()
}

// notFound turns a 200 payload without data (X answers a missing or
// protected resource that way, with an errors array) into an API error.
func notFound(what string, payload map[string]any) error {
	e := &xerr.Error{Kind: xerr.KindAPI, Status: 404, Message: what + " not found or not visible"}
	var detail []string
	for _, v := range render.List(payload, "errors") {
		if m, ok := v.(map[string]any); ok {
			if d := render.Str(m, "detail", "title"); d != "" {
				detail = append(detail, d)
			}
		}
	}
	if len(detail) > 0 {
		e.Detail = strings.Join(detail, "; ")
		e.Message += ": " + e.Detail
	}
	return e
}

// userRef returns the label of a user reference for a title: the handle
// when the payload knows the id, else the reference as typed.
func userLabel(ref string, payload map[string]any) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.EqualFold(ref, "me") {
		return "you"
	}
	if h := render.NewIndex(payload).Handle(ref); h != "" {
		return "@" + h
	}
	if isDigits(ref) {
		return "user " + ref
	}
	return "@" + strings.TrimPrefix(ref, "@")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// isoTime normalises --since/--until: RFC 3339, a bare local-less
// date-time, or a date, to RFC 3339 UTC.
func isoTime(flag, s string) (string, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("2006-01-02T15:04:05Z"), nil
		}
	}
	return "", xerr.Usagef("--%s %q is not an ISO 8601 time (e.g. 2026-12-01 or 2026-12-01T09:30:00Z)", flag, s)
}

// runList is the body shared by timeline, mentions, likes and search.
// source names the command in the post cache.
func runList(ctx context.Context, a *app.App, source, op string, in app.CallInput, limit int, title func(map[string]any) string) error {
	pc := a.PostCache()
	in.QuietNextToken = !a.Opts.JSON // the markdown footer names the token
	payload, err := a.Paginate(ctx, op, in, limit, pagesFor(limit))
	if err != nil {
		return err
	}
	cacheList(pc, source, payload)
	return emit(a, payload, func() string { return postsMarkdown(title(payload), payload) })
}

// cacheList keeps the full post objects of a list payload in the post
// cache (shape list), so a later `read` of one of them may need no
// request. pc is nil when the cache is off, in a dry run or a preview.
// Every list of full posts goes through here: timeline, mentions, likes,
// search, bookmarks (not --folder, which returns ids only) and the
// optional thread, replies and quotes on `read`.
func cacheList(pc *postcache.Cache, source string, payload map[string]any) {
	if pc != nil {
		pc.PutList(source, payload)
	}
}
