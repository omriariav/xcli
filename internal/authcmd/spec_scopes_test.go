package authcmd

import (
	"testing"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/spec"
)

// Every preset scope, minimal scope and description must exist in the
// embedded spec: no invented scope names.
func TestPresetScopesExistInSpec(t *testing.T) {
	reg, err := spec.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, _, scopes := reg.Security()
	known := map[string]bool{}
	for _, s := range scopes {
		known[s] = true
	}
	check := func(where, s string) {
		if !known[s] {
			t.Errorf("%s: scope %q is not in the spec", where, s)
		}
	}
	for _, p := range auth.PresetNames {
		if len(auth.ScopePresets[p]) == 0 {
			t.Errorf("preset %s is empty", p)
		}
		for _, s := range auth.ScopePresets[p] {
			check("preset "+p, s)
		}
	}
	for _, s := range append(auth.MinimalScopes, auth.OfflineAccess) {
		check("minimal", s)
	}
	for s := range auth.ScopeDescriptions {
		check("descriptions", s)
	}
	for _, s := range scopes {
		if auth.ScopeDescriptions[s] == "" {
			t.Errorf("spec scope %q has no description", s)
		}
	}
	if len(auth.ScopePresets) != len(auth.PresetNames) {
		t.Errorf("PresetNames and ScopePresets disagree")
	}
	// The operations the presets are meant for need no more than the preset.
	for preset, op := range map[string]string{"bookmarks": "createUsersBookmark", "likes": "likePost", "post": "createPosts",
		"follows": "followUser", "mutes": "muteUser", "spaces": "getSpacesById", "lists": "createLists", "media": "mediaUpload", "moderation": "hidePostsReply"} {
		o, err := reg.Get(op)
		if err != nil {
			t.Errorf("%s: %v", op, err)
			continue
		}
		if miss := auth.MissingFrom(o.Scopes, auth.ScopePresets[preset]); len(miss) > 0 {
			t.Errorf("preset %s lacks %v needed by %s", preset, miss, op)
		}
	}
}
