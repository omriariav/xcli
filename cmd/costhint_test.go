package cmd

import (
	"reflect"
	"strings"
	"testing"
)

// TestCostHintThroughEveryEntryPoint: a create-post request whose text has
// a link carries cost_hint whichever command builds it (curated post,
// preview, call, api, the generated command), and a plain one has no
// cost_hint key. Nothing is sent and nothing is written.
func TestCostHintThroughEveryEntryPoint(t *testing.T) {
	e := newPreviewEnv(t)
	linked := [][]string{
		{"preview", "post", "text https://example.com"},
		{"post", "text https://example.com", "--dry-run"},
		{"preview", "call", "createPosts", "--body", `{"text":"text https://example.com"}`},
		{"call", "createPosts", "--body", `{"text":"text https://example.com"}`, "--dry-run"},
		{"call", "createPosts", "--set", "text=text https://example.com", "--dry-run"},
		{"api", "POST", "/2/tweets", "--body", `{"text":"text https://example.com"}`, "--dry-run"},
		{"api", "POST", "2/tweets", "--body", `{"text":"text https://example.com"}`, "--dry-run"},
		{"api", "POST", "/2/tweets/", "--set", "text=text https://example.com", "--dry-run"},
		{"posts", "create-posts", "--body", `{"text":"text https://example.com"}`, "--dry-run"},
	}
	for _, args := range linked {
		r := e.run(args...)
		if r.code != 0 {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
			continue
		}
		h, _ := r.json(t)["cost_hint"].(map[string]any)
		if h == nil || !reflect.DeepEqual(h["links"], []any{"https://example.com"}) || h["reason"] != "link" {
			t.Errorf("%v: cost_hint %v\n%s", args, h, r.out)
		}
		e.checkNothing(t, strings.Join(args, " "))
	}

	// Without --yes or --dry-run: exit 3, the hint is in the error's request.
	r := e.run("post", "a bare example.com link")
	if r.code != 3 {
		t.Fatalf("exit %d: %s", r.code, r.errOut)
	}
	req, _ := r.errJSON(t)["request"].(map[string]any)
	h, _ := req["cost_hint"].(map[string]any)
	if h == nil || !reflect.DeepEqual(h["links"], []any{"example.com"}) {
		t.Errorf("confirmation cost_hint %v\n%s", h, r.errOut)
	}
	e.checkNothing(t, "post without --yes")

	plain := [][]string{
		{"preview", "post", "plain text"},
		{"call", "createPosts", "--set", "text=plain text", "--dry-run"},
		{"api", "POST", "/2/tweets", "--set", "text=plain", "--dry-run"},
		{"preview", "dm", "send", "@xdevelopers", "https://example.com"},
	}
	for _, args := range plain {
		r := e.run(args...)
		if r.code != 0 || strings.Contains(r.out, "cost_hint") {
			t.Errorf("%v: exit %d, cost_hint in %s%s", args, r.code, r.out, r.errOut)
		}
	}
}
