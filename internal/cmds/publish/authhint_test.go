package publish

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/xapi"
)

// TestThreadPreviewNamesOperationInAuthFix: with the real client and no
// credentials at all, every step of a thread preview (--dry-run and the
// confirmation error) resolves auth the way App.Send does, so its fix names
// the operation (`--for createPosts`), not a bare scope list. Nothing may
// reach the network.
func TestThreadPreviewNamesOperationInAuthFix(t *testing.T) {
	file := writeFile(t, "t.txt", "one\n---\ntwo\n---\nthree\n")
	for _, dry := range []bool{true, false} {
		var opts []apptest.Option
		if dry {
			opts = append(opts, apptest.WithDryRun())
		}
		te := newTest(t, opts...)
		for _, k := range auth.AllKeys {
			if v, ok := auth.EnvVars[k]; ok {
				t.Setenv(v, "")
			}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected network request: %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}))
		t.Cleanup(srv.Close)
		t.Setenv("XCLI_BASE_URL", srv.URL)
		store := auth.NewMemoryStore(map[string]string{})
		te.App.NewClient = func() (xapi.Requester, error) {
			return client.New(store, client.WithVersion("test"), client.WithErrOut(te.App.ErrOut)), nil
		}

		err := te.run("thread", "--from-file", file)
		var steps []any
		if dry {
			if !errors.Is(err, app.ErrDryRun) {
				t.Fatalf("dry run: %v", err)
			}
			var out map[string]any
			if err := json.Unmarshal(te.Out.Bytes(), &out); err != nil {
				t.Fatalf("stdout: %v\n%s", err, te.Out.String())
			}
			steps, _ = out["requests"].([]any)
		} else {
			steps, _ = detailsOf(t, err)["requests"].([]any)
		}
		if len(steps) != 3 {
			t.Fatalf("dry=%v: %d steps, want 3", dry, len(steps))
		}
		for i, s := range steps {
			p := s.(map[string]any)
			msg, _ := p["auth_error"].(string)
			if p["operation"] != "createPosts" || p["auth"] != "unresolved" ||
				!strings.Contains(msg, "xcli auth login --for createPosts") || strings.Contains(msg, "--scopes") {
				t.Errorf("dry=%v step %d: operation %v auth %v auth_error %q", dry, i, p["operation"], p["auth"], msg)
			}
		}
	}
}
