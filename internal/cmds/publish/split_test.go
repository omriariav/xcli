package publish

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/xerr"
)

var prefixRe = regexp.MustCompile(`^(\d+)/(\d+): `)

// checkParts asserts numbering, the length limit, and that the words of
// the parts (prefixes removed) are exactly the words of text.
func checkParts(t *testing.T, text string, parts []string) {
	t.Helper()
	var words []string
	for i, p := range parts {
		m := prefixRe.FindStringSubmatch(p)
		if m == nil || m[1] != fmt.Sprint(i+1) || m[2] != fmt.Sprint(len(parts)) {
			t.Fatalf("part %d has a wrong prefix: %q", i+1, p)
		}
		if w := weightedLength(p); w > maxWeighted {
			t.Errorf("part %d weighs %d", i+1, w)
		}
		words = append(words, strings.Fields(p[len(m[0]):])...)
	}
	if got, want := strings.Join(words, " "), strings.Join(strings.Fields(text), " "); got != want {
		t.Errorf("words changed:\n got %q\nwant %q", got, want)
	}
}

func TestSplitThreadKeepsParagraphs(t *testing.T) {
	p1 := strings.TrimSpace(strings.Repeat("First paragraph words. ", 8))  // ~180
	p2 := strings.TrimSpace(strings.Repeat("Second one here. ", 15))       // ~254
	p3 := strings.TrimSpace(strings.Repeat("Third. ", 5))                  // ~35
	p4 := strings.TrimSpace(strings.Repeat("Fourth short line here. ", 2)) // ~47
	text := p1 + "\n\n" + p2 + "\n\n" + p3 + "\n\n" + p4
	parts, err := splitThread(text)
	if err != nil {
		t.Fatal(err)
	}
	checkParts(t, text, parts)
	want := []string{
		"1/3: " + p1,
		"2/3: " + p2,
		"3/3: " + p3 + "\n\n" + p4, // two short paragraphs share a part, blank line kept
	}
	if strings.Join(parts, "|") != strings.Join(want, "|") {
		t.Errorf("parts:\n%q\nwant\n%q", parts, want)
	}
}

func TestSplitThreadLongParagraphAtSentences(t *testing.T) {
	var sents []string
	for i := 0; i < 12; i++ {
		sents = append(sents, fmt.Sprintf("Sentence number %d says something moderately long here.", i))
	}
	text := strings.Join(sents, " ")
	parts, err := splitThread(text)
	if err != nil {
		t.Fatal(err)
	}
	checkParts(t, text, parts)
	for i, p := range parts {
		body := p[len(prefixRe.FindString(p)):]
		if !strings.HasSuffix(body, ".") {
			t.Errorf("part %d does not end at a sentence: %q", i+1, body)
		}
	}
}

func TestSplitThreadWords(t *testing.T) {
	text := strings.TrimSpace(strings.Repeat("word ", 300)) // no sentences, no lines
	parts, err := splitThread(text)
	if err != nil {
		t.Fatal(err)
	}
	checkParts(t, text, parts)
	if len(parts) != 6 {
		t.Errorf("%d parts, want 6", len(parts))
	}
}

func TestSplitThreadURLsWeigh23(t *testing.T) {
	url := "https://example.com/" + strings.Repeat("x", 200)
	text := strings.TrimSpace(strings.Repeat(url+" ", 15)) // 15*23 + 14 spaces = 359 weighted
	parts, err := splitThread(text)
	if err != nil {
		t.Fatal(err)
	}
	checkParts(t, text, parts)
	if len(parts) != 2 {
		t.Errorf("%d parts, want 2 (URLs weigh 23, not their length)", len(parts))
	}
}

func TestSplitThreadErrors(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"fits in one", "short text", "fits in one post"},
		{"empty", "   \n ", "empty"},
		{"word too long", strings.Repeat("a", 300), "single word"},
	}
	for _, tt := range tests {
		_, err := splitThread(tt.text)
		if err == nil || !strings.Contains(err.Error(), tt.want) || xerr.ExitCode(err) != 2 {
			t.Errorf("%s: err = %v, want usage error containing %q", tt.name, err, tt.want)
		}
	}
}
