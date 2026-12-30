package read

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/render"
)

const replyCoverage = "Recent search excludes replies older than 7 days."

func fetchRelated(ctx context.Context, a *app.App, op string, in app.CallInput, limit int) (map[string]any, error) {
	// The same author_id expansion supplies both the handle and the count.
	in.Query.Set("user.fields", listUserFields+",public_metrics")
	in.QuietNextToken = true
	in.ReportMore = true
	return a.Paginate(ctx, op, in, limit, pagesFor(limit))
}

func fetchReplies(ctx context.Context, a *app.App, post map[string]any, ix *render.Index, id string, limit int) (map[string]any, error) {
	author := render.Str(post, "author_id")
	if author == "" {
		return map[string]any{"data": []any{}, "meta": map[string]any{
			"result_count": 0, "pages": 0, "coverage": replyCoverage,
			"notice": "Reply search skipped because the post's author is unavailable.",
		}}, nil
	}

	// A reply shares its root's conversation_id. Search by parent post
	// instead of paying for unrelated branches and filtering them out.
	conv := render.Str(post, "conversation_id")
	direct := (conv != "" && conv != id) || replyParent(post) != ""
	query := "conversation_id:" + id + " is:reply"
	if direct {
		query = "in_reply_to_tweet_id:" + id
	}
	if handle := ix.Handle(author); handle != "" {
		query += " -from:" + handle
	}
	q := listQuery()
	q.Set("query", query)
	p, err := fetchRelated(ctx, a, "searchPostsRecent", app.CallInput{Query: q}, limit)
	if err != nil {
		return nil, err
	}
	// The cached handle may be absent or stale. Match stable IDs too.
	posts := render.Posts(p)
	replies := make([]any, 0, len(posts))
	incomplete := false
	for _, v := range posts {
		m, _ := v.(map[string]any)
		if render.Str(m, "id") == id || render.Str(m, "author_id") == author {
			continue
		}
		parent := replyParent(m)
		if render.Str(m, "author_id") == "" || (direct && parent == "") {
			incomplete = true
			continue
		}
		if direct && parent != id {
			continue
		}
		replies = append(replies, m)
	}
	p["data"] = replies
	meta := render.Obj(p, "meta")
	if meta == nil {
		meta = map[string]any{}
		p["meta"] = meta
	}
	meta["result_count"] = len(replies)
	meta["coverage"] = replyCoverage
	if direct {
		meta["notice"] = "Only direct replies to this post are shown."
	}
	if incomplete {
		meta["warning"] = "Some results were omitted because the author or parent post ID was missing."
	}
	return p, nil
}

func replyParent(post map[string]any) string {
	for _, ref := range render.RefPosts(post) {
		if ref.Type == "replied_to" {
			return ref.ID
		}
	}
	return ""
}

func writeRelated(b *strings.Builder, title string, p map[string]any) {
	posts := render.Posts(p)
	fmt.Fprintf(b, "\n## %s (%d)\n\n", title, len(posts))
	meta := render.Obj(p, "meta")
	for _, key := range []string{"notice", "coverage", "warning"} {
		if note := render.Str(meta, key); note != "" {
			fmt.Fprintf(b, "_%s_\n\n", note)
		}
	}
	b.WriteString(render.PostList(posts, render.NewIndex(p), render.ListOptions{Followers: true}))
	if render.Bool(meta, "more") {
		b.WriteString("\n_More results are available beyond this list._\n")
	}
	b.WriteString(apiWarnings(p))
}

// Keep the list cache's user fields identical to an ordinary read. Only the
// live list and its JSON response need public_metrics on authors.
func cacheRelated(pc *postcache.Cache, source string, p map[string]any) {
	if pc == nil {
		return
	}
	var users []any
	for _, v := range render.List(render.Obj(p, "includes"), "users") {
		if u, ok := v.(map[string]any); ok {
			user := maps.Clone(u)
			delete(user, "public_metrics")
			users = append(users, user)
		}
	}
	cacheList(pc, source, map[string]any{"data": p["data"], "includes": map[string]any{"users": users}})
}
