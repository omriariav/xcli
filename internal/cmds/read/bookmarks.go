package read

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/render"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

const (
	// seenKey is the state key holding the ids `bookmarks --new` has
	// already reported, newest first. A folder uses seenKey+"."+folder.
	seenKey = "bookmarks.seen"
	// seenCap is how many ids are kept.
	seenCap = 500
	// newPageSize is how many bookmarks `--new` asks for per page. Every
	// bookmark returned is billed, and usually only a few are new, so
	// pages are small.
	newPageSize = 10
)

func newBookmarks(a *app.App) *cobra.Command {
	var folder, token string
	var limit int
	var fresh, peek bool
	c := &cobra.Command{
		Use:   "bookmarks",
		Short: "Your bookmarks, newest first; --new shows only what is new since the last run",
		Long: `Your bookmarks, most recently bookmarked first (getUsersBookmarks; the API
gives no bookmark time). Default: the latest 20.

--new shows only bookmarks added since the last --new run. The API has no
timestamp, so "new" means "not in the set of ids seen before": pages are
fetched (10 at a time) until a previously seen id appears, and the last
500 seen ids are kept in state under bookmarks.seen. A bookmark you
removed does not matter: the others still mark the boundary.
  - first run: the latest --limit are shown and become the baseline;
  - more new bookmarks than --limit: the newest --limit are shown, the
    state is NOT updated (so nothing is lost) and you are told to raise
    --limit;
  - --peek: show what would be new, leave the state alone.

--folder lists a bookmark folder (getUsersBookmarksByFolderId); the API
returns post ids only for folders (read them with xcli read). Find a
folder id with: xcli users get-users-bookmark-folders --id me

--new works with --folder too. Each folder keeps its own seen list in
state, under bookmarks.seen.<folder id>, separate from the main
bookmarks.seen list.

The posts it lists (not --folder ids) are kept in the local post cache, so
a later xcli read of a plain one needs no request: bookmarks are an owned
read, billed far below a standard read (see xcli read --help).`,
		Example: "  xcli bookmarks --limit 10\n  xcli bookmarks --new\n  xcli bookmarks --new --peek --limit 50\n  xcli bookmarks --folder FOLDER_ID --new --limit 20",
		Args:    noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := checkLimit(limit); err != nil {
				return err
			}
			if peek && !fresh {
				return xerr.Usagef("--peek only applies together with --new")
			}
			if fresh && token != "" {
				return xerr.Usagef("--pagination-token cannot be combined with --new")
			}
			r := &bookmarkRun{a: a, folder: folder, limit: limit}
			if fresh {
				return r.runNew(c, peek)
			}
			return r.runPlain(c, token)
		},
	}
	f := c.Flags()
	f.IntVar(&limit, "limit", defaultLimit, "maximum bookmarks to fetch (each billed)")
	f.BoolVar(&fresh, "new", false, "only bookmarks added since the last --new run (also with --folder)")
	f.BoolVar(&peek, "peek", false, "with --new: do not update the seen set")
	f.StringVar(&folder, "folder", "", "list this bookmark folder (post ids only); with --new it has its own seen set")
	f.StringVar(&token, "pagination-token", "", "continue from a previous page's token")
	return c
}

type bookmarkRun struct {
	a      *app.App
	folder string
	limit  int
}

func (r *bookmarkRun) op() string {
	if r.folder != "" {
		return "getUsersBookmarksByFolderId"
	}
	return "getUsersBookmarks"
}

func (r *bookmarkRun) key() string {
	if r.folder != "" {
		return seenKey + "." + r.folder
	}
	return seenKey
}

func (r *bookmarkRun) input(token string, pageSize int) app.CallInput {
	// The markdown footer names the next token; with --json Paginate's
	// stderr note is the only place it is announced.
	in := app.CallInput{PathParams: map[string]string{"id": "me"}, QuietNextToken: !r.a.Opts.JSON}
	if r.folder != "" {
		// The folder operation has no field or expansion parameters.
		in.PathParams["folder_id"] = r.folder
		in.Query = url.Values{}
	} else {
		in.Query = listQuery()
	}
	if token != "" {
		in.Query.Set("pagination_token", token)
	}
	if pageSize > 0 {
		in.Query.Set("max_results", strconv.Itoa(pageSize))
	}
	return in
}

func (r *bookmarkRun) title() string {
	if r.folder != "" {
		return "Bookmarks in folder " + r.folder
	}
	return "Bookmarks"
}

// cache returns the post cache for this run: nil for a folder (the API
// returns post ids only there), or when the cache is off.
func (r *bookmarkRun) cache() (*postcache.Cache, error) {
	if r.folder != "" {
		return nil, nil
	}
	return r.a.PostCache()
}

func (r *bookmarkRun) runPlain(c *cobra.Command, token string) error {
	pc, err := r.cache()
	if err != nil {
		return err
	}
	payload, err := r.a.Paginate(c.Context(), r.op(), r.input(token, 0), r.limit, pagesFor(r.limit))
	if err != nil {
		return err
	}
	cacheList(pc, "bookmarks", payload)
	return emit(r.a, payload, func() string { return postsMarkdown(r.title(), payload) })
}

func (r *bookmarkRun) runNew(c *cobra.Command, peek bool) error {
	a, ctx := r.a, c.Context()
	pc, err := r.cache()
	if err != nil {
		return err
	}
	var seen []string
	have := a.State().Get(r.key(), &seen)

	if !have {
		// First run: the latest --limit, recorded as the baseline.
		payload, err := a.Paginate(ctx, r.op(), r.input("", 0), r.limit, pagesFor(r.limit))
		if err != nil {
			return err
		}
		cacheList(pc, "bookmarks", payload)
		ids := itemIDs(render.Posts(payload))
		if !peek {
			if err := a.State().Set(r.key(), mergeSeen(ids, nil)); err != nil {
				return err
			}
		}
		setMeta(payload, "baseline", true)
		return emit(a, payload, func() string {
			note := "_First --new run: showing the latest bookmarks; they are now the baseline, so the next run shows only newer ones._"
			if peek {
				note = "_First --new run with --peek: nothing recorded; the next --new run will still start from a baseline._"
			}
			return postsMarkdown(r.title()+" · first run", payload) + "\n" + note + "\n"
		})
	}

	seenSet := make(map[string]bool, len(seen))
	for _, id := range seen {
		seenSet[id] = true
	}
	pageSize := newPageSize
	if r.limit < pageSize {
		pageSize = r.limit
	}
	maxPages := r.limit/pageSize + 2

	var fresh []any
	var newIDs []string
	includes := newIncludes()
	token, pages := "", 0
	complete := false
	for pages < maxPages {
		page, err := a.Call(ctx, r.op(), r.input(token, pageSize))
		if err != nil {
			return err
		}
		pages++
		includes.add(page)
		for _, it := range render.Posts(page) {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			id := render.Str(m, "id")
			if seenSet[id] {
				complete = true
				break
			}
			fresh = append(fresh, it)
			newIDs = append(newIDs, id)
		}
		next := render.Str(render.Obj(page, "meta"), "next_token")
		if complete {
			break
		}
		if next == "" {
			complete = true // end of the list: nothing older to find
			break
		}
		if len(fresh) >= r.limit {
			break
		}
		token = next
	}
	truncated := !complete || len(fresh) > r.limit
	if len(fresh) > r.limit {
		fresh = fresh[:r.limit]
	}
	updated := false
	if !truncated && !peek && len(newIDs) > 0 {
		if err := a.State().Set(r.key(), mergeSeen(newIDs, seen)); err != nil {
			return err
		}
		updated = true
	}
	if truncated {
		printer.Note(a.ErrOut, "more than --limit %d new bookmarks: state not updated; raise --limit to see and mark them all", r.limit)
	}

	payload := map[string]any{"data": orEmpty(fresh)}
	if inc := includes.out(); len(inc) > 0 {
		payload["includes"] = inc
	}
	meta := map[string]any{"result_count": len(fresh), "pages": pages, "new": true}
	if truncated {
		meta["truncated"] = true
	}
	payload["meta"] = meta
	cacheList(pc, "bookmarks", payload)

	return emit(a, payload, func() string {
		var b strings.Builder
		switch {
		case len(fresh) == 0:
			fmt.Fprintf(&b, "# %s · nothing new since the last --new run\n", r.title())
		default:
			fmt.Fprintf(&b, "# %s · %d new since the last --new run\n\n", r.title(), len(fresh))
			b.WriteString(render.PostList(fresh, render.NewIndex(payload), render.ListOptions{MaxText: maxListText}))
		}
		switch {
		case truncated:
			fmt.Fprintf(&b, "\n_There are more than --limit %d new bookmarks. Showing the newest %d. State NOT updated, so nothing is lost: re-run with a larger --limit to see all of them and mark them seen._\n", r.limit, len(fresh))
		case peek:
			b.WriteString("\n_--peek: seen set not updated; these will show as new again._\n")
		case updated:
			b.WriteString("\n_Marked as seen._\n")
		}
		return b.String()
	})
}

// mergeSeen puts ids (newest first) in front of old, drops duplicates and
// keeps seenCap entries. It never returns nil (state treats nil as delete).
func mergeSeen(ids, old []string) []string {
	out := make([]string, 0, len(ids)+len(old))
	have := map[string]bool{}
	for _, list := range [][]string{ids, old} {
		for _, id := range list {
			if id == "" || have[id] {
				continue
			}
			have[id] = true
			out = append(out, id)
		}
	}
	if len(out) > seenCap {
		out = out[:seenCap]
	}
	return out
}

func itemIDs(items []any) []string {
	var ids []string
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			if id := render.Str(m, "id"); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func orEmpty(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func setMeta(payload map[string]any, k string, v any) {
	meta, _ := payload["meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		payload["meta"] = meta
	}
	meta[k] = v
}

// includes merges the includes of several pages, de-duplicated by id (by
// media_key for media), in first-seen order.
type includes struct {
	order []string
	items map[string][]any
	seen  map[string]map[string]bool
}

func newIncludes() *includes {
	return &includes{items: map[string][]any{}, seen: map[string]map[string]bool{}}
}

func (m *includes) add(page map[string]any) {
	for kind, v := range render.Obj(page, "includes") {
		arr, ok := v.([]any)
		if !ok {
			continue
		}
		if m.seen[kind] == nil {
			m.seen[kind] = map[string]bool{}
			m.order = append(m.order, kind)
		}
		for _, it := range arr {
			key := ""
			if o, ok := it.(map[string]any); ok {
				key = render.Str(o, "id")
				if kind == "media" || key == "" {
					key = render.Str(o, "media_key")
				}
			}
			if key != "" {
				if m.seen[kind][key] {
					continue
				}
				m.seen[kind][key] = true
			}
			m.items[kind] = append(m.items[kind], it)
		}
	}
}

func (m *includes) out() map[string]any {
	out := map[string]any{}
	for _, k := range m.order {
		out[k] = m.items[k]
	}
	return out
}
