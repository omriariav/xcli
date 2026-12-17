// The counting rules follow twitter-text's configuration v3
// (https://github.com/twitter/twitter-text, config/v3.json, Apache License
// 2.0; fetched from raw.githubusercontent.com on 2026-12-05 to confirm the
// ranges and weights): only its parameter values are used here, the code
// is original. See THIRD_PARTY_NOTICES.md.

package publish

import (
	"fmt"

	"github.com/omriariav/xcli/internal/twittertext"
)

// Weighted length after X's counting rules (twitter-text, config v3):
//
//   - code points in U+0000–U+10FF, U+2000–U+200D, U+2010–U+201F and
//     U+2032–U+2037 weigh 1, every other code point weighs 2;
//   - every URL weighs 23 (internal/twittertext decides what is a URL, as
//     twitter-text does, including domains without a scheme such as
//     example.com);
//   - one emoji, including a whole sequence (ZWJ sequence, skin tone,
//     flag, keycap, subdivision flag), weighs 2 (emoji.go);
//   - U+FFFE, U+FEFF and U+FFFF make a post invalid.
//
// twitter-text first normalises the text to NFC. The standard library has
// no normalisation tables, so the text is counted as given, with one
// correction: the few characters whose NFC form is LONGER than themselves
// (composition exclusions such as U+0958, U+FB2C, U+1D15E) are counted at
// their NFC weight. Everywhere else NFC can only merge code points, so
// counting un-normalised text gives the same or a higher weight: decomposed
// text (e + U+0301 instead of é) counts more here than on X, never less.
const (
	maxWeighted = 280   // standard post limit
	longLimit   = 25000 // --long (X Premium) limit
	urlWeight   = 23    // a t.co link
	emojiWeight = 2
)

// count is the result of weighing one text.
type count struct {
	Weighted int
	Invalid  []rune // characters X rejects (U+FFFE, U+FEFF, U+FFFF)
	Links    int    // URLs found (each weighs urlWeight)
}

// weigh returns the weighted length of s and the characters that make it
// invalid.
func weigh(s string) count {
	rs := []rune(s)
	urls := twittertext.FindURLs(rs)
	c := count{Links: len(urls)}
	u := 0
	for i := 0; i < len(rs); {
		if u < len(urls) && urls[u].Start == i {
			c.Weighted += urlWeight
			i = urls[u].End
			u++
			continue
		}
		if n := emojiLen(rs, i); n > 0 {
			c.Weighted += emojiWeight
			i += n
			continue
		}
		r := rs[i]
		if isInvalidChar(r) {
			c.Invalid = append(c.Invalid, r)
		}
		c.Weighted += runeWeight(r)
		i++
	}
	return c
}

// weightedLength is weigh(s).Weighted.
func weightedLength(s string) int { return weigh(s).Weighted }

func runeWeight(r rune) int {
	if w, ok := nfcExpansion(r); ok {
		return w
	}
	switch {
	case r >= 0 && r <= 0x10FF,
		r >= 0x2000 && r <= 0x200D,
		r >= 0x2010 && r <= 0x201F,
		r >= 0x2032 && r <= 0x2037:
		return 1
	}
	return 2
}

func isInvalidChar(r rune) bool { return r == 0xFFFE || r == 0xFEFF || r == 0xFFFF }

// invalidList formats invalid characters as U+XXXX for an error message.
func invalidList(rs []rune) []string {
	seen := map[rune]bool{}
	var out []string
	for _, r := range rs {
		if !seen[r] {
			seen[r] = true
			out = append(out, fmt.Sprintf("U+%04X", r))
		}
	}
	return out
}

// nfcExpansion returns the weight of r after NFC for the characters NFC
// replaces with a longer sequence (Unicode composition exclusions and
// non-starter decompositions whose canonical decomposition has more weight
// than the character itself). All other characters keep or lower their
// weight under NFC.
func nfcExpansion(r rune) (int, bool) {
	switch {
	case r == 0x0344, // COMBINING GREEK DIALYTIKA TONOS -> 0308 0301
		r >= 0x0958 && r <= 0x095F,            // Devanagari nukta letters
		r == 0x09DC, r == 0x09DD, r == 0x09DF, // Bengali
		r == 0x0A33, r == 0x0A36, r == 0x0A59, r == 0x0A5A, r == 0x0A5B, r == 0x0A5E, // Gurmukhi
		r == 0x0B5C, r == 0x0B5D, // Oriya
		r == 0x0F43, r == 0x0F4D, r == 0x0F52, r == 0x0F57, r == 0x0F5C, r == 0x0F69, // Tibetan
		r == 0x0F73, r == 0x0F75, r == 0x0F76, r == 0x0F78, r == 0x0F81,
		r == 0x0F93, r == 0x0F9D, r == 0x0FA2, r == 0x0FA7, r == 0x0FAC, r == 0x0FB9:
		return 2, true // one weight-1 code point -> two
	case r == 0x2ADC: // FORKING -> 2ADD 0338
		return 3, true
	case r == 0xFB2C, r == 0xFB2D: // Hebrew shin with dagesh and dot -> three code points
		return 3, true
	case r == 0x1D15E, r == 0x1D15F, r == 0x1D1BB, r == 0x1D1BC: // musical notes -> two code points
		return 4, true
	case r >= 0x1D160 && r <= 0x1D164, r >= 0x1D1BD && r <= 0x1D1C0: // -> three code points
		return 6, true
	}
	return 0, false
}
