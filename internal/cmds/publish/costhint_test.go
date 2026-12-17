package publish

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
)

// hintLinks returns the links of a preview's cost_hint, or nil when the
// preview has no cost_hint key. It also checks the fixed fields.
func hintLinks(t *testing.T, preview map[string]any) []any {
	t.Helper()
	h, ok := preview["cost_hint"]
	if !ok {
		return nil
	}
	m := h.(map[string]any)
	if m["reason"] != "link" || m["measured_usd"] != 0.2 || m["baseline_usd"] != 0.01 ||
		m["measured_on"] != "2026-12-13" || !strings.Contains(m["note"].(string), "measured") {
		t.Errorf("cost_hint fields: %v", m)
	}
	return m["links"].([]any)
}

// TestCostHintSinglePost: a post with a link carries cost_hint in the
// --dry-run preview and in the exit-3 confirmation error; a plain post has
// no cost_hint key at all, in either.
func TestCostHintSinglePost(t *testing.T) {
	te := newTest(t, apptest.WithDryRun())
	if err := te.run("post", "read this https://example.com"); !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	if got := hintLinks(t, te.JSON(t)); !reflect.DeepEqual(got, []any{"https://example.com"}) {
		t.Errorf("dry run links %v", got)
	}

	te = newTest(t)
	err := te.run("post", "a bare example.com link")
	d := detailsOf(t, err)
	if got := hintLinks(t, d["request"].(map[string]any)); !reflect.DeepEqual(got, []any{"example.com"}) {
		t.Errorf("confirmation links %v (%v)", got, d)
	}
	if te.Fake.Calls() != 0 {
		t.Errorf("sent %d requests", te.Fake.Calls())
	}

	te = newTest(t, apptest.WithDryRun())
	if err := te.run("post", "plain text, version 1.2.3"); !errors.Is(err, app.ErrDryRun) {
		t.Fatal(err)
	}
	if strings.Contains(te.Out.String(), "cost_hint") {
		t.Errorf("plain post has cost_hint: %s", te.Out.String())
	}
	te = newTest(t)
	b, _ := json.Marshal(detailsOf(t, te.run("post", "plain")))
	if strings.Contains(string(b), "cost_hint") {
		t.Errorf("plain confirmation has cost_hint: %s", b)
	}
}

// TestCostHintPerStep: in a multi-request preview each create-post step
// with a link carries its own hint; other steps carry none.
func TestCostHintPerStep(t *testing.T) {
	img := writeFile(t, "a.png", pngData)
	thread := writeFile(t, "t.txt", "first part\n---\nsecond with https://example.com/x and b.org\n---\nthird\n")
	tests := []struct {
		name string
		args []string
		want map[string][]any // step -> links; steps not listed have none
	}{
		{"thread", []string{"thread", "--from-file", thread}, map[string][]any{
			"part 2/3": {"https://example.com/x", "b.org"},
		}},
		{"post media", []string{"post", "see example.com", "--media", img, "--alt", "cat"}, map[string][]any{
			"post": {"example.com"},
		}},
		{"post thread", []string{"post", "--thread", longText() + " https://example.com"}, map[string][]any{
			"part 2/2": {"https://example.com"},
		}},
	}
	for _, tt := range tests {
		for _, dry := range []bool{true, false} {
			var te *testEnv
			var reqs []any
			if dry {
				te = newTest(t, apptest.WithDryRun())
				if err := te.run(tt.args...); !errors.Is(err, app.ErrDryRun) {
					t.Fatalf("%s: %v", tt.name, err)
				}
				reqs = te.JSON(t)["requests"].([]any)
			} else {
				te = newTest(t)
				reqs = detailsOf(t, te.run(tt.args...))["requests"].([]any)
			}
			if te.Fake.Calls() != 0 {
				t.Errorf("%s: sent %d requests", tt.name, te.Fake.Calls())
			}
			seen := 0
			for _, r := range reqs {
				m := r.(map[string]any)
				step := m["step"].(string)
				got := hintLinks(t, m)
				want, ok := tt.want[step]
				if ok {
					seen++
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s (dry %v) %s: links %v, want %v", tt.name, dry, step, got, want)
				}
			}
			if seen != len(tt.want) {
				t.Errorf("%s (dry %v): steps %v not all found in %d previews", tt.name, dry, tt.want, len(reqs))
			}
		}
	}
}
