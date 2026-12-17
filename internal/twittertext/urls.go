// Adapted from twitter-text, https://github.com/twitter/twitter-text,
// Apache License 2.0 (https://www.apache.org/licenses/LICENSE-2.0): this
// file re-implements, by hand and without regular expressions, the URL
// rules of twitter-text's extractUrlsWithIndices and its validation
// regexes (preceding characters, domain and TLD matching, short ccTLD
// domains, path/query character sets and endings, t.co slugs, label and
// URL length limits). No twitter-text source file was fetched or copied
// for it: the port was written from knowledge of the library and checked
// against its conformance vectors (internal/cmds/publish/weight_test.go).
// The TLD data it uses is in tlds.go. See THIRD_PARTY_NOTICES.md.

// Package twittertext finds URLs in post text the way X does (a port of
// twitter-text's URL extraction). The post length counter in
// internal/cmds/publish and the cost hint of a preview in internal/app
// both use it, so they always agree on what is a link.
package twittertext

import (
	"strings"
	"unicode"
)

// URL detection, ported from twitter-text's extractUrlsWithIndices (the
// rules X applies when it weighs a URL as 23):
//
//   - with a scheme (http:// or https://, any case): a domain whose last
//     label is a known TLD (tlds.go) or punycode (xn--...), then an
//     optional :port, /path and ?query;
//   - without a scheme: an ASCII domain with a known TLD, not preceded by
//     - _ . or /; "name.cc" (one label and a country-code TLD) counts as a
//     URL only with a path, except name.co and name.tv;
//   - never right after a letter, digit, @, $ or #;
//   - a path or query never ends in sentence punctuation (. , ; : ! ? ' "),
//     an unbalanced ) or similar: those stay outside the URL;
//   - t.co links keep only their alphanumeric slug;
//   - every domain label, punycode-encoded, is at most 63 characters, and
//     the whole URL at most 4096.
//
// Approximations: IDNA mapping is reduced to lower-casing before punycode,
// and the TLD list is twitter-text's published one, so a domain without a
// scheme under a TLD newer than that list is counted character by
// character (X may weigh it 23 if its own list is newer).

// Span is one URL found in a text: rune indexes, End exclusive.
type Span struct{ Start, End int }

// FindURLs returns the URLs in rs, in order, as X detects them.
func FindURLs(rs []rune) []Span {
	var out []Span
	for i := 0; i < len(rs); {
		if end, ok := urlAt(rs, i); ok && end > i {
			out = append(out, Span{i, end})
			i = end
			continue
		}
		i++
	}
	return out
}

func urlAt(rs []rune, i int) (int, bool) {
	if i > 0 && !validURLPreceding(rs[i-1]) {
		return 0, false
	}
	if n := schemeLen(rs, i); n > 0 {
		return urlWithScheme(rs, i, i+n)
	}
	if i > 0 && strings.ContainsRune("-_./", rs[i-1]) {
		return 0, false
	}
	return urlWithoutScheme(rs, i)
}

func validURLPreceding(r rune) bool {
	switch {
	case r < 0x80 && (isASCIIAlnum(r) || r == '@' || r == '$' || r == '#'):
		return false
	case r == '＠' || r == '＃' || isInvalidChar(r):
		return false
	}
	return true
}

func schemeLen(rs []rune, i int) int {
	for _, s := range []string{"https://", "http://"} {
		if hasPrefixFold(rs, i, s) {
			return len(s)
		}
	}
	return 0
}

func hasPrefixFold(rs []rune, i int, s string) bool {
	if i+len(s) > len(rs) {
		return false
	}
	for k, c := range s {
		if unicode.ToLower(rs[i+k]) != c {
			return false
		}
	}
	return true
}

// domain is a parsed host: the rune index where it ends and its labels.
type domain struct {
	end    int
	labels []string
}

func urlWithScheme(rs []rune, start, i int) (int, bool) {
	d, ok := parseDomain(rs, i, false)
	if !ok {
		return 0, false
	}
	end := d.end
	host := strings.ToLower(string(rs[i:end]))
	if host == "t.co" {
		// t.co: only the alphanumeric slug (and a query) belongs to the URL.
		if end < len(rs) && rs[end] == '/' {
			j := end + 1
			for j < len(rs) && j-end-1 < 40 && isASCIIAlnum(rs[j]) {
				j++
			}
			if j > end+1 {
				end = j
				end = parseQuery(rs, end)
			}
		}
		return end, validLength(rs[start:end], d)
	}
	if end+1 < len(rs) && rs[end] == ':' && isASCIIDigit(rs[end+1]) {
		end++
		for end < len(rs) && isASCIIDigit(rs[end]) {
			end++
		}
	}
	end = parsePath(rs, end)
	end = parseQuery(rs, end)
	return end, validLength(rs[start:end], d)
}

func urlWithoutScheme(rs []rune, i int) (int, bool) {
	d, ok := parseDomain(rs, i, true)
	if !ok {
		return 0, false
	}
	end := d.end
	hasPath := end < len(rs) && rs[end] == '/'
	if !hasPath && len(d.labels) == 2 {
		tld := d.labels[1]
		if countryTLD[tld] && tld != "co" && tld != "tv" {
			return 0, false // e.g. "post.py": not linked without a path
		}
	}
	if hasPath {
		end = parsePath(rs, end)
		end = parseQuery(rs, end)
	}
	return end, validLength(rs[i:end], d)
}

// validLength applies twitter-text's limits: each label at most 63
// characters once punycode-encoded, the URL at most 4096.
func validLength(url []rune, d domain) bool {
	n := len(url)
	for _, l := range d.labels {
		pl := punycodeLen(l)
		if pl > 63 {
			return false
		}
		n += pl - len([]rune(l))
	}
	return n <= 4096
}

// parseDomain reads dot-separated labels starting at rs[i] and returns the
// longest domain whose last label is a TLD. ascii restricts labels to
// ASCII letters, digits, Latin accented letters and '-' (a domain without
// a scheme).
func parseDomain(rs []rune, i int, ascii bool) (domain, bool) {
	type lab struct{ start, end int }
	var labels []lab
	j := i
	for {
		s := j
		for j < len(rs) && labelRune(rs[j], ascii) {
			j++
		}
		if j == s {
			break
		}
		labels = append(labels, lab{s, j})
		if j+1 < len(rs) && rs[j] == '.' && labelRune(rs[j+1], ascii) {
			j++
			continue
		}
		break
	}
	// The TLD may be a prefix of the last label when the next character
	// cannot continue a domain (twitter-text's (?=[^0-9a-z@+-]|$)).
	for k := len(labels) - 1; k >= 1; k-- {
		l := labels[k]
		for c := l.end; c > l.start; c-- {
			if c < len(rs) && (isASCIIAlnum(rs[c]) || rs[c] == '@' || rs[c] == '+' || rs[c] == '-') {
				continue
			}
			tld := strings.ToLower(string(rs[l.start:c]))
			if !IsTLD(tld) {
				continue
			}
			d := domain{end: c}
			ok := true
			for m := 0; m < k; m++ {
				s := string(rs[labels[m].start:labels[m].end])
				if !ascii && !validLabel(s, m == k-1) {
					ok = false
					break
				}
				d.labels = append(d.labels, strings.ToLower(s))
			}
			if ok {
				d.labels = append(d.labels, tld)
				return d, true
			}
		}
	}
	return domain{}, false
}

// labelRune reports whether r can appear in a domain label. With a scheme
// twitter-text accepts any character that is not ASCII punctuation (other
// than - and _), a space or a control/invalid/directional character.
func labelRune(r rune, ascii bool) bool {
	if r == '-' {
		return true
	}
	if ascii {
		return isASCIIAlnum(r) || isLatinAccent(r)
	}
	if r == '_' {
		return true
	}
	if r < 0x80 {
		return isASCIIAlnum(r)
	}
	return !unicode.IsSpace(r) && !isInvalidChar(r) && !isDirectional(r) && r != 0x180E
}

// validLabel: a label starts and ends with a domain character; '_' is
// allowed inside subdomains only, '-' inside any label.
func validLabel(s string, isName bool) bool {
	if s == "" {
		return false
	}
	first, last := rune(s[0]), rune(s[len(s)-1])
	if first == '-' || first == '_' || last == '-' || last == '_' {
		return false
	}
	return !(isName && strings.ContainsRune(s, '_'))
}

// URLs returns the URL substrings of s, in order, as X detects them
// (FindURLs), or nil when there are none.
func URLs(s string) []string {
	rs := []rune(s)
	spans := FindURLs(rs)
	if len(spans) == 0 {
		return nil
	}
	out := make([]string, len(spans))
	for i, sp := range spans {
		out[i] = string(rs[sp.Start:sp.End])
	}
	return out
}

// IsTLD reports whether s (lower case) is a TLD twitter-text recognises:
// one of the lists in tlds.go, or punycode (xn--...).
func IsTLD(s string) bool {
	if countryTLD[s] || genericTLD[s] {
		return true
	}
	if strings.HasPrefix(s, "xn--") && len(s) > 4 {
		for _, r := range s[4:] {
			if !(isASCIIAlnum(r) || r == '-') {
				return false
			}
		}
		return true
	}
	return false
}

var countryTLD, genericTLD = func() (map[string]bool, map[string]bool) {
	c, g := map[string]bool{}, map[string]bool{}
	for _, t := range strings.Fields(countryTLDs) {
		c[t] = true
	}
	for _, t := range strings.Fields(genericTLDs) {
		g[t] = true
	}
	return c, g
}()

// parsePath consumes "/path" at rs[i] (if present) and returns the end:
// the path runs over twitter-text's path characters and balanced
// parentheses and ends at its last path-ending character.
func parsePath(rs []rune, i int) int {
	if i >= len(rs) || rs[i] != '/' {
		return i
	}
	end := i + 1 // "/" alone is a valid path
	j := i + 1
	for j < len(rs) {
		r := rs[j]
		if r == '(' {
			k, ok := balancedParens(rs, j)
			if !ok {
				break
			}
			j = k
			end = k
			continue
		}
		if !pathRune(r) {
			break
		}
		j++
		if pathEndRune(r) {
			end = j
		}
	}
	return end
}

// balancedParens matches "(...)" of path characters, with at most one
// nested pair, starting at rs[i] == '('.
func balancedParens(rs []rune, i int) (int, bool) {
	j := i + 1
	depth := 1
	n := 0
	for j < len(rs) {
		r := rs[j]
		switch {
		case r == '(':
			if depth == 2 {
				return 0, false
			}
			depth++
		case r == ')':
			depth--
			if depth == 0 {
				return j + 1, n > 0
			}
		case pathRune(r):
			n++
		default:
			return 0, false
		}
		j++
	}
	return 0, false
}

// parseQuery consumes "?query" at rs[i] when it ends with a query-ending
// character.
func parseQuery(rs []rune, i int) int {
	if i >= len(rs) || rs[i] != '?' {
		return i
	}
	end := i
	for j := i + 1; j < len(rs); j++ {
		r := rs[j]
		if r >= 0x80 || !(isASCIIAlnum(r) || strings.ContainsRune("!?*'@();:&=+$/%#[]-_.,~|", r)) {
			break
		}
		if isASCIIAlnum(r) || strings.ContainsRune("-_&=#/", r) {
			end = j + 1
		}
	}
	return end
}

func pathRune(r rune) bool {
	if r < 0x80 {
		return isASCIIAlnum(r) || strings.ContainsRune("!*';:=+,.$/%#[]-_~|&@", r)
	}
	return r == 0x2013 || isCyrillic(r) || isLatinAccent(r)
}

func pathEndRune(r rune) bool {
	if r < 0x80 {
		return isASCIIAlnum(r) || strings.ContainsRune("+-=_#/", r)
	}
	return isCyrillic(r) || isLatinAccent(r)
}

func isASCIIAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || isASCIIDigit(r)
}

// isInvalidChar: U+FFFE, U+FEFF and U+FFFF (characters X rejects in a
// post) never belong to a URL.
func isInvalidChar(r rune) bool { return r == 0xFFFE || r == 0xFEFF || r == 0xFFFF }

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

func isCyrillic(r rune) bool { return r >= 0x0400 && r <= 0x04FF }

func isDirectional(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) || r == 0x200E || r == 0x200F || r == 0x061C
}

// isLatinAccent is twitter-text's latinAccentChars.
func isLatinAccent(r rune) bool {
	switch {
	case r >= 0xC0 && r <= 0xD6, r >= 0xD8 && r <= 0xF6, r >= 0xF8 && r <= 0x24F,
		r >= 0x300 && r <= 0x36F, r >= 0x1E00 && r <= 0x1EFF:
		return true
	}
	switch r {
	case 0x253, 0x254, 0x256, 0x257, 0x259, 0x25B, 0x263, 0x268, 0x26F, 0x272, 0x289, 0x28B, 0x2BB:
		return true
	}
	return false
}

// punycodeLen is the length of a label in its ASCII (IDNA) form: the label
// itself when ASCII, else "xn--" + its RFC 3492 encoding.
func punycodeLen(label string) int {
	ascii := true
	for i := 0; i < len(label); i++ {
		if label[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return len(label)
	}
	return 4 + len(punyEncode([]rune(strings.ToLower(label))))
}

// punyEncode is the RFC 3492 encoder.
func punyEncode(input []rune) string {
	const (
		base        = 36
		tmin        = 1
		tmax        = 26
		skew        = 38
		damp        = 700
		initialBias = 72
		initialN    = 128
	)
	digit := func(d int) byte {
		if d < 26 {
			return byte('a' + d)
		}
		return byte('0' + d - 26)
	}
	adapt := func(delta, numPoints int, first bool) int {
		if first {
			delta /= damp
		} else {
			delta /= 2
		}
		delta += delta / numPoints
		k := 0
		for delta > ((base-tmin)*tmax)/2 {
			delta /= base - tmin
			k += base
		}
		return k + (base-tmin+1)*delta/(delta+skew)
	}
	var out []byte
	for _, r := range input {
		if r < 0x80 {
			out = append(out, byte(r))
		}
	}
	b := len(out)
	h := b
	if b > 0 {
		out = append(out, '-')
	}
	n, delta, bias := initialN, 0, initialBias
	for h < len(input) {
		m := rune(0x7FFFFFFF)
		for _, r := range input {
			if int(r) >= n && r < m {
				m = r
			}
		}
		delta += (int(m) - n) * (h + 1)
		n = int(m)
		for _, r := range input {
			if int(r) < n {
				delta++
			}
			if int(r) == n {
				q := delta
				for k := base; ; k += base {
					t := k - bias
					if t < tmin {
						t = tmin
					} else if t > tmax {
						t = tmax
					}
					if q < t {
						break
					}
					out = append(out, digit(t+(q-t)%(base-t)))
					q = (q - t) / (base - t)
				}
				out = append(out, digit(q))
				bias = adapt(delta, h+1, h == b)
				delta = 0
				h++
			}
		}
		delta++
		n++
	}
	return string(out)
}
