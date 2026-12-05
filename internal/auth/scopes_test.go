package auth

import (
	"fmt"
	"testing"
)

func TestScopeHelpers(t *testing.T) {
	cases := []struct {
		name, got, want string
	}{
		{"readonly", fmt.Sprint(ReadOnlyScopes([]string{"tweet.read", "tweet.write", "tweet.moderate.write", "offline.access", "bookmark.read"})), "[tweet.read offline.access bookmark.read]"},
		{"union", fmt.Sprint(UnionScopes([]string{"b", "a"}, []string{"a", "", "c"})), "[a b c]"},
		{"missing", fmt.Sprint(MissingFrom([]string{"a", "b", "c"}, []string{"b"})), "[a c]"},
		{"resource", ScopeResource("tweet.moderate.write") + " " + ScopeResource("offline.access"), "tweet.moderate offline"},
		{"group", fmt.Sprint(GroupScopes([]string{"like.write", "like.read", "tweet.moderate.write"})), "map[like:[read write] tweet.moderate:[write]]"},
		{"covered", fmt.Sprint(CoveredPresets([]string{"tweet.read", "users.read", "space.read", "like.read"})), "[read spaces]"},
		{"covered none", fmt.Sprint(CoveredPresets(nil)), "[]"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
}
