// Provenance: the emoji code-point ranges, the skin-tone base ranges, the
// RGI flag region codes and the three subdivision flags below were written
// from memory of Unicode's emoji data (emoji-data.txt, emoji-sequences.txt),
// not copied from a file, and may differ from it in places. How sequences
// are weighed mirrors twitter-text's behaviour (from knowledge of the
// library, no source copied); see THIRD_PARTY_NOTICES.md.

package publish

import (
	"sort"
	"strings"
)

// Emoji detection without Unicode's emoji data files (the standard library
// has no emoji properties). twitter-text weighs each emoji it recognises,
// sequences included, as 2; anything it does not recognise is weighed code
// point by code point, which is never less. So every rule here only
// absorbs a following code point (FE0F, a skin tone, a ZWJ and the next
// emoji, a keycap mark, tag characters) when X is known to treat the whole
// as one emoji; when in doubt the code points are counted separately,
// which counts more, never less.
//
// The one place this can count LESS than X: a ZWJ sequence made of valid
// emoji is counted as one emoji even when it is not a recommended (RGI)
// sequence, or is newer than X's emoji table. X would then count each
// component (2 each, plus 1 per ZWJ).

const (
	vs15 = 0xFE0E // text presentation selector
	vs16 = 0xFE0F // emoji presentation selector
	zwj  = 0x200D
)

// emojiLen returns how many code points of the emoji starting at rs[i]
// count as one emoji, or 0 when rs[i] does not start one.
func emojiLen(rs []rune, i int) int {
	at := func(k int) rune {
		if k < len(rs) {
			return rs[k]
		}
		return -1
	}
	r := rs[i]
	switch {
	case r == '#' || r == '*' || (r >= '0' && r <= '9'):
		// Keycap: base, optional FE0F, U+20E3.
		j := i + 1
		if at(j) == vs16 {
			j++
		}
		if at(j) == 0x20E3 {
			return j + 1 - i
		}
		return 0
	case isRegionalIndicator(r):
		if s := at(i + 1); isRegionalIndicator(s) && isFlag(r, s) {
			return 2
		}
		return 1
	case r == 0x1F3F4:
		if n := tagSequenceLen(rs, i); n > 0 {
			return n
		}
	}
	if !inRanges(r, emojiRanges) {
		return 0
	}
	if at(i+1) == vs15 {
		// Text presentation: not an emoji to twitter-text.
		return 0
	}
	j := emojiElementEnd(rs, i)
	for at(j) == zwj && j+1 < len(rs) && inRanges(rs[j+1], emojiRanges) && at(j+2) != vs15 {
		j = emojiElementEnd(rs, j+1)
	}
	return j - i
}

// emojiElementEnd returns the index after one emoji element: the emoji and
// an optional FE0F, or a skin tone when the emoji takes one.
func emojiElementEnd(rs []rune, i int) int {
	j := i + 1
	if j < len(rs) {
		switch {
		case rs[j] == vs16:
			j++
		case isSkinTone(rs[j]) && inRanges(rs[i], modifierBaseRanges):
			j++
		}
	}
	return j
}

func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

func isSkinTone(r rune) bool { return r >= 0x1F3FB && r <= 0x1F3FF }

// isFlag reports whether two regional indicators form a flag emoji (an RGI
// region code). Other pairs are two separate symbols to X.
func isFlag(a, b rune) bool {
	code := string([]rune{'A' + (a - 0x1F1E6), 'A' + (b - 0x1F1E6)})
	return flagCodes[code]
}

// tagSequenceLen returns the length of an RGI subdivision flag (England,
// Scotland, Wales) starting at the black flag rs[i], or 0.
func tagSequenceLen(rs []rune, i int) int {
	var b strings.Builder
	for j := i + 1; j < len(rs); j++ {
		r := rs[j]
		switch {
		case r == 0xE007F:
			if subdivisionFlags[b.String()] {
				return j + 1 - i
			}
			return 0
		case r >= 0xE0020 && r <= 0xE007E:
			b.WriteRune(r - 0xE0000)
		default:
			return 0
		}
	}
	return 0
}

var subdivisionFlags = map[string]bool{"gbeng": true, "gbsct": true, "gbwls": true}

// flagCodes are the region codes that have an RGI flag emoji.
var flagCodes = func() map[string]bool {
	const codes = `AC AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI
BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CP CR CU CV CW CX
CY CZ DE DG DJ DK DM DO DZ EA EC EE EG EH ER ES ET EU FI FJ FK FM FO FR GA GB GD GE GF GG GH
GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU IC ID IE IL IM IN IO IQ IR IS IT JE JM
JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH
MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE
PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN
SO SR SS ST SV SX SY SZ TA TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM UN US UY
UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW`
	m := map[string]bool{}
	for _, c := range strings.Fields(codes) {
		m[c] = true
	}
	return m
}()

type runeRange struct{ lo, hi rune }

func inRanges(r rune, rs []runeRange) bool {
	i := sort.Search(len(rs), func(i int) bool { return rs[i].hi >= r })
	return i < len(rs) && rs[i].lo <= r
}

// emojiRanges are the code points with the Unicode Emoji property (as of
// Unicode 16), except the keycap bases (# * 0-9) and the regional
// indicators, which emojiLen handles itself. Sorted, non-overlapping.
var emojiRanges = []runeRange{
	{0x00A9, 0x00A9}, {0x00AE, 0x00AE}, {0x203C, 0x203C}, {0x2049, 0x2049},
	{0x2122, 0x2122}, {0x2139, 0x2139}, {0x2194, 0x2199}, {0x21A9, 0x21AA},
	{0x231A, 0x231B}, {0x2328, 0x2328}, {0x23CF, 0x23CF}, {0x23E9, 0x23F3},
	{0x23F8, 0x23FA}, {0x24C2, 0x24C2}, {0x25AA, 0x25AB}, {0x25B6, 0x25B6},
	{0x25C0, 0x25C0}, {0x25FB, 0x25FE}, {0x2600, 0x2604}, {0x260E, 0x260E},
	{0x2611, 0x2611}, {0x2614, 0x2615}, {0x2618, 0x2618}, {0x261D, 0x261D},
	{0x2620, 0x2620}, {0x2622, 0x2623}, {0x2626, 0x2626}, {0x262A, 0x262A},
	{0x262E, 0x262F}, {0x2638, 0x263A}, {0x2640, 0x2640}, {0x2642, 0x2642},
	{0x2648, 0x2653}, {0x265F, 0x2660}, {0x2663, 0x2663}, {0x2665, 0x2666},
	{0x2668, 0x2668}, {0x267B, 0x267B}, {0x267E, 0x267F}, {0x2692, 0x2697},
	{0x2699, 0x2699}, {0x269B, 0x269C}, {0x26A0, 0x26A1}, {0x26A7, 0x26A7},
	{0x26AA, 0x26AB}, {0x26B0, 0x26B1}, {0x26BD, 0x26BE}, {0x26C4, 0x26C5},
	{0x26C8, 0x26C8}, {0x26CE, 0x26CF}, {0x26D1, 0x26D1}, {0x26D3, 0x26D4},
	{0x26E9, 0x26EA}, {0x26F0, 0x26F5}, {0x26F7, 0x26FA}, {0x26FD, 0x26FD},
	{0x2702, 0x2702}, {0x2705, 0x2705}, {0x2708, 0x270D}, {0x270F, 0x270F},
	{0x2712, 0x2712}, {0x2714, 0x2714}, {0x2716, 0x2716}, {0x271D, 0x271D},
	{0x2721, 0x2721}, {0x2728, 0x2728}, {0x2733, 0x2734}, {0x2744, 0x2744},
	{0x2747, 0x2747}, {0x274C, 0x274C}, {0x274E, 0x274E}, {0x2753, 0x2755},
	{0x2757, 0x2757}, {0x2763, 0x2764}, {0x2795, 0x2797}, {0x27A1, 0x27A1},
	{0x27B0, 0x27B0}, {0x27BF, 0x27BF}, {0x2934, 0x2935}, {0x2B05, 0x2B07},
	{0x2B1B, 0x2B1C}, {0x2B50, 0x2B50}, {0x2B55, 0x2B55}, {0x3030, 0x3030},
	{0x303D, 0x303D}, {0x3297, 0x3297}, {0x3299, 0x3299},
	{0x1F004, 0x1F004}, {0x1F0CF, 0x1F0CF}, {0x1F170, 0x1F171}, {0x1F17E, 0x1F17F},
	{0x1F18E, 0x1F18E}, {0x1F191, 0x1F19A}, {0x1F201, 0x1F202}, {0x1F21A, 0x1F21A},
	{0x1F22F, 0x1F22F}, {0x1F232, 0x1F23A}, {0x1F250, 0x1F251}, {0x1F300, 0x1F321},
	{0x1F324, 0x1F393}, {0x1F396, 0x1F397}, {0x1F399, 0x1F39B}, {0x1F39E, 0x1F3F0},
	{0x1F3F3, 0x1F3F5}, {0x1F3F7, 0x1F4FD}, {0x1F4FF, 0x1F53D}, {0x1F549, 0x1F54E},
	{0x1F550, 0x1F567}, {0x1F56F, 0x1F570}, {0x1F573, 0x1F57A}, {0x1F587, 0x1F587},
	{0x1F58A, 0x1F58D}, {0x1F590, 0x1F590}, {0x1F595, 0x1F596}, {0x1F5A4, 0x1F5A5},
	{0x1F5A8, 0x1F5A8}, {0x1F5B1, 0x1F5B2}, {0x1F5BC, 0x1F5BC}, {0x1F5C2, 0x1F5C4},
	{0x1F5D1, 0x1F5D3}, {0x1F5DC, 0x1F5DE}, {0x1F5E1, 0x1F5E1}, {0x1F5E3, 0x1F5E3},
	{0x1F5E8, 0x1F5E8}, {0x1F5EF, 0x1F5EF}, {0x1F5F3, 0x1F5F3}, {0x1F5FA, 0x1F64F},
	{0x1F680, 0x1F6C5}, {0x1F6CB, 0x1F6D2}, {0x1F6D5, 0x1F6D7}, {0x1F6DC, 0x1F6E5},
	{0x1F6E9, 0x1F6E9}, {0x1F6EB, 0x1F6EC}, {0x1F6F0, 0x1F6F0}, {0x1F6F3, 0x1F6FC},
	{0x1F7E0, 0x1F7EB}, {0x1F7F0, 0x1F7F0}, {0x1F90C, 0x1F93A}, {0x1F93C, 0x1F945},
	{0x1F947, 0x1F9FF}, {0x1FA70, 0x1FA7C}, {0x1FA80, 0x1FA89}, {0x1FA8F, 0x1FAC6},
	{0x1FACE, 0x1FADC}, {0x1FADF, 0x1FAE9}, {0x1FAF0, 0x1FAF8},
}

// modifierBaseRanges are the emoji that take a skin tone
// (Emoji_Modifier_Base). Sorted, non-overlapping.
var modifierBaseRanges = []runeRange{
	{0x261D, 0x261D}, {0x26F9, 0x26F9}, {0x270A, 0x270D}, {0x1F385, 0x1F385},
	{0x1F3C2, 0x1F3C4}, {0x1F3C7, 0x1F3C7}, {0x1F3CA, 0x1F3CC}, {0x1F442, 0x1F443},
	{0x1F446, 0x1F450}, {0x1F466, 0x1F478}, {0x1F47C, 0x1F47C}, {0x1F481, 0x1F483},
	{0x1F485, 0x1F487}, {0x1F48F, 0x1F48F}, {0x1F491, 0x1F491}, {0x1F4AA, 0x1F4AA},
	{0x1F574, 0x1F575}, {0x1F57A, 0x1F57A}, {0x1F590, 0x1F590}, {0x1F595, 0x1F596},
	{0x1F645, 0x1F647}, {0x1F64B, 0x1F64F}, {0x1F6A3, 0x1F6A3}, {0x1F6B4, 0x1F6B6},
	{0x1F6C0, 0x1F6C0}, {0x1F6CC, 0x1F6CC}, {0x1F90C, 0x1F90C}, {0x1F90F, 0x1F90F},
	{0x1F918, 0x1F91F}, {0x1F926, 0x1F926}, {0x1F930, 0x1F939}, {0x1F93C, 0x1F93E},
	{0x1F977, 0x1F977}, {0x1F9B5, 0x1F9B6}, {0x1F9B8, 0x1F9B9}, {0x1F9BB, 0x1F9BB},
	{0x1F9CD, 0x1F9CF}, {0x1F9D1, 0x1F9DD}, {0x1FAC3, 0x1FAC5}, {0x1FAF0, 0x1FAF8},
}
