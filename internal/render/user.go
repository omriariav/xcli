package render

import (
	"fmt"
	"strings"
)

// userURL returns the expanded profile URL (entities.url.urls) when the
// payload has it, else the url field.
func userURL(u map[string]any) string {
	for _, v := range List(Obj(Obj(u, "entities"), "url"), "urls") {
		if m, ok := v.(map[string]any); ok {
			if x := Str(m, "expanded_url", "unwound_url"); x != "" {
				return x
			}
		}
	}
	return Str(u, "url")
}

// userBio returns description with t.co links expanded.
func userBio(u map[string]any) string {
	return ExpandURLs(Str(u, "description"), Obj(Obj(u, "entities"), "description"))
}

// User renders a profile card. Fields the payload lacks are left out.
func User(u map[string]any) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	name, handle := Str(u, "name"), Str(u, "username")
	if name == "" {
		name = handle
	}
	line(fmt.Sprintf("# %s (@%s)", name, handle))
	line("")
	line("- **ID:** " + Str(u, "id"))
	if handle != "" {
		line("- **Profile:** https://x.com/" + handle)
	}
	if bio := strings.TrimSpace(userBio(u)); bio != "" {
		line("- **Bio:** " + strings.ReplaceAll(bio, "\n", " "))
	}
	if s := Str(u, "location"); s != "" {
		line("- **Location:** " + s)
	}
	if s := userURL(u); s != "" {
		line("- **URL:** " + s)
	}
	if s := Str(u, "created_at"); s != "" {
		line("- **Created:** " + s)
	}
	if v, ok := u["verified"].(bool); ok || Str(u, "verified_type") != "" {
		s := "no"
		if v {
			s = "yes"
		}
		if t := Str(u, "verified_type"); t != "" && t != "none" {
			s += " (" + t + ")"
		}
		line("- **Verified:** " + s)
	}
	if Bool(u, "protected") {
		line("- **Protected:** yes")
	}
	if pm := Obj(u, "public_metrics"); pm != nil {
		var parts []string
		for _, f := range []struct{ key, label string }{
			{"followers_count", "followers"}, {"following_count", "following"},
			{"tweet_count", "posts"}, {"listed_count", "listed"},
		} {
			if n, ok := Int(pm, f.key); ok {
				parts = append(parts, Count(n)+" "+f.label)
			}
		}
		if n, ok := Int(pm, "post_count"); ok {
			parts = append(parts, Count(n)+" posts")
		}
		if len(parts) > 0 {
			line("- **Counts:** " + strings.Join(parts, " · "))
		}
	}
	if s := Str(u, "pinned_post_id", "pinned_tweet_id"); s != "" {
		line("- **Pinned post:** " + s)
	}
	return b.String()
}

// UserList renders users compactly, one numbered entry each:
//
//  1. Name (@handle) · id · 1,234 followers
//     bio
func UserList(users []any) string {
	var b strings.Builder
	n := 0
	for _, v := range users {
		u, ok := v.(map[string]any)
		if !ok {
			continue
		}
		n++
		head := fmt.Sprintf("%s (@%s) · %s", Str(u, "name"), Str(u, "username"), Str(u, "id"))
		if f, ok := Int(Obj(u, "public_metrics"), "followers_count"); ok {
			head += " · " + Count(f) + " followers"
		}
		fmt.Fprintf(&b, "%d. %s\n", n, head)
		if bio := strings.TrimSpace(userBio(u)); bio != "" {
			b.WriteString("   " + strings.ReplaceAll(bio, "\n", " ") + "\n")
		}
	}
	if n == 0 {
		return "_No users._\n"
	}
	return b.String()
}
