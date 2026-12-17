package app

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/xapi"
)

func TestCostHint(t *testing.T) {
	post := func(path string, body any) *xapi.Request {
		return &xapi.Request{Method: "POST", Path: path, JSONBody: body}
	}
	tests := []struct {
		name  string
		op    string
		req   *xapi.Request
		links []string // nil: no hint
	}{
		{"createPosts with URL", "createPosts", post("/2/tweets", map[string]any{"text": "read https://example.com now"}), []string{"https://example.com"}},
		{"bare domain", "createPosts", post("/2/tweets", map[string]any{"text": "see example.com"}), []string{"example.com"}},
		{"two links in order", "createPosts", post("/2/tweets", map[string]any{"text": "b.org/y then https://a.dev"}), []string{"b.org/y", "https://a.dev"}},
		{"plain text", "createPosts", post("/2/tweets", map[string]any{"text": "hello world"}), nil},
		{"no text", "createPosts", post("/2/tweets", map[string]any{"media": map[string]any{"media_ids": []string{"1"}}}), nil},
		{"text not a string", "createPosts", post("/2/tweets", map[string]any{"text": 5}), nil},
		{"raw POST /2/tweets, no op", "", post("/2/tweets", map[string]any{"text": "x.com/a"}), []string{"x.com/a"}},
		{"raw path without slash", "", post("2/tweets/", map[string]any{"text": "x.com/a"}), []string{"x.com/a"}},
		{"raw full URL", "", post("https://api.x.com/2/tweets?x=1", map[string]any{"text": "x.com/a"}), []string{"x.com/a"}},
		{"operation on request only", "", &xapi.Request{Method: "POST", Path: "/other", Operation: "createPosts", JSONBody: map[string]any{"text": "x.com"}}, []string{"x.com"}},
		{"struct body", "createPosts", post("/2/tweets", struct {
			Text string `json:"text"`
		}{"go to example.org"}), []string{"example.org"}},
		{"raw JSON body", "createPosts", post("/2/tweets", json.RawMessage(`{"text":"example.net"}`)), []string{"example.net"}},
		{"other operation", "createDmByParticipantId", post("/2/dm_conversations/with/1/messages", map[string]any{"text": "https://example.com"}), nil},
		{"GET /2/tweets", "", &xapi.Request{Method: "GET", Path: "/2/tweets", JSONBody: map[string]any{"text": "https://example.com"}}, nil},
		{"other path", "", post("/2/tweets/search", map[string]any{"text": "https://example.com"}), nil},
		{"no JSON body", "createPosts", &xapi.Request{Method: "POST", Path: "/2/tweets"}, nil},
	}
	for _, tt := range tests {
		h := costHint(tt.op, tt.req)
		if tt.links == nil {
			if h != nil {
				t.Errorf("%s: hint %+v, want none", tt.name, h)
			}
			continue
		}
		if h == nil {
			t.Errorf("%s: no hint", tt.name)
			continue
		}
		if !reflect.DeepEqual(h.Links, tt.links) {
			t.Errorf("%s: links %q, want %q", tt.name, h.Links, tt.links)
		}
	}
}

// TestCostHintShape pins the JSON keys and values the plugin reads.
func TestCostHintShape(t *testing.T) {
	h := costHint("createPosts", &xapi.Request{Method: "POST", Path: "/2/tweets", JSONBody: map[string]any{"text": "https://example.com"}})
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"reason":"link","links":["https://example.com"],"measured_usd":0.2,"baseline_usd":0.01,"measured_on":"2026-12-13",` +
		`"note":"A post with a link was measured at about $0.20 against about $0.01 for plain text (one measurement, from balance differences). X does not publish per-request prices in the API; compare ` + "`xcli balance`" + ` before and after."}`
	if string(b) != want {
		t.Errorf("cost_hint JSON\n got %s\nwant %s", b, want)
	}
	if !strings.Contains(h.Note, "measured") {
		t.Errorf("note must say measured: %s", h.Note)
	}
}
