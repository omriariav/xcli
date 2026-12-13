package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Measured on the development machine (Apple M5 Max): --version ~5 ms,
// ops ~13 ms, users --help ~12 ms. The contract budgets are 50 ms and
// 250 ms; the limits below are padded for slow CI runners.
var startupBudgets = []struct {
	args   []string
	budget time.Duration
}{
	{[]string{"--version"}, 250 * time.Millisecond},
	{[]string{"auth", "status"}, 250 * time.Millisecond},
	{[]string{"ops"}, 1000 * time.Millisecond},
	{[]string{"users", "--help"}, 1000 * time.Millisecond},
}

func buildBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the binary; skipped with -short")
	}
	bin := filepath.Join(t.TempDir(), "xcli")
	out, err := exec.Command("go", "build", "-o", bin, "github.com/omriariav/xcli/cmd/xcli").CombinedOutput()
	if err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func binaryEnv(t *testing.T) []string {
	home := t.TempDir()
	env := []string{"XCLI_HOME=" + home, "XCLI_CRED_BACKEND=env", "HOME=" + home, "PATH=" + os.Getenv("PATH")}
	return env
}

func TestStartupBudgets(t *testing.T) {
	bin := buildBinary(t)
	env := binaryEnv(t)
	for _, b := range startupBudgets {
		var times []time.Duration
		for i := 0; i < 7; i++ {
			c := exec.Command(bin, b.args...)
			c.Env = env
			start := time.Now()
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("%v: %v\n%s", b.args, err, out)
			}
			times = append(times, time.Since(start))
		}
		sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
		median := times[len(times)/2]
		t.Logf("%v: median %v", b.args, median)
		if median > b.budget {
			t.Errorf("%v: median %v over budget %v", b.args, median, b.budget)
		}
	}
}

// End to end through the real binary: a dry run needs no credentials and
// touches neither the network nor the keychain.
func TestBinaryDryRun(t *testing.T) {
	bin := buildBinary(t)
	c := exec.Command(bin, "call", "getUsersMe", "--dry-run")
	c.Env = binaryEnv(t)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	var p map[string]any
	if err := json.Unmarshal(out, &p); err != nil || p["url"] != "https://api.x.com/2/users/me" || p["auth"] != "unresolved" {
		t.Errorf("preview = %s", out)
	}

	c = exec.Command(bin, "posts", "create-posts", "--set", "text=hi")
	c.Env = binaryEnv(t)
	err = c.Run()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Errorf("unconfirmed write: %v, want exit 3", err)
	}
}

// The guard hook runs before every Bash call: time the whole process on a
// typical event, and check the binary's exact output and exit code.
func TestGuardHookProcess(t *testing.T) {
	bin := buildBinary(t)
	event := `{"session_id":"s","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"cd ~/code/xcli && xcli post \"hello\" --yes","description":"post"}}`
	var times []time.Duration
	var out []byte
	for i := 0; i < 7; i++ {
		c := exec.Command(bin, "guard", "claude-code")
		c.Env = binaryEnv(t)
		c.Stdin = strings.NewReader(event)
		start := time.Now()
		o, err := c.Output()
		times = append(times, time.Since(start))
		if err != nil {
			t.Fatalf("guard: %v", err)
		}
		out = o
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	median := times[len(times)/2]
	t.Logf("guard claude-code: median %v", median)
	if median > 250*time.Millisecond {
		t.Errorf("guard median %v over budget 250ms", median)
	}
	want := "{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"ask\",\"permissionDecisionReason\":\"`xcli post … --yes` would publish to X; approve only if you asked for exactly this.\"}}\n"
	if string(out) != want {
		t.Errorf("stdout = %q", out)
	}
	for _, in := range []string{"", "not json", `{"tool_name":"Bash","tool_input":{"command":"ls"}}`} {
		c := exec.Command(bin, "guard", "claude-code")
		c.Env = binaryEnv(t)
		c.Stdin = strings.NewReader(in)
		o, err := c.Output()
		if err != nil || len(o) != 0 {
			t.Errorf("%q: err %v stdout %q", in, err, o)
		}
	}
}
