package render

import (
	"fmt"
	"strings"
)

// Metrics formats public_metrics as "12 likes · 3 reposts · 1 replies ·
// 0 quotes", or "" when the post has none. Zero is shown (it is data).
func Metrics(post map[string]any) string {
	pm := Obj(post, "public_metrics")
	if pm == nil {
		return ""
	}
	n := func(keys ...string) int64 {
		for _, k := range keys {
			if v, ok := Int(pm, k); ok {
				return v
			}
		}
		return 0
	}
	return fmt.Sprintf("%d likes · %d reposts · %d replies · %d quotes",
		n("like_count"), n("retweet_count", "repost_count"), n("reply_count"), n("quote_count"))
}

// ArticleURL finds the expanded article URL in a post's entities.urls.
func ArticleURL(post map[string]any) string {
	for _, v := range List(Obj(post, "entities"), "urls") {
		if u, ok := v.(map[string]any); ok {
			if x := Str(u, "expanded_url", "unwound_url"); strings.Contains(x, "/i/article/") {
				return x
			}
		}
	}
	return ""
}

var refLabels = map[string]string{"replied_to": "Replying to", "quoted": "Quoting", "reposted": "Reposting", "retweeted": "Reposting"}

// Post renders one post in full: header (Tweet or Article) with author,
// URL, time and metrics, the text (the long-form body when present), the
// article title and fallback note when the body is not exposed, the posts
// it refers to, and its media with alt text. ix may be nil.
func Post(post map[string]any, ix *Index) string {
	if ix == nil {
		ix = NewIndex(nil)
	}
	id := Str(post, "id")
	name, handle := ix.Author(post)
	if handle == "" {
		handle = "unknown"
	}
	if name == "" {
		name = handle
	}
	// The URL never carries the placeholder handle.
	urlHandle := handle
	if urlHandle == "unknown" {
		urlHandle = ""
	}
	postURL := PostURL(urlHandle, id)

	article := Obj(post, "article")
	isArticle := len(article) > 0
	articleURL := ""
	if isArticle {
		articleURL = ArticleURL(post)
	}

	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }

	kind := "Tweet"
	if isArticle {
		kind = "Article"
	}
	line(fmt.Sprintf("# %s by %s (@%s)", kind, name, handle))
	line("")
	line("**URL:** " + postURL)
	if articleURL != "" {
		line("**Article URL:** " + articleURL)
	}
	if t := Str(post, "created_at"); t != "" {
		line("**Posted:** " + t)
	}
	if m := Metrics(post); m != "" {
		line("**Metrics:** " + m)
	}
	line("")

	if isArticle {
		title := Str(article, "title")
		if title == "" {
			title = Str(post, "article_title")
		}
		if title == "" {
			title = "(untitled article)"
		}
		line("## Article: " + title)
		line("")
		if body, note := NoteText(post); body != "" {
			line(ExpandURLs(body, Obj(note, "entities")))
		} else if articleURL != "" {
			line("_Article body is not exposed by the X API v2 — only the title is returned. Open the Article URL above to read the full body._")
		} else {
			line("_Article body is not exposed by the X API v2 — only the title is returned. The wrapping tweet does not include the article's expanded URL; open " + postURL + " on the web to follow the article link._")
		}
		line("")
		if wrapper := strings.TrimSpace(Str(post, "text")); wrapper != "" {
			line("### Wrapping tweet text")
			line("")
			line(Quote(wrapper, ""))
			line("")
		}
	} else {
		line("## Text")
		line("")
		line(Quote(PostText(post), ""))
		line("")
	}

	for _, r := range RefPosts(post) {
		label := refLabels[r.Type]
		if label == "" {
			label = r.Type
		}
		ref := ix.Posts[r.ID]
		refHandle := ""
		if ref != nil {
			refHandle = ix.Handle(Str(ref, "author_id"))
		}
		if refHandle == "" && r.Type == "replied_to" {
			refHandle = ix.Handle(Str(post, "in_reply_to_user_id"))
		}
		if refHandle != "" {
			line("## " + label + " @" + refHandle)
		} else {
			line("## " + label + " post " + r.ID)
		}
		line("")
		line("**URL:** " + PostURL(refHandle, r.ID))
		if ref != nil {
			line("")
			line(Quote(PostText(ref), ""))
		}
		line("")
	}

	if att := Obj(post, "attachments"); att != nil {
		var items []string
		for _, k := range List(att, "media_keys") {
			key, _ := k.(string)
			m := ix.Media[key]
			if m == nil {
				continue
			}
			mtype := Str(m, "type")
			if mtype == "" {
				mtype = "media"
			}
			u := Str(m, "url", "preview_image_url")
			if u == "" {
				u = "(no url)"
			}
			s := "- " + mtype + ": " + u
			if alt := Str(m, "alt_text"); alt != "" {
				s += " — alt: " + alt
			}
			items = append(items, s)
		}
		if len(items) > 0 {
			line("## Media")
			line("")
			for _, s := range items {
				line(s)
			}
			line("")
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

// ListOptions tunes PostList.
type ListOptions struct {
	// MaxText truncates each post's text to this many runes (0 = no limit).
	MaxText int
	// Followers shows the author's follower count when supplied.
	Followers bool
}

// PostList renders posts compactly, one numbered entry each:
//
//  1. @handle · 2026-12-05 14:03Z · [reply] · 12 likes · 3 reposts · ...
//     > text
//     https://x.com/handle/status/ID
//
// Posts that carry only an id (bookmark folders) render as the id and URL.
func PostList(posts []any, ix *Index, opt ListOptions) string {
	if ix == nil {
		ix = NewIndex(nil)
	}
	if len(posts) == 0 {
		return "_No posts._\n"
	}
	var b strings.Builder
	n := 0
	for _, v := range posts {
		p, ok := v.(map[string]any)
		if !ok {
			continue
		}
		n++
		id := Str(p, "id")
		_, handle := ix.Author(p)
		head := "@" + handle
		if handle == "" {
			head = "post " + id
		}
		parts := []string{head}
		if opt.Followers {
			user := ix.Users[Str(p, "author_id")]
			if n, ok := Int(Obj(user, "public_metrics"), "followers_count"); ok {
				parts = append(parts, Count(n)+" followers")
			}
		}
		if t := Time(Str(p, "created_at")); t != "" {
			parts = append(parts, t)
		}
		if tag := refTag(p); tag != "" {
			parts = append(parts, tag)
		}
		if m := Metrics(p); m != "" {
			parts = append(parts, m)
		}
		fmt.Fprintf(&b, "%d. %s\n", n, strings.Join(parts, " · "))
		if text := PostText(p); strings.TrimSpace(text) != "" {
			b.WriteString(Quote(Truncate(text, opt.MaxText), "   ") + "\n")
		}
		b.WriteString("   " + PostURL(handle, id) + "\n")
	}
	if n == 0 {
		return "_No posts._\n"
	}
	return b.String()
}

// refTag marks replies, quotes and reposts: "[reply]", "[quote]",
// "[repost]".
func refTag(post map[string]any) string {
	var tags []string
	for _, r := range RefPosts(post) {
		switch r.Type {
		case "replied_to":
			tags = append(tags, "[reply]")
		case "quoted":
			tags = append(tags, "[quote]")
		case "reposted", "retweeted":
			tags = append(tags, "[repost]")
		}
	}
	return strings.Join(tags, " ")
}
