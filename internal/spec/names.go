package spec

import (
	"strings"
	"unicode"
)

// ReservedFlags are the flag names every generated command already has:
// the root's persistent flags and the generic runner's own flags. A
// parameter whose natural flag name is in this list gets a prefixed name
// (see assignFlags). cmd has a test that keeps this list and the flags it
// really defines in step.
var ReservedFlags = []string{
	// persistent (root)
	"json", "auth", "dry-run", "yes", "wait", "verbose",
	// cobra
	"help", "version",
	// generic runner
	"param", "strict", "body", "set", "form", "file",
	"all", "max-pages", "limit",
	"max-events", "duration", "output",
}

// Kebab converts an operationId, tag or parameter name to kebab-case:
// "getUsersBookmarks" -> "get-users-bookmarks", "Direct Messages" ->
// "direct-messages", "tweet.fields" -> "tweet-fields". Digits stay attached
// to the word before them ("streamPostsSample10" -> "stream-posts-sample10").
func Kebab(s string) string {
	rs := []rune(s)
	var b strings.Builder
	dash := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	for i, r := range rs {
		switch {
		case r == ' ' || r == '_' || r == '.' || r == '-' || r == '/':
			dash()
		case unicode.IsUpper(r):
			if i > 0 {
				prev := rs[i-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					dash()
				}
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return strings.Trim(b.String(), "-")
}

// FlagName is the natural CLI flag for a parameter: '_' and '.' become '-'.
func FlagName(param string) string {
	return strings.NewReplacer("_", "-", ".", "-").Replace(param)
}

// assignFlags gives every parameter of one operation a unique flag name
// that does not clash with ReservedFlags. Deterministic:
//
//  1. a parameter keeps its natural FlagName when that name is not reserved
//     and no other parameter of the operation has the same natural name;
//  2. every other parameter, in spec order, gets "<in>-<natural>" (for
//     example "query-dry-run"), and if that is taken too, a "-2", "-3", ...
//     suffix.
//
// `-p name=value` always addresses a parameter by its spec name, so every
// parameter stays reachable whatever its flag is.
func assignFlags(params []Param) {
	reserved := map[string]bool{}
	for _, f := range ReservedFlags {
		reserved[f] = true
	}
	natural := map[string]int{}
	for _, p := range params {
		natural[FlagName(p.Name)]++
	}
	used := map[string]bool{}
	for f := range reserved {
		used[f] = true
	}
	pending := []int{}
	for i := range params {
		n := FlagName(params[i].Name)
		if !reserved[n] && natural[n] == 1 {
			params[i].Flag = n
			used[n] = true
		} else {
			pending = append(pending, i)
		}
	}
	for _, i := range pending {
		base := params[i].In + "-" + FlagName(params[i].Name)
		f := base
		for k := 2; used[f]; k++ {
			f = base + "-" + itoa(k)
		}
		params[i].Flag = f
		used[f] = true
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}

// levenshtein is the edit distance between a and b.
func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
