package read

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/render"
	"github.com/spf13/cobra"
)

const threadNote = "_Recent search covers only the last 7 days: posts of this thread older than that are not included._"

func newRead(a *app.App) *cobra.Command {
	var thread bool
	var limit int
	c := &cobra.Command{
		Use:   "read <post>",
		Short: "Read a post (or article) by URL or id as markdown",
		Long: `Fetch one post (getPostsById) and print it as markdown: author, URL, time,
metrics, text (the long-form body when present), article title and link,
the posts it replies to / quotes / reposts, and media with alt text.

--thread also fetches the author's own posts in the same conversation
(searchPostsRecent: conversation_id:<id> from:<author>), oldest first.
Recent search covers only the last 7 days.`,
		Example: "  xcli read https://x.com/jack/status/20\n  xcli read 20 --thread --json",
		Args:    oneArg("a post URL or numeric id"),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := app.ParsePostID(args[0])
			if err != nil {
				return err
			}
			if err := checkLimit(limit); err != nil {
				return err
			}
			ctx := c.Context()
			q := url.Values{}
			q.Set("post.fields", readPostFields)
			q.Set("expansions", readExpansions)
			q.Set("user.fields", readUserFields)
			q.Set("media.fields", readMediaFields)
			payload, err := a.Call(ctx, "getPostsById", app.CallInput{PathParams: map[string]string{"id": id}, Query: q})
			if err != nil {
				return err
			}
			post, _ := payload["data"].(map[string]any)
			if post == nil {
				return notFound("post "+id, payload)
			}
			ix := render.NewIndex(payload)

			var threadPayload map[string]any
			var threadNotice string
			if thread {
				threadPayload, threadNotice, err = fetchThread(c, a, post, ix, id, limit)
				if err != nil {
					return err
				}
			}
			if a.Opts.JSON {
				if threadPayload != nil {
					payload["thread"] = threadPayload
				}
				return emit(a, payload, nil)
			}
			var b strings.Builder
			b.WriteString(render.Post(post, ix))
			if thread {
				_, handle := ix.Author(post)
				b.WriteString("\n## Thread")
				if handle != "" {
					b.WriteString(" by @" + handle)
				}
				b.WriteString("\n\n")
				if threadNotice != "" {
					b.WriteString(threadNotice + "\n\n")
				}
				if threadPayload != nil {
					posts := threadPosts(threadPayload, id, limit)
					if len(posts) > 0 {
						fmt.Fprintf(&b, "%d other post(s) by the author, oldest first:\n\n", len(posts))
						b.WriteString(render.PostList(posts, render.NewIndex(threadPayload), render.ListOptions{}))
						b.WriteString("\n")
					} else {
						b.WriteString("No other posts by the author found in this conversation.\n\n")
					}
				}
				b.WriteString(threadNote + "\n")
			}
			_, err = fmt.Fprint(a.Out, strings.TrimRight(b.String(), "\n")+"\n")
			return err
		},
	}
	f := c.Flags()
	f.BoolVar(&thread, "thread", false, "also fetch the author's own posts in the same conversation (last 7 days)")
	f.IntVar(&limit, "limit", defaultLimit, "with --thread: maximum thread posts to fetch (each billed; at least 10 are requested)")
	return c
}

// fetchThread runs the conversation search. It returns the payload (nil
// when a search was impossible, with the reason in the notice).
func fetchThread(c *cobra.Command, a *app.App, post map[string]any, ix *render.Index, id string, limit int) (map[string]any, string, error) {
	_, handle := ix.Author(post)
	conv := render.Str(post, "conversation_id")
	if conv == "" {
		conv = id
	}
	if handle == "" {
		return nil, "_The author's handle was not returned, so the thread search was skipped._", nil
	}
	q := listQuery()
	q.Set("query", "conversation_id:"+conv+" from:"+handle)
	mr := limit + 1 // the post being read is usually among the results
	if mr < 10 {
		mr = 10
	}
	if mr > 100 {
		mr = 100
	}
	q.Set("max_results", strconv.Itoa(mr))
	p, err := a.Call(c.Context(), "searchPostsRecent", app.CallInput{Query: q})
	if err != nil {
		return nil, "", err
	}
	notice := ""
	if render.Str(render.Obj(p, "meta"), "next_token") != "" {
		notice = "_More posts match than were fetched; raise --limit to see more._"
	}
	return p, notice, nil
}

// threadPosts returns the search results without the post being read,
// oldest first, at most limit.
func threadPosts(p map[string]any, exclude string, limit int) []any {
	var out []any
	for _, v := range render.Posts(p) {
		if m, ok := v.(map[string]any); ok && render.Str(m, "id") != exclude {
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return lessID(render.Str(out[i].(map[string]any), "id"), render.Str(out[j].(map[string]any), "id"))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// lessID orders snowflake ids numerically without parsing them.
func lessID(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}
