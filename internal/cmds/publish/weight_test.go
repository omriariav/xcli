// Third-party material: twitter-text, https://github.com/twitter/twitter-text,
// Apache License 2.0 (https://www.apache.org/licenses/LICENSE-2.0).
// The texts and expected weighted lengths in TestConformance are taken from
// conformance/validate.yml, fetched from
// https://raw.githubusercontent.com/twitter/twitter-text/master/conformance/validate.yml
// on 2026-12-05 (sections WeightedTweetsCounterTest,
// WeightedTweetsWithDiscountedEmojiCounterTest and
// UnicodeDirectionalMarkerCounterTest; long repetitive texts are rebuilt
// with strings.Repeat to the same content). See THIRD_PARTY_NOTICES.md.

package publish

import (
	"strings"
	"testing"
)

// TestConformance runs twitter-text's own weighted-length vectors
// (conformance/validate.yml: WeightedTweetsCounterTest cases without emoji,
// WeightedTweetsWithDiscountedEmojiCounterTest, UnicodeDirectionalMarker
// CounterTest). overcount is how much more this counter reports on purpose:
// the two texts written in NFD (A + U+0301), which X normalises first.
func TestConformance(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		want      int
		valid     bool
		overcount int
	}{
		{"Regular Tweet with url", "Hi http://test.co", 26, true, 0},
		{"Just url", "http://test.co", 23, true, 0},
		{"Long tweet, overflow at char index 280", "285 chars" + strings.Repeat("-xxxxxxxxxx", 25) + "-", 285, false, 0},
		{"Long tweet with url in the middle, overflow at char index 284", "285 chars- http://www.twitter.com/jack " + strings.Repeat("x", 10) + strings.Repeat("-xxxxxxxxxx", 23) + "-", 299, false, 0},
		{"Long tweet with url at the end, overflow at char index 265", strings.Repeat("x", 10) + strings.Repeat("-xxxxxxxxxx", 23) + "- http://www.twitter.com/jack ", 289, false, 0},
		{"10 url string, no overflow", "https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha https://www.twitter.com/aloha ", 240, true, 0},
		{"160 CJK char, overflow at char index 140", "\u6545\u4EBA\u897F\u8F9E\u9EC4\u9E64\u697C\uFF0C\u70DF\u82B1\u4E09\u6708\u4E0B\u626C\u5DDE\u3002\u5B64\u5E06\u8FDC\u5F71\u78A7\u7A7A\u5C3D\uFF0C\u552F\u89C1\u957F\u6C5F\u5929\u9645\u6D41\u3002\u6731\u96C0\u6865\u8FB9\u91CE\u8349\u82B1\uFF0C\u4E4C\u8863\u5DF7\u53E3\u5915\u9633\u659C\u3002\u65E7\u65F6\u738B\u8C22\u5802\u524D\u71D5\uFF0C\u98DE\u5165\u5BFB\u5E38\u767E\u59D3\u5BB6\u3002\u671D\u8F9E\u767D\u5E1D\u5F69\u4E91\u95F4\uFF0C\u5343\u91CC\u6C5F\u9675\u4E00\u65E5\u8FD8\u3002\u4E24\u5CB8\u733F\u58F0\u557C\u4E0D\u4F4F\uFF0C\u8F7B\u821F\u5DF2\u8FC7\u4E07\u91CD\u5C71\u3002\u6CEA\u6E7F\u7F57\u5DFE\u68A6\u4E0D\u6210\uFF0C\u591C\u6DF1\u524D\u6BBF\u6309\u6B4C\u58F0\u3002\u7EA2\u989C\u672A\u8001\u6069\u5148\u65AD\uFF0C\u659C\u501A\u85B0\u7B3C\u5750\u5230\u660E\u3002\u72EC\u5728\u5F02\u4E61\u4E3A\u5F02\u5BA2\uFF0C\u6BCF\u9022\u4F73\u8282\u500D\u601D\u4EB2\u3002\u9065\u77E5\u5144\u5F1F\u767B\u9AD8\u5904\uFF0C\u904D\u63D2\u8331\u8438\u5C11\u4E00\u4EBA\u3002", 320, false, 0},
		{"160 emoji char, overflow at char index 140", strings.Repeat("\U0001F637", 160), 320, false, 0},
		{"3 latin char + 160 CJK char, overflow at char index 141", "the\u6545\u4EBA\u897F\u8F9E\u9EC4\u9E64\u697C\uFF0C\u70DF\u82B1\u4E09\u6708\u4E0B\u626C\u5DDE\u3002\u5B64\u5E06\u8FDC\u5F71\u78A7\u7A7A\u5C3D\uFF0C\u552F\u89C1\u957F\u6C5F\u5929\u9645\u6D41\u3002\u6731\u96C0\u6865\u8FB9\u91CE\u8349\u82B1\uFF0C\u4E4C\u8863\u5DF7\u53E3\u5915\u9633\u659C\u3002\u65E7\u65F6\u738B\u8C22\u5802\u524D\u71D5\uFF0C\u98DE\u5165\u5BFB\u5E38\u767E\u59D3\u5BB6\u3002\u671D\u8F9E\u767D\u5E1D\u5F69\u4E91\u95F4\uFF0C\u5343\u91CC\u6C5F\u9675\u4E00\u65E5\u8FD8\u3002\u4E24\u5CB8\u733F\u58F0\u557C\u4E0D\u4F4F\uFF0C\u8F7B\u821F\u5DF2\u8FC7\u4E07\u91CD\u5C71\u3002\u6CEA\u6E7F\u7F57\u5DFE\u68A6\u4E0D\u6210\uFF0C\u591C\u6DF1\u524D\u6BBF\u6309\u6B4C\u58F0\u3002\u7EA2\u989C\u672A\u8001\u6069\u5148\u65AD\uFF0C\u659C\u501A\u85B0\u7B3C\u5750\u5230\u660E\u3002\u72EC\u5728\u5F02\u4E61\u4E3A\u5F02\u5BA2\uFF0C\u6BCF\u9022\u4F73\u8282\u500D\u601D\u4EB2\u3002\u9065\u77E5\u5144\u5F1F\u767B\u9AD8\u5904\uFF0C\u904D\u63D2\u8331\u8438\u5C11\u4E00\u4EBA\u3002", 323, false, 0},
		{"'A\u0301' is normalized into 1 char", "A\u0301B", 2, true, 1},
		{"\uFB2C is normalized into 3 chars", "A\uFB2C", 4, true, 0},
		{"282 chars with a normalized character within valid range but outside 280", "282 chars" + strings.Repeat("-xxxxxxxxxx", 24) + "-" + strings.Repeat("x", 5) + "A\u0301x", 281, false, 1},
		{"Count unicode emoji chars inside the basic multilingual plane", "\U0001F637\U0001F47E\U0001F621\U0001F525\U0001F4A9", 10, true, 0},
		{"Handle General Punctuation Characters with visible spaces(u2000-200A)", "This is a tweet with general punctuation characters: \u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u200B\u200C\u200D \u2010 \u2011 \u2012 \u2013 \u2014 \u2015 \u2016  \u2017 \u2018 \u2019 \u201A \u201B \u201C \u201D \u201E \u201F \u2032 \u2033 \u2034 \u2035 \u2036 \u2037", 112, true, 0},
		{"Handle long url with invalid domain labels and short url", "Long url with invalid domain labels and a short url: https://" + strings.Repeat("somesuperlongurl", 249) + ".com/foo https://" + strings.Repeat("somesuperlongurl", 249) + ".com/foo https://" + strings.Repeat("somesuperlongurl", 249) + ".com/foo https://validurl.com", 12079, false, 0},
		{"Handle a 64 character domain without protocol", strings.Repeat("randomurl", 7) + "s.com", 68, true, 0},
		{"Do not allow > 140 CJK characters by virtue of CJK chars greater than 63 punycode encoded chars in the host", strings.Repeat("\u3042\u3044\u3046\u3048\u304A\u304B\u304D\u304F\u3051\u3053", 12) + " http://" + strings.Repeat("\u3042\u3044\u3046\u3048\u304A\u304B\u304D\u304F\u3051\u3053", 5) + "\u3042\u3044\u3046.com", 358, false, 0},
		{"Allow > 140 CJK characters by virtue of CJK chars less than 63 punycode encoded chars in the host", strings.Repeat("\u3042\u3044\u3046\u3048\u304A\u304B\u304D\u304F\u3051\u3053", 12) + " http://" + strings.Repeat("\u3042\u3044\u3046\u3048\u304A\u304B\u304D\u304F\u3051\u3053", 5) + "\u3042\u3044.com", 264, true, 0},
		{"Count a mix of single byte single word, and double word unicode characters", "H\U0001F431\u263A\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466", 7, true, 0},
		{"Count unicode emoji chars outside the basic multilingual plane with skin tone modifiers", "\U0001F64B\U0001F3FD\U0001F468\u200D\U0001F3A4", 4, true, 0},
		{"Handle General Punctuation Characters with visible spaces(u2000-200A), no ZWJ/ZWNJ", "This is a tweet with general punctuation characters: \u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u200B \u2010 \u2011 \u2012 \u2013 \u2014 \u2015 \u2016  \u2017 \u2018 \u2019 \u201A \u201B \u201C \u201D \u201E \u201F \u2032 \u2033 \u2034 \u2035 \u2036 \u2037", 110, true, 0},
		{"140 family emoji", strings.Repeat("\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466", 140), 280, true, 0},
		{"Emoji with a leading character in the latin range is counted as 2", "1\u20E3", 2, true, 0},
		{"Unicode 10.0 emoji", "Unicode 10.0 emoji: \U0001F92A; \U0001F9D5; \U0001F9D5\U0001F3FE; \U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F", 34, true, 0},
		{"Unicode 9.0 emoji", "Unicode 9.0 emoji: \U0001F920; \U0001F483; \U0001F483\U0001F3FE", 29, true, 0},
		{"Handle invalid characters", "ABC\u202A\uFFFFABC\uFFFE", 12, false, 0},
		{"Tweet text containing directional characters should be considered valid", "\u2066\u202Ahttp://foobar.\u067E\u0627\u06A9\u0633\u062A\u0627\u0646/\u202C\u2069", 31, true, 0},
	}
	for _, tt := range tests {
		c := weigh(tt.text)
		if c.Weighted != tt.want+tt.overcount {
			t.Errorf("%s: weighted %d, want %d (+%d)", tt.name, c.Weighted, tt.want, tt.overcount)
		}
		valid := c.Weighted > 0 && c.Weighted <= maxWeighted && len(c.Invalid) == 0
		if tt.overcount == 0 && valid != tt.valid {
			t.Errorf("%s: valid %v, want %v", tt.name, valid, tt.valid)
		}
	}
}

func TestWeigh(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello world", 11},
		{"newlines weigh 1", "a\n\nb", 4},
		{"hebrew letters weigh 1", "שלום עולם", 9},
		{"hebrew with niqqud (marks are in the weight-1 range)", "שָׁלוֹם", 7},
		{"arabic", "مرحبا", 5},
		{"cjk weighs 2", "日本語", 6},
		{"hangul syllables weigh 2", "한국어", 6},
		{"curly quotes weigh 1", "“hi” ‘x’", 8},
		{"ellipsis U+2026 weighs 2", "…", 2},
		{"em dash weighs 1", "—", 1},
		{"mixed", "Hi שלום 日本 🙂", 3 + 4 + 1 + 4 + 1 + 2},

		// Emoji.
		{"single emoji", "🙂", 2},
		{"emoji with VS16", "❤️", 2},
		{"ZWJ family", "👨‍👩‍👧‍👦", 2},
		{"ZWJ with skin tones", "👩🏽‍💻", 2},
		{"rainbow flag (FE0F + ZWJ)", "🏳️‍🌈", 2},
		{"heart on fire", "❤️‍🔥", 2},
		{"skin tone on a modifier base", "👍🏾", 2},
		{"skin tone after a non-base is separate", "🙂🏾", 4},
		{"flag", "🇮🇱", 2},
		{"two flags", "🇮🇱🇺🇸", 4},
		{"regional indicators that are no flag count apart", "🇦🇦", 4},
		{"keycap with FE0F", "1️⃣", 2},
		{"keycap without FE0F", "#⃣", 2},
		{"digit + FE0F without keycap", "1️", 3},
		{"England flag", "🏴󠁧󠁢󠁥󠁮󠁧󠁿", 2},
		{"unknown tag sequence counts per code point", "🏴󠁡󠁢󠁣󠁿", 2 + 4*2},
		{"copyright is an emoji", "©", 2},
		{"copyright with text selector", "©︎", 3},
		{"VS16 after a non-emoji counts", "a️", 3},
		{"trailing ZWJ counts 1", "🙂‍", 3},
		{"pirate flag", "🏴‍☠️", 2},

		// URLs.
		{"https url", "https://example.com/a/very/long/path/that/is/long?x=1&y=2", 23},
		{"http url uppercase scheme", "HTTP://EXAMPLE.COM", 23},
		{"url + trailing period", "see https://example.com/x.", 4 + 23 + 1},
		{"url + trailing punctuation run", "https://example.com/x?!).", 23 + 4},
		{"url inside parentheses", "(https://example.com/foo)", 1 + 23 + 1},
		{"balanced parens stay in the url", "https://en.wikipedia.org/wiki/Go_(language)", 23},
		{"query ending in punctuation", "https://example.com/?q=go,", 23 + 1},
		{"bare domain gTLD", "example.com", 23},
		{"bare domain with path", "github.com/omriariav/xcli", 23},
		{"bare short ccTLD domain is not a url", "post.py", 7},
		{"bare short ccTLD domain with path is a url", "x.ai/blog", 23},
		{"bare .co is a url", "t.co", 23},
		{"bare subdomain + ccTLD is a url", "foo.co.jp", 23},
		{"file names are not urls", "README.md main.go node.js", 25},
		{"no TLD", "http://localhost:8080/x", 23},
		{"unknown TLD with scheme counts literally", "https://foo.notatld", 19},
		{"email is not a url", "me@example.com", 14},
		{"preceded by a letter", "xhttps://example.com", 20},
		{"preceded by $ or #", "$example.com #example.com", 25},
		{"t.co keeps only its slug", "https://t.co/abc123-def", 23 + 4},
		{"two urls", "https://a.com https://b.org", 23 + 1 + 23},
		{"IDN domain", "https://bücher.de", 23},
		{"hebrew around a url", "ראו https://example.com עכשיו", 4 + 23 + 6},
		{"label longer than 63", "https://" + strings.Repeat("a", 64) + ".com", 8 + 64 + 4},
		{"label of 63", "https://" + strings.Repeat("a", 63) + ".com", 23},
		{"port", "https://example.com:8443/x", 23},
		{"sentence ending with a domain", "I use example.com.", 6 + 23 + 1},
		{"version numbers are not urls", "v1.2.3 and 3.14", 15},

		// NFC.
		{"decomposed accent counts its mark (X: 1)", "é", 2},
		{"U+FB2C counts as its 3-code-point NFC form", "שּׁ", 3},
		{"U+0958 counts as 2 (NFC decomposes it)", "क़", 2},
		{"U+1D160 counts as its NFC form", "\U0001D160", 6},
		{"precomposed ohm sign (NFC lowers it)", "Ω", 2},
	}
	for _, tt := range tests {
		if got := weightedLength(tt.text); got != tt.want {
			t.Errorf("%s: weightedLength(%q) = %d, want %d", tt.name, tt.text, got, tt.want)
		}
	}
}

func TestInvalidCharacters(t *testing.T) {
	c := weigh("a\uFEFFb￾")
	if len(c.Invalid) != 2 {
		t.Fatalf("invalid = %v", c.Invalid)
	}
	if got := strings.Join(invalidList(c.Invalid), ","); got != "U+FEFF,U+FFFE" {
		t.Errorf("invalidList = %s", got)
	}
}

func TestPunycode(t *testing.T) {
	tests := []struct{ in, want string }{
		{"bücher", "bcher-kva"},
		{"münchen", "mnchen-3ya"},
		{"日本語", "wgv71a119e"},
		{"ü", "tda"},
	}
	for _, tt := range tests {
		if got := punyEncode([]rune(tt.in)); got != tt.want {
			t.Errorf("punyEncode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := punycodeLen("example"); got != 7 {
		t.Errorf("punycodeLen(ascii) = %d", got)
	}
	if got := punycodeLen("Bücher"); got != len("xn--bcher-kva") {
		t.Errorf("punycodeLen(Bücher) = %d", got)
	}
}

func TestRangesSorted(t *testing.T) {
	for name, rs := range map[string][]runeRange{"emoji": emojiRanges, "modifierBase": modifierBaseRanges} {
		for i, r := range rs {
			if r.lo > r.hi {
				t.Errorf("%s[%d] %X > %X", name, i, r.lo, r.hi)
			}
			if i > 0 && rs[i-1].hi >= r.lo {
				t.Errorf("%s[%d] overlaps or is out of order", name, i)
			}
		}
	}
	for _, r := range modifierBaseRanges {
		for c := r.lo; c <= r.hi; c++ {
			if !inRanges(c, emojiRanges) {
				t.Errorf("modifier base %X is not in emojiRanges", c)
			}
		}
	}
	if len(flagCodes) != 258 {
		t.Errorf("flagCodes has %d entries, want 258", len(flagCodes))
	}
	for _, tld := range []string{"com", "org", "dev", "io", "co", "il", "jp", "پاکستان"} {
		if !isTLD(tld) {
			t.Errorf("%s is not a TLD", tld)
		}
	}
}
