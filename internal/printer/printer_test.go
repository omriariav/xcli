package printer

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/xerr"
)

func TestError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"xerr", xerr.Usagef("bad flag"), `{"error":"bad flag","kind":"usage"}` + "\n"},
		{"html", xerr.Authf("run xcli auth login --client-id <ID> & retry"), `{"error":"run xcli auth login --client-id <ID> & retry","kind":"auth"}` + "\n"},
		{"escaped backslash", errors.New(`a\u003cb`), `{"error":"a\\u003cb","kind":"error"}` + "\n"},
		{"plain", errors.New("boom"), `{"error":"boom","kind":"error"}` + "\n"},
		{"wrapped", errors.Join(errors.New("x"), xerr.Authf("no creds").With("fix", "xcli auth setup")), `{"error":"no creds","kind":"auth","fix":"xcli auth setup"}` + "\n"},
	}
	for _, tt := range tests {
		var b bytes.Buffer
		Error(&b, tt.err)
		if b.String() != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, b.String(), tt.want)
		}
		if strings.Count(b.String(), "\n") != 1 {
			t.Errorf("%s: not one line", tt.name)
		}
	}
}

func TestRawJSON(t *testing.T) {
	tests := []struct{ in, want string }{
		{`{"b":1,"a":"<x>"}`, "{\n  \"b\": 1,\n  \"a\": \"<x>\"\n}\n"},
		{``, "{}\n"},
		{`not json`, "not json\n"},
	}
	for _, tt := range tests {
		var b bytes.Buffer
		if err := RawJSON(&b, []byte(tt.in)); err != nil {
			t.Fatal(err)
		}
		if b.String() != tt.want {
			t.Errorf("RawJSON(%q) = %q, want %q", tt.in, b.String(), tt.want)
		}
	}
}

func TestJSONKeepsHTML(t *testing.T) {
	var b bytes.Buffer
	if err := JSON(&b, map[string]string{"t": "a & <b>"}); err != nil {
		t.Fatal(err)
	}
	if b.String() != "{\n  \"t\": \"a & <b>\"\n}\n" {
		t.Errorf("JSON = %q", b.String())
	}
}
