package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/guard"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// guardDeps fail the test if the hook builds a client, opens the store or
// loads the registry.
func guardDeps(t testing.TB) deps {
	return deps{
		newClient: func(*app.App) (xapi.Requester, error) {
			t.Error("hook built a client")
			return nil, nil
		},
		newStore: func() (auth.Store, error) {
			t.Error("hook opened the credential store")
			return nil, nil
		},
		loadRegistry: func() (*spec.Registry, error) {
			t.Error("hook loaded the spec")
			return spec.Embedded()
		},
	}
}

func runHook(t testing.TB, stdin io.Reader) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(context.Background(), guardDeps(t), []string{"guard", "claude-code"}, stdin, &out, &errOut)
	return code, out.String(), errOut.String()
}

func bashEvent(command string) string {
	b, _ := json.Marshal(map[string]any{
		"session_id": "abc", "transcript_path": "/tmp/t.jsonl", "cwd": "/tmp", "permission_mode": "default",
		"hook_event_name": "PreToolUse", "tool_name": "Bash",
		"tool_input":  map[string]any{"command": command, "description": "run it", "timeout": 120000},
		"tool_use_id": "toolu_1",
	})
	return string(b)
}

func askLine(reason string) string {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "ask", "permissionDecisionReason": reason,
	}})
	// The hook does not escape <, >, & as <...; neither do these reasons.
	return string(b) + "\n"
}

func TestGuardHookEvents(t *testing.T) {
	huge := strings.Repeat("echo hello; ", 1<<20/12) + "xcli post hi --yes"
	hugeSilent := strings.Repeat("echo hello; ", 1<<20/12) + "xcli read 1"
	cases := []struct {
		name, stdin, want string
	}{
		{"bash write", bashEvent("xcli post hi --yes"), askLine("`xcli post … --yes` would publish to X; approve only if you asked for exactly this.")},
		{"bash write in compound", bashEvent("cd ~/x && xcli --json follow @x --yes | jq ."), askLine("`xcli follow … --yes` would follow a user on X; approve only if you asked for exactly this.")},
		{"bash uncertain", bashEvent("bash -c 'xcli post hi --yes'"), askLine(guard.Classify("bash -c 'xcli post hi --yes'").Reason)},
		{"bash read", bashEvent("xcli read 1"), ""},
		{"bash preview", bashEvent("xcli preview post hi --yes"), ""},
		{"bash no xcli", bashEvent("go test ./..."), ""},
		{"non-Bash tool", `{"hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":"a","content":"xcli post --yes"}}`, ""},
		{"Bash without command", `{"tool_name":"Bash","tool_input":{}}`, ""},
		{"Bash command not a string", `{"tool_name":"Bash","tool_input":{"command":["xcli","post","--yes"]}}`, ""},
		{"Bash tool_input not an object", `{"tool_name":"Bash","tool_input":"xcli post --yes"}`, ""},
		{"empty stdin", "", ""},
		{"invalid JSON", `{"tool_name":"Bash","tool_input":{"command":"xcli post --yes"`, ""},
		{"JSON array", `["xcli post --yes"]`, ""},
		{"1 MB write", bashEvent(huge), askLine("`xcli post … --yes` would publish to X; approve only if you asked for exactly this.")},
		{"1 MB read", bashEvent(hugeSilent), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := runHook(t, strings.NewReader(c.stdin))
			if code != 0 || out != c.want || errOut != "" {
				t.Errorf("exit %d\nstdout %q\nwant   %q\nstderr %q", code, out, c.want, errOut)
			}
		})
	}
}

func TestGuardHookNilAndFailingStdin(t *testing.T) {
	if code, out, _ := runHook(t, nil); code != 0 || out != "" {
		t.Errorf("nil stdin: %d %q", code, out)
	}
	if code, out, _ := runHook(t, failingReader{}); code != 0 || out != "" {
		t.Errorf("failing stdin: %d %q", code, out)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// checkHookOutput: exit 0, and stdout empty or one line of the hook JSON.
func checkHookOutput(t testing.TB, code int, out string) {
	t.Helper()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out == "" {
		return
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout is not one line: %q", out)
	}
	var raw map[string]map[string]string
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		t.Fatalf("stdout is not JSON: %q", out)
	}
	h := raw["hookSpecificOutput"]
	if len(raw) != 1 || len(h) != 3 || h["hookEventName"] != "PreToolUse" || h["permissionDecision"] != "ask" || h["permissionDecisionReason"] == "" {
		t.Fatalf("unexpected output: %q", out)
	}
}

func FuzzGuardHook(f *testing.F) {
	for _, s := range []string{"", "{}", "null", `{"tool_name":"Bash"}`, bashEvent("xcli post --yes"), bashEvent("echo xcli"), bashEvent("bash -c 'xcli'"), `{"tool_name":"Bash","tool_input":{"command":"xcli \"post --yes"}}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		code, out, _ := runHook(t, bytes.NewReader(data))
		checkHookOutput(t, code, out)
		// The same bytes as a Bash command.
		code, out, _ = runHook(t, strings.NewReader(bashEvent(string(data))))
		checkHookOutput(t, code, out)
	})
}

// The guard's notion of xcli's global flags must match the root command.
func TestGuardGlobalFlagsMatchRoot(t *testing.T) {
	a := &app.App{}
	root := newRoot(a, deps{})
	var valued []string
	root.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.NoOptDefVal == "" {
			valued = append(valued, f.Name)
		}
	})
	if strings.Join(valued, ",") != strings.Join(guard.GlobalValueFlags, ",") {
		t.Errorf("root flags taking a value %v, guard.GlobalValueFlags %v", valued, guard.GlobalValueFlags)
	}
	if f := root.PersistentFlags().Lookup("yes"); f == nil || f.Shorthand != "" || f.NoOptDefVal != "true" {
		t.Errorf("guard assumes --yes is a long-only boolean flag: %+v", f)
	}
}

func TestGuardHelp(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"guard", "--help"}, {"guard"}, {"guard", "claude-code", "--help"}} {
		r := e.run("", args...)
		if r.code != 0 || !strings.Contains(r.out, "claude-code") {
			t.Errorf("%v: exit %d %q", args, r.code, r.out)
		}
	}
	if r := e.run("", "--help"); strings.Contains(r.out, "guard") {
		t.Error("guard is listed in the main help")
	}
	if r := e.run("", "preview", "guard", "claude-code"); r.code != 2 {
		t.Errorf("preview guard: exit %d", r.code)
	}
}

// curatedOrLocalArgs are minimal arguments for each read-only command.
var readOnlyArgs = map[string][]string{
	"read": {"1"}, "search": {"golang"}, "user": {"@x"}, "count": {"hi"}, "describe": {"getUsersMe"},
	"auth check": {"getUsersMe"}, "completion": {"bash"}, "dm list": {"--with", "@x"},
}

// TestGuardCommandListsMatchTree ties guard.ReadOnlyCommands and
// guard.WriteCommands to the real command tree: every listed command
// exists; every curated command is in exactly one list; and every
// read-only command, run with --yes, sends only GET requests and writes no
// credentials.
func TestGuardCommandListsMatchTree(t *testing.T) {
	e := newEnv(t)
	ws := &writeFailStore{t: t, inner: auth.NewMemoryStore(map[string]string{auth.KeyBearerToken: "b"})}
	e.d.newStore = func() (auth.Store, error) { return ws, nil }
	a := &app.App{LoadRegistry: spec.Embedded}
	root := newRoot(a, e.d)
	root.InitDefaultCompletionCmd()
	find := func(p string) *cobra.Command {
		c, rest, err := root.Find(strings.Fields(p))
		if err != nil || len(rest) > 0 || c == root || c.CommandPath() != "xcli "+p {
			return nil
		}
		return c
	}
	ro := map[string]bool{}
	for _, p := range guard.ReadOnlyCommands {
		ro[p] = true
		if find(p) == nil {
			t.Errorf("read-only %q is not a command", p)
		}
		if guard.WriteCommands[p] != "" {
			t.Errorf("%q is in both lists", p)
		}
	}
	for p := range guard.WriteCommands {
		if find(p) == nil {
			t.Errorf("write %q is not a command", p)
		}
	}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.HasSubCommands() {
			for _, sub := range c.Commands() {
				walk(sub)
			}
			return
		}
		p := strings.TrimPrefix(c.CommandPath(), "xcli ")
		if ro[p] == (guard.WriteCommands[p] != "") {
			t.Errorf("curated %q must be in exactly one of guard.ReadOnlyCommands and guard.WriteCommands", p)
		}
	}
	for _, c := range root.Commands() {
		if c.GroupID == groupCurated {
			walk(c)
		}
	}
	for _, p := range guard.ReadOnlyCommands {
		args := append(strings.Fields(p), readOnlyArgs[p]...)
		before := len(e.fake.Requests)
		e.run("", append(args, "--yes")...)
		for _, r := range e.fake.Requests[before:] {
			if r.Method != "GET" {
				t.Errorf("read-only %q sent %s %s", p, r.Method, r.Path)
			}
		}
	}
	if len(e.fake.Requests) < 8 {
		t.Errorf("only %d requests: the read-only commands did not run", len(e.fake.Requests))
	}
}
