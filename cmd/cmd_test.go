package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type result struct {
	code        int
	out, errOut string
}

func (r result) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.out), &m); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s\nstderr: %s", err, r.out, r.errOut)
	}
	return m
}

func (r result) errJSON(t *testing.T) map[string]any {
	t.Helper()
	if strings.Count(r.errOut, "\n") != 1 {
		t.Fatalf("stderr is not exactly one line: %q", r.errOut)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(r.errOut), &m); err != nil {
		t.Fatalf("stderr is not JSON: %v: %q", err, r.errOut)
	}
	return m
}

// testEnv isolates a test: temp XCLI_HOME, env-only credentials, no
// XCLI_SPEC, a FakeRequester and an in-memory store.
type testEnv struct {
	t     *testing.T
	fake  *apptest.FakeRequester
	store *apptest.MemStore
	d     deps
	home  string
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XCLI_HOME", home)
	t.Setenv("XCLI_CRED_BACKEND", "env")
	t.Setenv("XCLI_SPEC", "")
	t.Setenv("XCLI_BASE_URL", "")
	e := &testEnv{t: t, fake: apptest.NewFakeRequester(), store: apptest.NewMemStore(), home: home}
	e.d = deps{
		newClient:    func(*app.App) (xapi.Requester, error) { return e.fake, nil },
		newStore:     func() (auth.Store, error) { return e.store, nil },
		loadRegistry: spec.Embedded,
		authCommand:  newAuthCommand,
		specURL:      "http://127.0.0.1:1/never",
		httpClient:   &http.Client{},
	}
	return e
}

func (e *testEnv) run(stdin string, args ...string) result {
	var out, errOut bytes.Buffer
	code := run(context.Background(), e.d, args, strings.NewReader(stdin), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

func registry(t *testing.T) *spec.Registry {
	t.Helper()
	r, err := spec.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// dummyValue is a valid value for a required parameter.
func dummyValue(p *spec.Param) string {
	switch {
	case len(p.Enum) > 0:
		return p.Enum[0]
	case p.In == "path":
		return "123"
	case len(p.ItemsEnum) > 0:
		return p.ItemsEnum[0]
	case p.Type == "integer" || p.Type == "number":
		if p.Minimum != nil {
			return strconv.FormatFloat(*p.Minimum, 'f', -1, 64)
		}
		return "1"
	case p.Type == "boolean":
		return "true"
	}
	return "x"
}

func requiredArgs(op *spec.Operation) []string {
	var args []string
	for i := range op.Params {
		p := &op.Params[i]
		if p.Required {
			args = append(args, "--"+p.Flag, dummyValue(p))
		}
	}
	if op.Body != nil && op.Body.Required {
		args = append(args, "--body", "{}")
	}
	return args
}

func expectedPath(op *spec.Operation) string {
	path := op.Path
	for _, p := range op.Params {
		if p.In == "path" {
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(dummyValue(&p)))
		}
	}
	return path
}

// TestEveryOperationDryRun is the proof of "all endpoints": every
// operation in the embedded spec runs through both command forms. The
// group form uses only valid dummy values and must produce no warnings;
// the call form also passes an undeclared -p name, which must be sent as a
// query parameter and reported once under "warnings".
func TestEveryOperationDryRun(t *testing.T) {
	e := newEnv(t)
	reg := registry(t)
	if len(reg.Operations()) != 276 {
		t.Fatalf("operations = %d", len(reg.Operations()))
	}
	for _, op := range reg.Operations() {
		forms := map[string][]string{
			"call":  append([]string{"call", op.ID, "--dry-run", "-p", "xcli_extra=1"}, requiredArgs(op)...),
			"group": append([]string{op.Group, op.Command, "--dry-run"}, requiredArgs(op)...),
		}
		for form, args := range forms {
			t.Run(form+"/"+op.ID, func(t *testing.T) {
				r := e.run("", args...)
				if r.code != 0 {
					t.Fatalf("exit %d\nargs: %v\nstderr: %s", r.code, args, r.errOut)
				}
				p := r.json(t)
				if p["dry_run"] != true || p["method"] != op.Method || p["path"] != expectedPath(op) || p["operation"] != op.ID {
					t.Errorf("preview = %v, want %s %s", p, op.Method, expectedPath(op))
				}
				if !strings.HasPrefix(p["url"].(string), "https://api.x.com/2/") {
					t.Errorf("url = %v", p["url"])
				}
				warns, _ := p["warnings"].([]any)
				q, _ := p["query"].(map[string]any)
				switch form {
				case "group":
					if len(warns) != 0 || strings.Contains(r.errOut, "warning") {
						t.Errorf("valid dummy values produced warnings: %v %s", warns, r.errOut)
					}
				case "call":
					if q["xcli_extra"] != "1" || len(warns) != 1 || !strings.Contains(warns[0].(string), "xcli_extra") ||
						strings.Count(r.errOut, "xcli: warning: ") != 1 {
						t.Errorf("undeclared -p: query %v warnings %v stderr %q", q, warns, r.errOut)
					}
				}
			})
		}
	}
	if n := e.fake.Calls(); n != 0 {
		t.Fatalf("dry runs made %d requester calls", n)
	}
}

// TestEveryMutationNeedsYes: every operation that is not a GET returns
// exit 3 without --yes and the requester sees no call.
func TestEveryMutationNeedsYes(t *testing.T) {
	e := newEnv(t)
	n := 0
	for _, op := range registry(t).Operations() {
		if !op.Mutating {
			continue
		}
		n++
		args := append([]string{"call", op.ID}, requiredArgs(op)...)
		r := e.run("", args...)
		if r.code != 3 {
			t.Errorf("%s: exit %d, want 3; stderr %s", op.ID, r.code, r.errOut)
			continue
		}
		m := r.errJSON(t)
		req, _ := m["request"].(map[string]any)
		if m["kind"] != "confirmation_required" || req["method"] != op.Method {
			t.Errorf("%s: error = %v", op.ID, m)
		}
		if r.out != "" {
			t.Errorf("%s: stdout = %q", op.ID, r.out)
		}
	}
	if n != 143 {
		t.Errorf("mutating operations = %d, want 143", n)
	}
	if c := e.fake.Calls(); c != 0 {
		t.Fatalf("requester saw %d calls without --yes", c)
	}
}

func TestSendWithYes(t *testing.T) {
	e := newEnv(t)
	e.fake.PushJSON(200, `{"data":{"deleted":true}}`)
	r := e.run("", "posts", "delete-posts", "--id", "5", "--yes")
	if r.code != 0 || e.fake.Calls() != 1 || e.fake.Last().Path != "/2/tweets/5" || e.fake.Last().Method != "DELETE" {
		t.Fatalf("exit %d calls %d stderr %s", r.code, e.fake.Calls(), r.errOut)
	}
	if !strings.Contains(r.out, `"deleted": true`) {
		t.Errorf("stdout = %s", r.out)
	}
}

func TestCallArgumentOrder(t *testing.T) {
	e := newEnv(t)
	tests := []struct {
		args []string
		auth string
	}{
		{[]string{"--dry-run", "call", "getUsersById", "--id", "1"}, "oauth1"},
		{[]string{"call", "--auth", "bearer", "getUsersById", "--id", "1", "--dry-run"}, "bearer"},
		{[]string{"call", "get-users-by-id", "--id=1", "--auth=oauth2", "--dry-run"}, "oauth2"},
		{[]string{"--auth", "bearer", "users", "get-users-by-id", "--id", "1", "--dry-run"}, "bearer"},
	}
	for _, tt := range tests {
		r := e.run("", tt.args...)
		if r.code != 0 {
			t.Errorf("%v: exit %d %s", tt.args, r.code, r.errOut)
			continue
		}
		if p := r.json(t); p["auth"] != tt.auth || p["path"] != "/2/users/1" {
			t.Errorf("%v: preview = %v", tt.args, p)
		}
	}
}

func TestParamFlagForms(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "call", "updateRules", "--query-dry-run", "true", "--dry-run", "--body", `{"add":[{"value":"x"}]}`)
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	if q := r.json(t)["query"].(map[string]any); q["dry_run"] != "true" {
		t.Errorf("query = %v", q)
	}
	r = e.run("", "call", "updateRules", "-p", "dry_run=false", "--dry-run", "--set", "add.0.value=x")
	if r.code != 0 || r.json(t)["query"].(map[string]any)["dry_run"] != "false" {
		t.Errorf("-p: exit %d %s %s", r.code, r.out, r.errOut)
	}
	r = e.run("", "users", "get-users-by-ids", "--ids", "1,2", "--ids", "3", "--user-fields", "created_at", "--dry-run")
	if q := r.json(t)["query"].(map[string]any); q["ids"] != "1,2,3" || q["user.fields"] != "created_at" {
		t.Errorf("array query = %v", q)
	}
}

func TestUsageErrorsAreOneLineJSON(t *testing.T) {
	e := newEnv(t)
	tests := [][]string{
		{"--bogus"},
		{"nosuchcommand"},
		{"users", "nope"},
		{"users", "get-users-me", "--nope"},
		{"users", "get-users-me", "extra-arg"},
		{"users", "get-users-by-id"},
		{"users", "get-users-by-id", "--id"},
		{"--auth", "basic", "ops"},
		{"call"},
		{"call", "noSuchOperation"},
		{"call", "--id", "1", "getUsersById"},
		{"call", "getUsersById", "--id", "1", "--bogus"},
		{"describe"},
		{"ops", "--group", "nope"},
		{"ops", "--mutating", "--read-only"},
		{"posts", "search-posts-recent", "--query", "x", "--max-results", "5", "--strict"},
		{"posts", "search-posts-recent", "--query", "x", "--sort-order", "oldest", "--strict"},
		{"call", "searchPostsRecent", "--query", "x", "-p", "tweet.fields=id", "--strict"},
		{"posts", "search-posts-recent", "--query", "x", "--max-results", "ten"},
		{"posts", "search-posts-recent", "--query", "x", "--tweet-fields", "id"},
		{"spec", "nope"},
		{"api", "GET"},
		{"api", "FETCH", "/2/users/me"},
	}
	for _, args := range tests {
		r := e.run("", args...)
		if r.code != 2 {
			t.Errorf("%v: exit %d, want 2 (stderr %q)", args, r.code, r.errOut)
			continue
		}
		if m := r.errJSON(t); m["kind"] != "usage" {
			t.Errorf("%v: %v", args, m)
		}
		if strings.Contains(r.out+r.errOut, "Usage:") {
			t.Errorf("%v: printed a usage dump", args)
		}
	}
	if e.fake.Calls() != 0 {
		t.Errorf("usage errors made %d calls", e.fake.Calls())
	}
}

// The live case from review: the spec's post.fields enum lacks author_id,
// but the API accepts it, and legacy tweet.fields still works via -p.
func TestSpecMismatchesWarn(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "users", "get-users-bookmarks", "--id", "123", "--post-fields", "created_at,author_id", "-p", "tweet.fields=author_id", "--max-results", "500", "--dry-run")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	p := r.json(t)
	q := p["query"].(map[string]any)
	if q["post.fields"] != "created_at,author_id" || q["tweet.fields"] != "author_id" || q["max_results"] != "500" {
		t.Errorf("query = %v", q)
	}
	if w, _ := p["warnings"].([]any); len(w) != 3 {
		t.Errorf("warnings = %v", p["warnings"])
	}
	if n := strings.Count(r.errOut, "xcli: warning: "); n != 3 || strings.Contains(r.errOut, `"kind"`) {
		t.Errorf("stderr = %q", r.errOut)
	}

	// Sent for real with --yes off: a GET goes out with the warning.
	e.fake.PushJSON(200, `{"data":[{"id":"1","author_id":"2"}]}`)
	r = e.run("", "users", "get-users-bookmarks", "--id", "123", "--post-fields", "author_id")
	if r.code != 0 || e.fake.Last().Query.Get("post.fields") != "author_id" || !strings.Contains(r.errOut, "warning") {
		t.Errorf("live: %d %v %q", r.code, e.fake.Last().Query, r.errOut)
	}

	// A write without --yes: the confirmation error carries the warnings
	// too, and nothing is sent.
	calls := e.fake.Calls()
	r = e.run("", "call", "createPosts", "--set", "text=hi", "-p", "future_param=1")
	if r.code != 3 || e.fake.Calls() != calls {
		t.Fatalf("unconfirmed write: exit %d", r.code)
	}
	lines := strings.Split(strings.TrimSpace(r.errOut), "\n")
	var m map[string]any
	if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &m) != nil {
		t.Fatalf("stderr = %q", r.errOut)
	}
	if w, _ := m["request"].(map[string]any)["warnings"].([]any); len(w) != 1 {
		t.Errorf("confirmation preview warnings = %v", m["request"])
	}

	// --strict with valid values is silent.
	r = e.run("", "posts", "search-posts-recent", "--query", "x", "--dry-run", "--strict", "--sort-order", "recency")
	if r.code != 0 || r.errOut != "" {
		t.Errorf("strict with valid values: %d %s", r.code, r.errOut)
	}
}

func TestHelpAndListing(t *testing.T) {
	e := newEnv(t)
	r := e.run("", "--help")
	for _, g := range knownGroups {
		if !strings.Contains(r.out, "\n  "+g+" ") {
			t.Errorf("--help does not list group %q", g)
		}
	}
	r = e.run("", "users", "--help")
	if r.code != 0 || !strings.Contains(r.out, "get-users-me") {
		t.Errorf("users --help: %d %s", r.code, r.out)
	}
	r = e.run("", "users")
	if r.code != 0 || !strings.Contains(r.out, "get-users-me") {
		t.Errorf("users: %d", r.code)
	}
	r = e.run("", "call", "getUsersBookmarks", "--help")
	if r.code != 0 || !strings.Contains(r.out, "--max-results") || !strings.Contains(r.out, "accepts me / @handle") {
		t.Errorf("call --help: %d %s %s", r.code, r.out, r.errOut)
	}
	r = e.run("", "call", "--help")
	if r.code != 0 || !strings.Contains(r.out, "operationId") {
		t.Errorf("call --help: %d", r.code)
	}
	r = e.run("", "ops")
	if r.code != 0 || strings.Count(r.out, "\n") != 276 {
		t.Errorf("ops lines = %d", strings.Count(r.out, "\n"))
	}
	r = e.run("", "ops", "--json", "--group", "Direct Messages", "--read-only")
	var list []map[string]any
	if err := json.Unmarshal([]byte(r.out), &list); err != nil || len(list) == 0 {
		t.Fatalf("ops --json: %v %s", err, r.errOut)
	}
	for _, o := range list {
		if o["group"] != "direct-messages" || o["method"] != "GET" {
			t.Errorf("filtered op = %v", o)
		}
	}
	r = e.run("", "ops", "--search", "BOOKMARK", "--scheme", "bearer")
	if r.code != 0 {
		t.Errorf("ops search: %d %s", r.code, r.errOut)
	}
	r = e.run("", "describe", "createPosts", "--json")
	d := r.json(t)
	if d["id"] != "createPosts" || d["body"] == nil || !strings.Contains(d["example"].(string), "--body") {
		t.Errorf("describe = %v", d)
	}
	r = e.run("", "describe", "get-users-bookmarks")
	if r.code != 0 || !strings.Contains(r.out, "Example:") || !strings.Contains(r.out, "--id me") {
		t.Errorf("describe text: %s", r.out)
	}
	r = e.run("", "version", "--json")
	if r.json(t)["version"] == "" {
		t.Errorf("version: %s", r.out)
	}
}

// Every flag a generated command has besides its parameter flags must be
// in spec.ReservedFlags, and no parameter flag may equal one: that is the
// list the spec package resolves collisions against.
func TestReservedFlagsMatchCommands(t *testing.T) {
	e := newEnv(t)
	reg := registry(t)
	a := &app.App{}
	root := newRoot(a, e.d)
	addGroups(root, a, reg)
	reserved := map[string]bool{}
	for _, f := range spec.ReservedFlags {
		reserved[f] = true
	}
	for _, op := range reg.Operations() {
		c, _, err := root.Find([]string{op.Group, op.Command})
		if err != nil || c.Annotations["operationId"] != op.ID {
			t.Fatalf("%s: command not found: %v", op.ID, err)
		}
		c.InitDefaultHelpFlag()
		params := map[string]bool{}
		for _, p := range op.Params {
			params[p.Flag] = true
			if reserved[p.Flag] {
				t.Errorf("%s: parameter flag %q is reserved", op.ID, p.Flag)
			}
		}
		for _, set := range []*pflag.FlagSet{c.Flags(), c.InheritedFlags()} {
			set.VisitAll(func(f *pflag.Flag) {
				if !params[f.Name] && !reserved[f.Name] {
					t.Errorf("%s: flag --%s is not in spec.ReservedFlags", op.ID, f.Name)
				}
			})
		}
	}
}

func TestKnownGroupsMatchSpec(t *testing.T) {
	got := registry(t).Groups()
	want := append([]string(nil), knownGroups...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("embedded groups %v != knownGroups %v", got, want)
	}
}

// isolateCurated empties the curated registry for one test and restores
// the real one afterwards, so tests with fake curated commands do not
// depend on which phase-2 areas are compiled in. Fake names use the
// "xcli-test-" prefix, which no real command will take.
func isolateCurated(t *testing.T) {
	t.Helper()
	saved := curatedFactories
	curatedFactories = nil
	t.Cleanup(func() { curatedFactories = saved })
}

func fakeCurated(names ...string) func(*app.App) []*cobra.Command {
	return func(*app.App) []*cobra.Command {
		var out []*cobra.Command
		for _, n := range names {
			out = append(out, &cobra.Command{Use: n, RunE: func(*cobra.Command, []string) error { return nil }})
		}
		return out
	}
}

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic", what)
		}
	}()
	f()
}

// The real root, with every phase-2 area compiled into this binary, builds
// without a name clash and lists the curated commands in their own group.
func TestRealCuratedCommandsDoNotClash(t *testing.T) {
	e := newEnv(t)
	var root *cobra.Command
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("registered curated commands clash: %v", p)
			}
		}()
		root = newRoot(&app.App{}, e.d)
	}()
	reserved := reservedTopLevel()
	for _, c := range root.Commands() {
		if c.GroupID != groupCurated {
			continue
		}
		if _, ok := reserved[c.Name()]; ok {
			t.Errorf("curated %q uses a reserved name", c.Name())
		}
	}
	if r := e.run("", "--help"); r.code != 0 {
		t.Errorf("--help with real curated commands: exit %d %s", r.code, r.errOut)
	}
}

func TestCuratedClash(t *testing.T) {
	isolateCurated(t)
	e := newEnv(t)

	for _, name := range []string{"users", "auth", "ops", "help", "direct-messages", "completion"} {
		curatedFactories = nil
		registerCurated(fakeCurated(name))
		mustPanic(t, "curated "+name, func() { newRoot(&app.App{}, e.d) })
	}
	// Two areas claiming the same name clash with each other, aliases too.
	curatedFactories = nil
	registerCurated(fakeCurated("xcli-test-dup"))
	registerCurated(fakeCurated("xcli-test-dup"))
	mustPanic(t, "duplicate curated name", func() { newRoot(&app.App{}, e.d) })
	curatedFactories = nil
	registerCurated(func(*app.App) []*cobra.Command {
		return []*cobra.Command{{Use: "xcli-test-alias", Aliases: []string{"spec"}}}
	})
	mustPanic(t, "curated alias spec", func() { newRoot(&app.App{}, e.d) })

	// A valid curated command is listed under "Everyday commands" and
	// reaches the API only through App (so --dry-run holds).
	curatedFactories = nil
	registerCurated(func(a *app.App) []*cobra.Command {
		return []*cobra.Command{{Use: "xcli-test-curated", Short: "test curated", Args: noArgs, RunE: func(c *cobra.Command, _ []string) error {
			_, err := a.Call(c.Context(), "getUsersMe", app.CallInput{})
			return err
		}}}
	})
	r := e.run("", "--help")
	if !strings.Contains(r.out, "Everyday commands:") || !strings.Contains(r.out, "xcli-test-curated") {
		t.Errorf("curated command not in help: %s", r.out)
	}
	r = e.run("", "xcli-test-curated", "--dry-run")
	if r.code != 0 || r.json(t)["path"] != "/2/users/me" || e.fake.Calls() != 0 {
		t.Errorf("curated dry run: %d %s %s", r.code, r.out, r.errOut)
	}

	// With no curated commands the empty group is not shown.
	curatedFactories = nil
	if r := e.run("", "--help"); strings.Contains(r.out, "Everyday commands:") {
		t.Error("empty curated group shown in help")
	}
}

func TestNeedsGroups(t *testing.T) {
	e := newEnv(t)
	root := newRoot(&app.App{}, e.d)
	tests := []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"--help"}, true},
		{[]string{"--version"}, false},
		{[]string{"version"}, false},
		{[]string{"auth", "status"}, false},
		{[]string{"--json", "auth", "status"}, false},
		{[]string{"--auth", "bearer", "ops"}, false},
		{[]string{"--auth=bearer", "spec", "version"}, false},
		{[]string{"call", "getUsersMe"}, false},
		{[]string{"users", "get-users-me"}, true},
		{[]string{"--yes", "posts"}, true},
		{[]string{"help", "users"}, true},
		{[]string{"completion", "zsh"}, true},
		{[]string{"__complete", "us"}, true},
		{[]string{"unknown"}, true},
	}
	for _, tt := range tests {
		if got := needsGroups(root, tt.args); got != tt.want {
			t.Errorf("needsGroups(%v) = %v, want %v", tt.args, got, tt.want)
		}
	}
}

// Commands that do not need the spec must not load it: with XCLI_SPEC
// pointing at a missing file they still work, while spec users fail.
func TestRegistryIsLazy(t *testing.T) {
	e := newEnv(t)
	var loads atomic.Int32
	e.d.loadRegistry = func() (*spec.Registry, error) {
		loads.Add(1)
		return spec.Embedded()
	}
	for _, args := range [][]string{{"--version"}, {"version"}, {"auth", "status"}, {"--json", "auth", "status"}} {
		loads.Store(0)
		if r := e.run("", args...); r.code != 0 {
			t.Errorf("%v: exit %d %s", args, r.code, r.errOut)
		}
		if loads.Load() != 0 {
			t.Errorf("%v loaded the registry", args)
		}
	}
	loads.Store(0)
	e.run("", "ops")
	if loads.Load() != 1 {
		t.Errorf("ops loaded the registry %d times", loads.Load())
	}
}

func TestAPICommand(t *testing.T) {
	e := newEnv(t)
	e.fake.PushJSON(200, `{"data":{"id":"1"}}`)
	r := e.run("", "api", "GET", "/2/users/me?user.fields=created_at", "-q", "expansions=pinned_tweet_id")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	req := e.fake.Last()
	if req.Path != "/2/users/me" || req.Query.Get("user.fields") != "created_at" || req.Query.Get("expansions") != "pinned_tweet_id" ||
		!reflect.DeepEqual(req.Schemes, []xapi.Scheme{xapi.OAuth1, xapi.OAuth2}) {
		t.Errorf("request = %+v", req)
	}
	r = e.run("", "api", "GET", "2/not/in/spec")
	if r.code != 0 || e.fake.Last().Schemes != nil || e.fake.Last().Path != "/2/not/in/spec" {
		t.Errorf("unknown path: %d %+v", r.code, e.fake.Last())
	}
	calls := e.fake.Calls()
	r = e.run("", "api", "POST", "/2/tweets", "--set", "text=hi")
	if r.code != 3 || e.fake.Calls() != calls {
		t.Errorf("api POST without --yes: exit %d", r.code)
	}
	r = e.run(`{"text":"x"}`, "api", "post", "/2/tweets", "--body", "-", "--dry-run")
	if r.code != 0 || r.json(t)["operation"] != "createPosts" {
		t.Errorf("api dry run: %d %s", r.code, r.out)
	}
}

func TestBodyFromStdin(t *testing.T) {
	e := newEnv(t)
	r := e.run(`{"text":"from stdin"}`, "posts", "create-posts", "--body", "-", "--set", "reply_settings=following", "--dry-run")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	body := r.json(t)["body"].(map[string]any)
	if body["text"] != "from stdin" || body["reply_settings"] != "following" {
		t.Errorf("body = %v", body)
	}
}

func TestSpecCommands(t *testing.T) {
	e := newEnv(t)
	data, err := spec.Decompress(spec.EmbeddedBytes())
	if err != nil {
		t.Fatal(err)
	}
	// Serve the embedded spec with one operation removed.
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	delete(m["paths"].(map[string]any), "/2/users/me")
	modified, _ := json.MarshalIndent(m, "", "  ")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "xcli/") || r.Header.Get("Authorization") != "" {
			t.Errorf("headers = %v", r.Header)
		}
		if r.URL.Path == "/fail" {
			w.WriteHeader(500)
			return
		}
		w.Write(modified)
	}))
	defer srv.Close()
	e.d.specURL = srv.URL + "/2/openapi.json"

	r := e.run("", "spec", "update", "--dry-run")
	if r.code != 0 || hits.Load() != 0 || r.json(t)["url"] != e.d.specURL {
		t.Fatalf("dry run: %d hits=%d %s", r.code, hits.Load(), r.out)
	}
	r = e.run("", "spec", "update")
	if r.code != 0 {
		t.Fatalf("update: %d %s", r.code, r.errOut)
	}
	res := r.json(t)
	if res["operations"] != float64(275) || !reflect.DeepEqual(res["removed"], []any{"getUsersMe"}) {
		t.Errorf("update result = %v", res)
	}
	path := filepath.Join(e.home, "spec", "openapi.json.gz")
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := spec.Decompress(stored); !bytes.Equal(raw, mustNormalize(t, modified)) {
		t.Error("stored spec is not the normalized download")
	}

	r = e.run("", "spec", "diff", path)
	if r.code != 0 || !reflect.DeepEqual(r.json(t)["removed"], []any{"getUsersMe"}) {
		t.Errorf("diff: %d %s", r.code, r.out)
	}
	r = e.run("", "spec", "version", "--json")
	if r.json(t)["embedded_version"] != "2.175" {
		t.Errorf("spec version: %s", r.out)
	}

	e.d.specURL = srv.URL + "/fail"
	if r := e.run("", "spec", "update"); r.code != 5 {
		t.Errorf("HTTP 500: exit %d %s", r.code, r.errOut)
	}
}

func mustNormalize(t *testing.T, b []byte) []byte {
	t.Helper()
	n, err := spec.Normalize(b)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSplitCallArgs(t *testing.T) {
	tests := []struct {
		in   []string
		op   string
		rest []string
		err  bool
	}{
		{[]string{"getUsersMe"}, "getUsersMe", nil, false},
		{[]string{"--yes", "--auth", "bearer", "op", "--id", "1"}, "op", []string{"--yes", "--auth", "bearer", "--id", "1"}, false},
		{[]string{"--auth=oauth2", "op"}, "op", []string{"--auth=oauth2"}, false},
		{[]string{"--help"}, "", []string{"--help"}, false},
		{[]string{"--id", "1", "op"}, "", nil, true},
	}
	for _, tt := range tests {
		op, rest, err := splitCallArgs(tt.in)
		if (err != nil) != tt.err || op != tt.op || (!tt.err && !reflect.DeepEqual(rest, tt.rest)) {
			t.Errorf("splitCallArgs(%v) = %q %v %v", tt.in, op, rest, err)
		}
	}
}

func TestStreamingAndBinaryCommands(t *testing.T) {
	e := newEnv(t)
	e.fake.Push(apptest.Reply{Lines: []string{`{"data":{"id":"1"}}`, `{"data":{"id":"2"}}`, `{"data":{"id":"3"}}`}})
	r := e.run("", "stream", "stream-posts-sample", "--max-events", "2")
	if r.code != 0 || r.out != "{\"data\":{\"id\":\"1\"}}\n{\"data\":{\"id\":\"2\"}}\n" {
		t.Errorf("stream: %d %q %s", r.code, r.out, r.errOut)
	}
	out := filepath.Join(t.TempDir(), "x.bin")
	e.fake.PushJSON(200, "abc")
	r = e.run("", "call", "chatMediaDownload", "--id", "1", "--media-hash-key", "k", "--output", out)
	if b, _ := os.ReadFile(out); r.code != 0 || string(b) != "abc" {
		t.Errorf("binary: %d %s", r.code, r.errOut)
	}
}

func TestPaginationFlags(t *testing.T) {
	e := newEnv(t)
	e.fake.PushJSON(200, `{"data":[{"id":"1"}],"meta":{"next_token":"n1"}}`)
	e.fake.PushJSON(200, `{"data":[{"id":"2"}],"meta":{"next_token":"n2"}}`)
	r := e.run("", "users", "get-users-followers", "--id", "1", "--all", "--max-pages", "2")
	if r.code != 0 {
		t.Fatalf("exit %d %s", r.code, r.errOut)
	}
	meta := r.json(t)["meta"].(map[string]any)
	if meta["pages"] != float64(2) || meta["next_token"] != "n2" || !strings.Contains(r.errOut, "--pagination-token n2") {
		t.Errorf("meta = %v stderr = %s", meta, r.errOut)
	}
}

// The attribution and not-affiliated note is in the root help only, and
// the version output keeps the first line scripts parse.
func TestAttribution(t *testing.T) {
	e := newEnv(t)
	lines := []string{
		"xcli is an unofficial command-line client for the X API v2.\nBuilt by Omri Ariav (https://github.com/omriariav/xcli).\nNot affiliated with, endorsed by or supported by X Corp.\n\nEvery operation",
	}
	for _, args := range [][]string{nil, {"--help"}, {"help"}} {
		r := e.run("", args...)
		if r.code != 0 || r.errOut != "" || !strings.HasPrefix(r.out, lines[0]) {
			t.Errorf("xcli %v: code %d stderr %q\n%s", args, r.code, r.errOut, r.out)
		}
	}
	for _, args := range [][]string{{"post", "--help"}, {"help", "post"}, {"users", "--help"}} {
		r := e.run("", args...)
		if r.code != 0 || strings.Contains(r.out, "Omri Ariav") || strings.Contains(r.out, "X Corp") {
			t.Errorf("xcli %v shows the root note: %s", args, r.out)
		}
	}
	r := e.run("", "version")
	out := strings.Split(r.out, "\n")
	if r.code != 0 || r.errOut != "" || out[0] != "xcli version "+Version || out[1] != "  commit:  "+Commit ||
		!strings.Contains(r.out, "\n  unofficial: by Omri Ariav, not affiliated with X Corp.\n") {
		t.Errorf("version: %q %q", r.out, r.errOut)
	}
	for _, args := range [][]string{{"--version"}, {"-v"}, {"version", "--json"}, {"whoami", "--dry-run"}} {
		if r := e.run("", args...); strings.Contains(r.out+r.errOut, "Omri") {
			t.Errorf("xcli %v shows the note: %s %s", args, r.out, r.errOut)
		}
	}
	if r := e.run("", "--version"); r.out != "xcli "+versionString()+"\n" {
		t.Errorf("--version = %q", r.out)
	}
}
