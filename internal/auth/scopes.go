package auth

import (
	"sort"
	"strings"
)

// Least-privilege OAuth 2.0 scope selection. Every scope name here exists
// in the X OpenAPI spec (2.175, components.securitySchemes.OAuth2UserToken);
// a test checks them against the embedded spec.

// OfflineAccess asks for a refresh token.
const OfflineAccess = "offline.access"

// MinimalScopes is what `xcli auth login` requests with no scope flag
// (offline.access is added separately unless --no-refresh).
var MinimalScopes = []string{"tweet.read", "users.read"}

// PresetNames lists the feature presets in display order.
var PresetNames = []string{"read", "post", "bookmarks", "likes", "follows", "lists", "dm", "blocks", "mutes", "spaces", "media", "moderation"}

// ScopePresets maps a feature to the scopes it needs. Every preset includes
// tweet.read + users.read: nearly every user-context endpoint lists them and
// resolving `me` needs users.read.
var ScopePresets = map[string][]string{
	"read":       {"tweet.read", "users.read"},
	"post":       {"tweet.read", "users.read", "tweet.write"},
	"bookmarks":  {"tweet.read", "users.read", "bookmark.read", "bookmark.write"},
	"likes":      {"tweet.read", "users.read", "like.read", "like.write"},
	"follows":    {"tweet.read", "users.read", "follows.read", "follows.write"},
	"lists":      {"tweet.read", "users.read", "list.read", "list.write"},
	"dm":         {"tweet.read", "users.read", "dm.read", "dm.write"},
	"blocks":     {"tweet.read", "users.read", "block.read", "block.write"},
	"mutes":      {"tweet.read", "users.read", "mute.read", "mute.write"},
	"spaces":     {"tweet.read", "users.read", "space.read"},
	"media":      {"tweet.read", "users.read", "media.write"},
	"moderation": {"tweet.read", "users.read", "tweet.moderate.write"},
}

// ScopeDescriptions are the spec's descriptions (spec 2.175), shown by
// `xcli auth scopes`; the registry exposes scope names only.
var ScopeDescriptions = map[string]string{
	"block.read":           "View accounts you have blocked.",
	"block.write":          "Block and unblock accounts on your behalf.",
	"bookmark.read":        "Read your bookmarked Posts.",
	"bookmark.write":       "Create and delete your bookmarks.",
	"broadcast.read":       "View your live broadcasts and their chat.",
	"broadcast.write":      "Manage your live broadcasts and send chat messages on your behalf.",
	"calls.join":           "Join X calls for you, and listen, speak, send chat messages, and admit people who ask to join.",
	"calls.read":           "View your X calls and the calls on your calendar.",
	"calls.write":          "Start, schedule, change, and cancel X calls for you, and answer invitations.",
	"developer.read":       "View your developer accounts, apps, and settings.",
	"developer.write":      "Create and manage your X Developer Platform account.",
	"dm.read":              "Read all your Direct Messages.",
	"dm.write":             "Send and manage your Direct Messages.",
	"follows.read":         "View accounts you follow and accounts following you.",
	"follows.write":        "Follow and unfollow accounts on your behalf.",
	"like.read":            "View Posts you have liked and likes you can see.",
	"like.write":           "Like and unlike Posts on your behalf.",
	"list.read":            "View Lists, members, and followers of Lists you created or are a member of.",
	"list.write":           "Create and manage Lists on your behalf.",
	"media.library.read":   "View your media library, its analytics, and its monetization settings.",
	"media.library.write":  "Add media to your media library and manage its monetization settings.",
	"media.write":          "Upload media, such as photos and videos, on your behalf.",
	"mute.read":            "View accounts you have muted.",
	"mute.write":           "Mute and unmute accounts on your behalf.",
	"offline.access":       "Request a refresh token for the app.",
	"saved_search.read":    "View your saved searches.",
	"saved_search.write":   "Create and delete saved searches for you.",
	"settings.read":        "View your account settings.",
	"settings.write":       "Change your account settings for you.",
	"space.read":           "View all Spaces you have access to.",
	"timeline.read":        "View all Custom Timelines you can see.",
	"tweet.moderate.write": "Hide and unhide replies to your posts.",
	"tweet.read":           "View all posts you can see, including those from protected accounts.",
	"tweet.write":          "Create and repost on your behalf.",
	"users.read":           "View any account you can see, including protected accounts.",
	"users.write":          "Update your profile, including your name, bio, profile image, and banner.",
}

// IsReadScope reports whether s grants read access only (or is
// offline.access, which grants none).
func IsReadScope(s string) bool { return strings.HasSuffix(s, ".read") || s == OfflineAccess }

// ReadOnlyScopes keeps the read scopes (and offline.access) of scopes.
func ReadOnlyScopes(scopes []string) []string {
	var out []string
	for _, s := range scopes {
		if IsReadScope(s) {
			out = append(out, s)
		}
	}
	return out
}

// UnionScopes returns the sorted, de-duplicated union of the lists.
func UnionScopes(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, s := range l {
			if s != "" && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// MissingFrom returns the scopes of need not in have (order of need).
func MissingFrom(need, have []string) []string {
	h := map[string]bool{}
	for _, s := range have {
		h[s] = true
	}
	var out []string
	for _, s := range need {
		if !h[s] {
			out = append(out, s)
		}
	}
	return out
}

// CoveredPresets lists the presets whose scopes are all granted.
func CoveredPresets(granted []string) []string {
	var out []string
	for _, p := range PresetNames {
		if len(MissingFrom(ScopePresets[p], granted)) == 0 {
			out = append(out, p)
		}
	}
	return out
}

// ScopeResource is the part of a scope before its access level
// ("bookmark.write" -> "bookmark", "tweet.moderate.write" -> "tweet.moderate").
func ScopeResource(s string) string {
	if i := strings.LastIndexByte(s, '.'); i > 0 {
		return s[:i]
	}
	return s
}

// GroupScopes groups scopes by resource: {"bookmark": ["read","write"]}.
func GroupScopes(scopes []string) map[string][]string {
	out := map[string][]string{}
	for _, s := range scopes {
		r := ScopeResource(s)
		lvl := strings.TrimPrefix(s, r+".")
		if lvl == s {
			lvl = ""
		}
		out[r] = append(out[r], lvl)
	}
	for _, v := range out {
		sort.Strings(v)
	}
	return out
}
