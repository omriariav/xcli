package cmd

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/spf13/cobra"
)

// writeFailStore holds OAuth 1.0a credentials and fails the test on any
// write or delete.
type writeFailStore struct {
	t      *testing.T
	inner  *auth.MemoryStore
	writes atomic.Int32
}

func (s *writeFailStore) Get(k string) (string, error) { return s.inner.Get(k) }
func (s *writeFailStore) Source(k string) string       { return s.inner.Source(k) }
func (s *writeFailStore) Backend() string              { return s.inner.Backend() }
func (s *writeFailStore) Set(k, _ string) error {
	s.writes.Add(1)
	s.t.Errorf("credential store write of %s", k)
	return nil
}
func (s *writeFailStore) Delete(k string) error {
	s.writes.Add(1)
	s.t.Errorf("credential store delete of %s", k)
	return nil
}

// previewEnv runs the real root with the real HTTP client against a local
// server that fails the test on any hit, a store that fails on any write,
// and a temporary XCLI_HOME whose state file must never appear.
type previewEnv struct {
	t     *testing.T
	d     deps
	store *writeFailStore
	hits  atomic.Int32
	home  string
	dir   string // test files
}

func newPreviewEnv(t *testing.T) *previewEnv {
	t.Helper()
	e := &previewEnv{t: t, home: t.TempDir(), dir: t.TempDir()}
	t.Setenv("XCLI_HOME", e.home)
	t.Setenv("XCLI_CRED_BACKEND", "env")
	t.Setenv("XCLI_SPEC", "")
	for _, k := range auth.AllKeys {
		if v, ok := auth.EnvVars[k]; ok {
			t.Setenv(v, "")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		t.Errorf("network request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusForbidden) // not retried by the client
	}))
	t.Cleanup(srv.Close)
	t.Setenv("XCLI_BASE_URL", srv.URL)
	e.store = &writeFailStore{t: t, inner: auth.NewMemoryStore(map[string]string{
		auth.KeyAPIKey: "k", auth.KeyAPISecret: "s", auth.KeyAccessToken: "t", auth.KeyAccessTokenSecret: "ts",
	})}
	e.d = deps{
		newClient: func(a *app.App) (xapi.Requester, error) {
			st, err := a.Store()
			if err != nil {
				return nil, err
			}
			return client.New(st, client.WithVersion("test"), client.WithErrOut(a.ErrOut)), nil
		},
		newStore:     func() (auth.Store, error) { return e.store, nil },
		loadRegistry: spec.Embedded,
		authCommand:  newAuthCommand,
		specURL:      srv.URL + "/spec.json",
		httpClient:   srv.Client(),
	}
	return e
}

func (e *previewEnv) run(args ...string) result {
	var out, errOut bytes.Buffer
	code := run(context.Background(), e.d, args, strings.NewReader(""), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

func (e *previewEnv) file(name string, data []byte) string {
	p := filepath.Join(e.dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// checkNothing asserts no request, no credential write and no file in
// XCLI_HOME (no state.json, no spec).
func (e *previewEnv) checkNothing(t *testing.T, what string) {
	t.Helper()
	if n := e.hits.Load(); n != 0 {
		t.Errorf("%s: %d network request(s)", what, n)
	}
	if n := e.store.writes.Load(); n != 0 {
		t.Errorf("%s: %d credential write(s)", what, n)
	}
	entries, _ := os.ReadDir(e.home)
	if len(entries) != 0 {
		var names []string
		for _, x := range entries {
			names = append(names, x.Name())
		}
		t.Errorf("%s: wrote %v in XCLI_HOME", what, names)
	}
}

var pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")

func previewCases(e *previewEnv) map[string][]string {
	img := e.file("cat.png", pngBytes)
	thread := e.file("t.txt", []byte("one\n---\ntwo\n---\nthree\n"))
	text := e.file("p.txt", []byte("hello from a file\n"))
	return map[string][]string{
		"post":            {"post", "--from-file", text},
		"post media":      {"post", "--media", img, "--alt", "a cat", "hi"},
		"thread":          {"thread", "--from-file", thread},
		"upload":          {"upload", img},
		"delete":          {"delete", "https://x.com/someone/status/555"},
		"follow handle":   {"follow", "@xdevelopers"},
		"dm send":         {"dm", "send", "@xdevelopers", "hi"},
		"bookmark":        {"bookmark", "555"},
		"call createPost": {"call", "createPosts", "--set", "text=hi"},
		"api POST":        {"api", "POST", "/2/tweets", "--set", "text=hi"},
		"generated write": {"posts", "create-posts", "--body", `{"text":"hi"}`},
		"generated GET":   {"users", "get-users-by-username", "--username", "xdevelopers"},
		"timeline user":   {"timeline", "--user", "@xdevelopers"},
		"bookmarks new":   {"bookmarks", "--new"},
		"whoami":          {"whoami"},
	}
}

// TestPreviewEqualsDryRun: `preview X` prints exactly what `X --dry-run`
// prints (stdout and stderr), exits 0, and sends and writes nothing.
func TestPreviewEqualsDryRun(t *testing.T) {
	e := newPreviewEnv(t)
	for name, args := range previewCases(e) {
		t.Run(name, func(t *testing.T) {
			p := e.run(append([]string{"preview"}, args...)...)
			if p.code != 0 {
				t.Fatalf("preview exit %d: %s", p.code, p.errOut)
			}
			if !strings.Contains(p.out, `"dry_run": true`) {
				t.Errorf("not a preview: %s", p.out)
			}
			e.checkNothing(t, "preview")
			d := e.run(append(append([]string{}, args...), "--dry-run")...)
			if d.code != 0 || d.out != p.out || d.errOut != p.errOut {
				t.Errorf("preview differs from --dry-run:\npreview (%d): %s%s\ndry-run (%d): %s%s", p.code, p.out, p.errOut, d.code, d.out, d.errOut)
			}
			e.checkNothing(t, "dry run")
		})
	}
}

// TestPreviewCannotBeTurnedIntoASend: flags that ask to send are refused
// (exit 2) or, after "--", are only text; nothing is sent either way.
func TestPreviewCannotBeTurnedIntoASend(t *testing.T) {
	e := newPreviewEnv(t)
	t.Setenv("XCLI_YES", "1")
	t.Setenv("XCLI_DRY_RUN", "false")
	t.Setenv("XCLI_ASSUME_YES", "true")
	refused := [][]string{
		{"preview", "follow", "@x", "--yes"},
		{"preview", "follow", "@x", "--yes=true"},
		{"preview", "follow", "@x", "--dry-run=false"},
		{"preview", "follow", "@x", "--dry-run", "--dry-run=false"},
		{"--yes", "preview", "follow", "@x"},
		{"preview", "--yes", "follow", "@x"},
		{"preview", "call", "createPosts", "--set", "text=hi", "--yes"},
		{"preview", "call", "--yes", "createPosts", "--set", "text=hi"},
		{"preview", "call", "createPosts", "--set", "text=hi", "--dry-run=false"},
		{"preview", "api", "POST", "/2/tweets", "--yes=1"},
		{"preview", "thread", "--from-file", e.file("t.txt", []byte("a\n---\nb\n")), "--yes"},
	}
	for _, args := range refused {
		r := e.run(args...)
		if r.code != 2 || !strings.Contains(r.errOut, "preview never sends a request") {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
		}
	}
	// After "--" these are positional text, so they change nothing.
	for _, args := range [][]string{
		{"preview", "post", "--", "--yes"},
		{"preview", "post", "--", "--dry-run=false"},
		{"preview", "call", "createPosts", "--set", "text=hi", "--", "--yes"},
	} {
		r := e.run(args...)
		if r.code == 0 && !strings.Contains(r.out, `"dry_run": true`) {
			t.Errorf("%v: exit 0 without a preview: %s", args, r.out)
		}
	}
	// --yes=false and a plain --dry-run are harmless.
	if r := e.run("preview", "follow", "@x", "--yes=false", "--dry-run"); r.code != 0 {
		t.Errorf("--yes=false --dry-run: exit %d %s", r.code, r.errOut)
	}
	e.checkNothing(t, "send attempts")
}

// TestPreviewRefusesLocalCommands: commands with no request to preview are
// refused (exit 2) and change nothing.
func TestPreviewRefusesLocalCommands(t *testing.T) {
	e := newPreviewEnv(t)
	for _, args := range [][]string{
		{"auth", "logout", "--all", "--yes"},
		{"auth", "logout", "--oauth1", "--yes"},
		{"auth", "setup"},
		{"auth", "status"},
		{"auth", "bearer", "--token-stdin"},
		{"spec", "update", "--yes"},
		{"spec", "version"},
		{"ops"},
		{"describe", "getUsersMe"},
		{"completion", "bash"},
		{"preview", "post", "hi"},
		{"preview", "preview", "post", "hi"},
		{"__complete", "post", ""},
	} {
		r := e.run(append([]string{"preview"}, args...)...)
		if r.code != 2 || !strings.Contains(r.errOut, "has no request to preview") {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
		}
	}
	for _, k := range []string{auth.KeyAPIKey, auth.KeyAccessToken} {
		if v, _ := e.store.Get(k); v == "" {
			t.Errorf("%s was removed", k)
		}
	}
	e.checkNothing(t, "refused commands")

	// version and help just run.
	for _, args := range [][]string{{"version"}, {"help"}, {"help", "post"}, {"post", "--help"}, {"users", "--help"}} {
		if r := e.run(append([]string{"preview"}, args...)...); r.code != 0 || r.out == "" {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
		}
	}
}

// TestPreviewNeedsACommand: an invocation that names no previewable
// command is a usage error, never help with exit 0. Everything after "--"
// is an argument, not a command, so "preview -- post ..." is refused.
func TestPreviewNeedsACommand(t *testing.T) {
	e := newPreviewEnv(t)
	for _, args := range [][]string{
		{"preview"},
		{"preview", "--"},
		{"preview", "--", "post", "hi", "--yes"},
		{"preview", "--", "post", "hi"},
		{"preview", "--json", "--", "follow", "@x"},
		{"preview", "--", "--help"},
		{"preview", "--json"},
		{"preview", "users"},
		{"preview", "posts", "--", "create-posts"},
		{"preview", "bogus"},
	} {
		r := e.run(args...)
		// Generated groups are runnable but unmarked, so they get the
		// "has no request to preview" refusal; either way exit 2.
		if r.code != 2 || r.out != "" || !(strings.Contains(r.errOut, "xcli preview needs a command") || strings.Contains(r.errOut, "has no request to preview")) {
			t.Errorf("%v: exit %d out %q err %s", args, r.code, r.out, r.errOut)
		}
	}
	e.checkNothing(t, "no command")
}

func TestPreviewHelp(t *testing.T) {
	e := newPreviewEnv(t)
	for _, args := range [][]string{{"preview", "--help"}, {"preview", "-h"}, {"help", "preview"}} {
		r := e.run(args...)
		if r.code != 0 || !strings.Contains(r.out, previewSentence) {
			t.Errorf("%v: exit %d %q", args, r.code, r.out)
		}
	}
	r := e.run("__complete", "preview", "")
	if r.code != 0 || !strings.Contains(r.out, "follow") || !strings.Contains(r.out, "call") || strings.Contains(r.out, "\nauth") || strings.Contains(r.out, "\nspec") {
		t.Errorf("completion: %q", r.out)
	}
}

// curatedPreviewArgs are minimal arguments for each previewable curated
// leaf. A new previewable curated command fails TestPreviewEveryLeaf until
// it is listed here.
func curatedPreviewArgs(e *previewEnv) map[string][]string {
	img := e.file("leaf.png", pngBytes)
	thread := e.file("leaf.txt", []byte("one\n---\ntwo\n"))
	m := map[string][]string{
		"read": {"555"}, "timeline": nil, "mentions": nil, "likes": nil, "search": {"golang"},
		"user": {"@x"}, "whoami": nil, "bookmarks": {"--new"}, "balance": nil,
		"dm": nil, "dm send": {"@x", "hi"}, "dm list": {"--with", "@x"},
		"post": {"hi"}, "thread": {"--from-file", thread}, "count": {"hi"}, "delete": {"555"}, "upload": {img},
		"call": {"getUsersMe"}, "api": {"GET", "/2/users/me"}, "version": nil, "help": nil,
	}
	for _, n := range []string{"like", "unlike", "repost", "unrepost", "bookmark", "unbookmark", "hide-reply", "unhide-reply"} {
		m[n] = []string{"555"}
	}
	for _, n := range []string{"follow", "unfollow", "mute", "unmute", "block", "unblock"} {
		m[n] = []string{"@x"}
	}
	return m
}

// TestPreviewEveryLeaf walks the whole command tree: every previewable
// leaf runs under preview with minimal valid arguments (generated
// operations with their required flags), and every other runnable command
// is refused; none sends or writes anything.
func TestPreviewEveryLeaf(t *testing.T) {
	e := newPreviewEnv(t)
	a := &app.App{LoadRegistry: spec.Embedded}
	root := newRoot(a, e.d)
	reg := registry(t)
	addGroups(root, a, reg)
	root.InitDefaultCompletionCmd()
	curated := curatedPreviewArgs(e)

	var leaves, refused []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			walk(sub)
		}
		if c.Run == nil && c.RunE == nil {
			return
		}
		path := strings.TrimPrefix(c.CommandPath(), "xcli ")
		if !previewable(c) {
			refused = append(refused, path)
			return
		}
		leaves = append(leaves, path)
	}
	walk(root)
	sort.Strings(leaves)
	if len(leaves) < 276 {
		t.Fatalf("only %d previewable leaves", len(leaves))
	}
	for path := range curated {
		if !slices.Contains(leaves, path) {
			t.Errorf("curatedPreviewArgs lists %q, which is not a previewable command", path)
		}
	}
	for _, path := range leaves {
		args := strings.Fields(path)
		if id := findOperation(root, args); id != "" {
			op, _ := reg.Get(id)
			args = append(args, requiredArgs(op)...)
		} else {
			extra, ok := curated[path]
			if !ok {
				t.Errorf("previewable %q has no entry in curatedPreviewArgs", path)
				continue
			}
			args = append(args, extra...)
		}
		r := e.run(append([]string{"preview"}, args...)...)
		if r.code != 0 {
			t.Errorf("preview %v: exit %d %s", args, r.code, r.errOut)
		}
	}
	for _, path := range refused {
		r := e.run(append([]string{"preview"}, strings.Fields(path)...)...)
		if r.code != 2 || !strings.Contains(r.errOut, "has no request to preview") {
			t.Errorf("preview %s: exit %d %s", path, r.code, r.errOut)
		}
	}
	for _, want := range []string{"auth logout", "auth setup", "spec update", "ops", "preview"} {
		if !slices.Contains(refused, want) {
			t.Errorf("%q is not refused (refused: %v)", want, refused)
		}
	}
	e.checkNothing(t, "every leaf")
}

func findOperation(root *cobra.Command, args []string) string {
	c, _, err := root.Find(args)
	if err != nil || c == nil {
		return ""
	}
	return c.Annotations["operationId"]
}

// Defence in depth inside the App: in preview mode the requester refuses
// every request and stream, and the store and state refuse writes, even
// when a caller ignores the dry run.
func TestPreviewModeRefusesAtTheSource(t *testing.T) {
	e := newPreviewEnv(t)
	a := &app.App{NewStore: e.d.newStore, LoadRegistry: spec.Embedded, Home: e.home}
	a.NewClient = func() (xapi.Requester, error) { return e.d.newClient(a) }
	a.StartPreview()
	a.Opts.DryRun = false // a buggy path cannot undo it
	a.Opts.Yes = true
	c, err := a.Client()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), &xapi.Request{Method: "GET", Path: "/2/users/me"}); err == nil || !strings.Contains(err.Error(), "never sends a request") {
		t.Errorf("Do: %v", err)
	}
	if err := c.Stream(context.Background(), &xapi.Request{Method: "GET", Path: "/2/tweets/search/stream"}, nil); err == nil {
		t.Error("Stream was not refused")
	}
	if s, err := c.ResolveScheme([]xapi.Scheme{xapi.OAuth1}, nil, xapi.Auto); err != nil || s != xapi.OAuth1 {
		t.Errorf("ResolveScheme: %v %v", s, err)
	}
	st, _ := a.Store()
	if st.Set(auth.KeyAPIKey, "x") == nil || st.Delete(auth.KeyAPIKey) == nil {
		t.Error("store write not refused")
	}
	if a.State().Set("k", "v") == nil {
		t.Error("state write not refused")
	}
	// Send goes down the dry-run path although Opts says otherwise.
	reg, _ := a.Registry()
	op, _ := reg.Get("createPosts")
	var out bytes.Buffer
	a.Out = &out
	if _, err := a.Send(context.Background(), op, &xapi.Request{Method: "POST", Path: "/2/tweets"}); err != app.ErrDryRun {
		t.Errorf("Send: %v", err)
	}
	e.checkNothing(t, "app")
}
