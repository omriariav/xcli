package publish

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omriariav/xcli/internal/xerr"
)

// maxThreadParts bounds the auto-splitter (the "i/n: " prefix is sized for
// two-digit counts).
const maxThreadParts = 99

// atom is one word of the text and the whitespace that preceded it.
type atom struct {
	sep  string
	word string
	// brk is how strong a break the separator is: 3 paragraph (blank
	// line), 2 line break, 1 after the end of a sentence, 0 a space.
	brk int
}

func atomize(text string) []atom {
	var out []atom
	i := 0
	for i < len(text) {
		j := i
		for j < len(text) {
			r, n := utf8.DecodeRuneInString(text[j:])
			if !unicode.IsSpace(r) {
				break
			}
			j += n
		}
		sep := text[i:j]
		k := j
		for k < len(text) {
			r, n := utf8.DecodeRuneInString(text[k:])
			if unicode.IsSpace(r) {
				break
			}
			k += n
		}
		if k == j {
			break // trailing whitespace
		}
		a := atom{sep: sep, word: text[j:k]}
		switch nl := strings.Count(sep, "\n"); {
		case nl >= 2:
			a.brk = 3
		case nl == 1:
			a.brk = 2
		case len(out) > 0 && endsSentence(out[len(out)-1].word):
			a.brk = 1
		}
		out = append(out, a)
		i = k
	}
	return out
}

func endsSentence(w string) bool {
	w = strings.TrimRight(w, `"'”’)]»`)
	r, _ := utf8.DecodeLastRuneInString(w)
	return strings.ContainsRune(".!?…", r)
}

// join rebuilds the text of atoms, keeping the original whitespace between
// them (newlines and blank lines included).
func join(atoms []atom) string {
	var b strings.Builder
	for i, a := range atoms {
		if i > 0 {
			b.WriteString(a.sep)
		}
		b.WriteString(a.word)
	}
	return b.String()
}

// splitThread splits text into numbered parts "i/n: ..." of at most 280
// weighted characters each. Unlike post.py's splitter it keeps the text's
// structure: it breaks between paragraphs whenever a paragraph fits, and
// only splits a paragraph that is too long by itself, then at line
// breaks, then at sentence ends, then between words. Whitespace inside a
// part (newlines, blank lines) is kept as written.
func splitThread(text string) ([]string, error) {
	atoms := atomize(text)
	if len(atoms) == 0 {
		return nil, xerr.Usagef("post text is empty")
	}
	for total := 2; total <= maxThreadParts; total++ {
		budget := maxWeighted - len(fmt.Sprintf("%d/%d: ", total, total))
		chunks, err := pack(atoms, 3, budget)
		if err != nil {
			return nil, err
		}
		if len(chunks) > total {
			continue
		}
		if len(chunks) < 2 {
			return nil, xerr.Usagef("the text fits in one post (%d weighted characters): post it without --thread", weightedLength(join(atoms)))
		}
		parts := make([]string, len(chunks))
		for i, c := range chunks {
			parts[i] = fmt.Sprintf("%d/%d: %s", i+1, len(chunks), join(c))
			if w := weightedLength(parts[i]); w > maxWeighted {
				// pack measured the chunk alone; the prefix is plain ASCII
				// ending in a space, so this cannot happen. Refuse anyway
				// rather than send a part X would reject.
				return nil, xerr.Usagef("internal error: thread part %d weighs %d (limit %d)", i+1, w, maxWeighted)
			}
		}
		return parts, nil
	}
	return nil, xerr.Usagef("the text needs more than %d thread parts", maxThreadParts)
}

// pack fills chunks of at most budget weighted characters from atoms,
// breaking only at separators of strength >= level; a group that does not
// fit alone is packed again at the next weaker level.
func pack(atoms []atom, level, budget int) ([][]atom, error) {
	var groups [][]atom
	start := 0
	for i := 1; i <= len(atoms); i++ {
		if i == len(atoms) || level == 0 || atoms[i].brk >= level {
			groups = append(groups, atoms[start:i])
			start = i
		}
	}
	var chunks [][]atom
	var cur []atom
	for _, g := range groups {
		if weightedLength(join(g)) > budget {
			if len(cur) > 0 {
				chunks = append(chunks, cur)
				cur = nil
			}
			if level == 0 {
				w := g[0].word
				preview := w
				if utf8.RuneCountInString(preview) > 40 {
					preview = string([]rune(preview)[:40]) + "..."
				}
				return nil, xerr.Usagef("a single word weighs %d, more than fits in a thread part (%d): %q", weightedLength(w), budget, preview)
			}
			sub, err := pack(g, level-1, budget)
			if err != nil {
				return nil, err
			}
			chunks = append(chunks, sub...)
			continue
		}
		if len(cur) == 0 {
			cur = g
			continue
		}
		cand := make([]atom, 0, len(cur)+len(g))
		cand = append(append(cand, cur...), g...)
		if weightedLength(join(cand)) <= budget {
			cur = cand
		} else {
			chunks = append(chunks, cur)
			cur = g
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks, nil
}
