// Package render turns X API v2 payloads into the compact markdown that
// xcli prints for humans and for AI agents. Payloads are decoded JSON
// (map[string]any, numbers possibly json.Number); every reader here accepts
// both spellings X uses for the same key depending on the parameter style
// of the request (post.fields vs tweet.fields): note_post/note_tweet,
// referenced_posts/referenced_tweets, includes.posts/includes.tweets,
// edit_history_post_ids/edit_history_tweet_ids, pinned_post_id/
// pinned_tweet_id.
package render

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Str returns the first of keys that holds a non-empty string.
func Str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// Obj returns the first of keys that holds an object, or nil.
func Obj(m map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if o, ok := m[k].(map[string]any); ok {
			return o
		}
	}
	return nil
}

// List returns the first of keys that holds an array, or nil.
func List(m map[string]any, keys ...string) []any {
	for _, k := range keys {
		if l, ok := m[k].([]any); ok {
			return l
		}
	}
	return nil
}

// Int returns the numeric value under key and whether there was one.
func Int(m map[string]any, key string) (int64, bool) {
	switch v := m[key].(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
		if f, err := v.Float64(); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(v), true
	case int:
		return int64(v), true
	case int64:
		return v, true
	case string:
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

// Bool returns the boolean under key (false when absent).
func Bool(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

// NoteText returns the long-form body of a post (note_post.text or the
// legacy note_tweet.text) and the object it came from, or "" and nil.
func NoteText(post map[string]any) (string, map[string]any) {
	n := Obj(post, "note_post", "note_tweet")
	if n == nil {
		return "", nil
	}
	return Str(n, "text"), n
}

// Ref is one entry of referenced_posts / referenced_tweets.
type Ref struct {
	Type string // replied_to | quoted | reposted (legacy: retweeted)
	ID   string
}

// RefPosts returns the posts a post refers to.
func RefPosts(post map[string]any) []Ref {
	var out []Ref
	for _, v := range List(post, "referenced_posts", "referenced_tweets") {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if id := Str(m, "id"); id != "" {
			out = append(out, Ref{Type: Str(m, "type"), ID: id})
		}
	}
	return out
}

// IncludedPosts returns includes.posts and includes.tweets together.
func IncludedPosts(payload map[string]any) []any {
	inc := Obj(payload, "includes")
	if inc == nil {
		return nil
	}
	return append(append([]any(nil), List(inc, "posts")...), List(inc, "tweets")...)
}

// Posts returns the posts of a payload's data: an array as is, a single
// object as a one-element slice, anything else nil.
func Posts(payload map[string]any) []any {
	switch d := payload["data"].(type) {
	case []any:
		return d
	case map[string]any:
		return []any{d}
	}
	return nil
}

// Index looks up the objects a payload's includes carry.
type Index struct {
	Users map[string]map[string]any // by id
	Posts map[string]map[string]any // by id
	Media map[string]map[string]any // by media_key
}

// NewIndex indexes payload.includes (users, posts or tweets, media).
func NewIndex(payload map[string]any) *Index {
	ix := &Index{
		Users: map[string]map[string]any{},
		Posts: map[string]map[string]any{},
		Media: map[string]map[string]any{},
	}
	if payload == nil {
		return ix
	}
	inc := Obj(payload, "includes")
	for _, v := range List(inc, "users") {
		if m, ok := v.(map[string]any); ok {
			ix.Users[Str(m, "id")] = m
		}
	}
	for _, v := range IncludedPosts(payload) {
		if m, ok := v.(map[string]any); ok {
			ix.Posts[Str(m, "id")] = m
		}
	}
	for _, v := range List(inc, "media") {
		if m, ok := v.(map[string]any); ok {
			ix.Media[Str(m, "media_key")] = m
		}
	}
	return ix
}

// Handle returns the username of the user with id, or "".
func (ix *Index) Handle(id string) string {
	if ix == nil || id == "" {
		return ""
	}
	return Str(ix.Users[id], "username")
}

// Author returns the author's (name, handle) of a post; both are "" when
// the payload did not include the user.
func (ix *Index) Author(post map[string]any) (name, handle string) {
	if ix == nil {
		return "", ""
	}
	u := ix.Users[Str(post, "author_id")]
	return Str(u, "name"), Str(u, "username")
}

// PostURL is the canonical URL of a post. Without a known handle it uses
// the handle-less form x.com/i/status/<id>, which X redirects.
func PostURL(handle, id string) string {
	if handle == "" {
		handle = "i"
	}
	return "https://x.com/" + handle + "/status/" + id
}

// PostText returns the text of a post: the long-form body when present,
// else the plain text, with t.co links replaced by their expanded URLs
// where the entities say so.
func PostText(post map[string]any) string {
	if body, note := NoteText(post); body != "" {
		return ExpandURLs(body, Obj(note, "entities"))
	}
	return ExpandURLs(Str(post, "text"), Obj(post, "entities"))
}

// ExpandURLs replaces each entities.urls[].url found in text with its
// expanded_url (unwound_url when there is no expanded one).
func ExpandURLs(text string, entities map[string]any) string {
	if text == "" || entities == nil {
		return text
	}
	var pairs []string
	for _, v := range List(entities, "urls") {
		u, ok := v.(map[string]any)
		if !ok {
			continue
		}
		short, long := Str(u, "url"), Str(u, "expanded_url", "unwound_url")
		if short != "" && long != "" && short != long {
			pairs = append(pairs, short, long)
		}
	}
	if len(pairs) == 0 {
		return text
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// Time formats an ISO 8601 timestamp as "2006-01-02 15:04Z" (UTC). An
// unparseable value is returned unchanged.
func Time(s string) string {
	if s == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format("2006-01-02 15:04") + "Z"
		}
	}
	return s
}

// Truncate shortens s to at most max runes (0 = no limit), adding an
// ellipsis when it cuts.
func Truncate(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:max]), " \n") + "…"
}

// Quote prefixes every line of s with "> " (and indent).
func Quote(s, indent string) string {
	s = strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(indent+"> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

// Count formats an integer with thousands separators ("12,345").
func Count(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		s = "-" + s
	}
	return s
}
