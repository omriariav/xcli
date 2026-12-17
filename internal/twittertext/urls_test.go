package twittertext

import (
	"reflect"
	"testing"
)

// Moved here with the URL finder from internal/cmds/publish/weight_test.go.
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

func TestIsTLD(t *testing.T) {
	for _, tld := range []string{"com", "org", "dev", "io", "co", "il", "jp", "پاکستان", "xn--p1ai"} {
		if !IsTLD(tld) {
			t.Errorf("%s is not a TLD", tld)
		}
	}
	for _, s := range []string{"", "notatld", "xn--", "c0m"} {
		if IsTLD(s) {
			t.Errorf("%q is a TLD", s)
		}
	}
}

// TestURLs covers the forms a cost hint must catch (bare domains included)
// and text that is not a link. The weighted-length conformance vectors in
// internal/cmds/publish/weight_test.go test the same finder in depth.
func TestURLs(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"hello world", nil},
		{"", nil},
		{"see https://example.com", []string{"https://example.com"}},
		{"see example.com today", []string{"example.com"}},
		{"HTTP://Example.COM/a?b=1.", []string{"HTTP://Example.COM/a?b=1"}},
		{"a https://a.dev/x and b.org/y, then t.co/abc123!", []string{"https://a.dev/x", "b.org/y", "t.co/abc123"}},
		{"(https://example.com/wiki/X_(y))", []string{"https://example.com/wiki/X_(y)"}},
		{"version 1.2.3 and file.py", nil},
		{"user@example.com", nil},
		{"#example.com and $example.com", nil},
		{"post.py/x is a path", []string{"post.py/x"}},
		{"name.co works", []string{"name.co"}},
		{"שלום example.com", []string{"example.com"}},
	}
	for _, c := range cases {
		if got := URLs(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("URLs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFindURLsSpans(t *testing.T) {
	got := FindURLs([]rune("é x.com y"))
	want := []Span{{2, 7}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FindURLs = %v, want %v", got, want)
	}
}
