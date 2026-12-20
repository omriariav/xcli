package read

import (
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

func newTimeline(a *app.App) *cobra.Command {
	var user, since, exclude, token string
	var limit int
	c := &cobra.Command{
		Use:   "timeline",
		Short: "Home timeline, or a user's posts with --user",
		Long: `Without --user: your reverse-chronological home timeline (getUsersTimeline).
With --user: that user's posts (getUsersPosts). Default 20 posts.`,
		Example: "  xcli timeline --limit 10\n  xcli timeline --user @jack --exclude replies,retweets",
		Args:    noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			q := listQuery()
			if since != "" {
				q.Set("since_id", since)
			}
			if token != "" {
				q.Set("pagination_token", token)
			}
			if exclude != "" {
				parts := strings.Split(exclude, ",")
				for i, p := range parts {
					parts[i] = strings.TrimSpace(p)
					if parts[i] != "replies" && parts[i] != "retweets" {
						return xerr.Usagef("--exclude takes replies and/or retweets, got %q", p)
					}
				}
				q.Set("exclude", strings.Join(parts, ","))
			}
			op, ref := "getUsersTimeline", "me"
			if user != "" {
				op, ref = "getUsersPosts", user
			}
			return runList(c.Context(), a, "timeline", op, app.CallInput{PathParams: map[string]string{"id": ref}, Query: q}, limit,
				func(p map[string]any) string {
					if user == "" {
						return "Home timeline"
					}
					return "Posts by " + userLabel(user, p)
				})
		},
	}
	f := c.Flags()
	f.StringVar(&user, "user", "", "show this user's posts (me, @handle, handle or id) instead of your home timeline")
	f.IntVar(&limit, "limit", defaultLimit, "maximum posts to fetch (each billed)")
	f.StringVar(&exclude, "exclude", "", "comma list: replies, retweets")
	f.StringVar(&since, "since-id", "", "only posts newer than this post id")
	f.StringVar(&token, "pagination-token", "", "continue from a previous page's token")
	return c
}

func newMentions(a *app.App) *cobra.Command {
	var since, token string
	var limit int
	c := &cobra.Command{
		Use:     "mentions",
		Short:   "Posts that mention you",
		Example: "  xcli mentions --limit 10 --since-id 1860000000000000000",
		Args:    noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			q := listQuery()
			if since != "" {
				q.Set("since_id", since)
			}
			if token != "" {
				q.Set("pagination_token", token)
			}
			return runList(c.Context(), a, "mentions", "getUsersMentions", app.CallInput{PathParams: map[string]string{"id": "me"}, Query: q}, limit,
				func(map[string]any) string { return "Mentions" })
		},
	}
	f := c.Flags()
	f.IntVar(&limit, "limit", defaultLimit, "maximum posts to fetch (each billed; the API returns at least 5)")
	f.StringVar(&since, "since-id", "", "only mentions newer than this post id")
	f.StringVar(&token, "pagination-token", "", "continue from a previous page's token")
	return c
}

func newLikes(a *app.App) *cobra.Command {
	var user, token string
	var limit int
	c := &cobra.Command{
		Use:     "likes",
		Short:   "Posts a user liked (default: you)",
		Example: "  xcli likes --limit 10",
		Args:    noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			ref := user
			if ref == "" {
				ref = "me"
			}
			q := listQuery()
			if token != "" {
				q.Set("pagination_token", token)
			}
			return runList(c.Context(), a, "likes", "getUsersLikedPosts", app.CallInput{PathParams: map[string]string{"id": ref}, Query: q}, limit,
				func(p map[string]any) string { return "Likes by " + userLabel(ref, p) })
		},
	}
	f := c.Flags()
	f.StringVar(&user, "user", "", "whose likes (me, @handle, handle or id; default me)")
	f.IntVar(&limit, "limit", defaultLimit, "maximum posts to fetch (each billed; the API returns at least 5)")
	f.StringVar(&token, "pagination-token", "", "continue from a previous page's token")
	return c
}

func newSearch(a *app.App) *cobra.Command {
	var since, until, sortOrder, token string
	var archive bool
	var limit int
	c := &cobra.Command{
		Use:   "search <query>",
		Short: "Search recent posts (last 7 days), or the full archive with --archive",
		Long: `Search with X's query syntax (searchPostsRecent). --archive uses
searchPostsAll (full archive; needs an access level that includes it).
The API returns at least 10 posts per request.`,
		Example: "  xcli search \"from:jack -is:retweet\" --limit 10\n  xcli search golang --since 2026-12-01 --sort relevancy",
		Args: func(c *cobra.Command, args []string) error {
			if len(args) < 1 {
				return xerr.Usagef("search needs a query, e.g. xcli search \"from:jack\"")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			query := strings.TrimSpace(strings.Join(args, " "))
			if query == "" {
				return xerr.Usagef("search needs a non-empty query")
			}
			q := listQuery()
			q.Set("query", query)
			if sortOrder != "" {
				if sortOrder != "recency" && sortOrder != "relevancy" {
					return xerr.Usagef("--sort takes recency or relevancy, got %q", sortOrder)
				}
				q.Set("sort_order", sortOrder)
			}
			if since != "" {
				t, err := isoTime("since", since)
				if err != nil {
					return err
				}
				q.Set("start_time", t)
			}
			if until != "" {
				t, err := isoTime("until", until)
				if err != nil {
					return err
				}
				q.Set("end_time", t)
			}
			if token != "" {
				q.Set("pagination_token", token)
			}
			op := "searchPostsRecent"
			if archive {
				op = "searchPostsAll"
			}
			return runList(c.Context(), a, "search", op, app.CallInput{Query: q}, limit,
				func(map[string]any) string { return "Search: " + query })
		},
	}
	f := c.Flags()
	f.IntVar(&limit, "limit", 10, "maximum posts to fetch (each billed; the API returns at least 10)")
	f.BoolVar(&archive, "archive", false, "search the full archive instead of the last 7 days")
	f.StringVar(&sortOrder, "sort", "", "recency or relevancy")
	f.StringVar(&since, "since", "", "only posts after this ISO 8601 time or date")
	f.StringVar(&until, "until", "", "only posts before this ISO 8601 time or date")
	f.StringVar(&token, "pagination-token", "", "continue from a previous page's token")
	return c
}
