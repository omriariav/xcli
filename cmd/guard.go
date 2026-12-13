package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/omriariav/xcli/internal/guard"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// maxHookEvent bounds what the hook reads from stdin.
const maxHookEvent = 32 << 20

func newGuardCommand() *cobra.Command {
	c := &cobra.Command{
		Use:    "guard",
		Short:  "Hooks that make agents ask before an xcli write",
		Hidden: true,
		Long: `Hooks for AI coding agents. "xcli guard claude-code" is a Claude Code
PreToolUse hook: it reads the hook event on stdin and, when the Bash command
in it would run an xcli write (--yes), change local data (auth setup/login/
bearer/logout, spec update, --output FILE), or might (shell expansion, eval
of text built at run time, a script on stdin, ...), answers "ask" so the
user approves it even if their settings pre-approve xcli. Otherwise it prints nothing. It always exits 0, reads no
credentials, state or spec, and never uses the network. It is best-effort:
a shell command line can build any command at run time.`,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	c.AddCommand(&cobra.Command{
		Use:   "claude-code",
		Short: "Claude Code PreToolUse hook: ask before an xcli write (reads the event on stdin)",
		Long: `Reads one Claude Code PreToolUse event (JSON) on stdin. For a Bash command
that would run an xcli write, or might, prints one line:
{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"..."}}
Otherwise prints nothing. Always exits 0.`,
		Example: `  # .claude/settings.json (or a plugin's hooks.json). The command fails
  # open: without xcli, or with an xcli too old to have this hook, it
  # exits 0 with no opinion instead of blocking every Bash call.
  {"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command",
    "command":"command -v xcli >/dev/null 2>&1 || exit 0; out=$(xcli guard claude-code 2>/dev/null) || exit 0; printf '%s' \"$out\""}]}]}}`,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return xerr.Usagef("guard claude-code takes no arguments; it reads the hook event on stdin")
			}
			guardClaudeCode(c.InOrStdin(), c.OutOrStdout())
			return nil
		},
	})
	return c
}

type hookOutput struct {
	HookSpecificOutput struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

// guardClaudeCode answers one PreToolUse event. It always returns 0 and
// prints either nothing or exactly one line of JSON, whatever the input.
func guardClaudeCode(stdin io.Reader, stdout io.Writer) (code int) {
	defer func() {
		_ = recover()
		code = 0
	}()
	if stdin == nil {
		return 0
	}
	data, _ := io.ReadAll(io.LimitReader(stdin, maxHookEvent+1))
	var reason string
	if len(data) > maxHookEvent {
		if !bytes.Contains(bytes.ToLower(data), []byte("xcli")) {
			return 0
		}
		reason = "This tool call is too large for the xcli guard to check and mentions xcli, so an xcli write cannot be ruled out; check it before approving."
	} else {
		var ev struct {
			ToolName  string          `json:"tool_name"`
			ToolInput json.RawMessage `json:"tool_input"`
		}
		if json.Unmarshal(data, &ev) != nil || ev.ToolName != "Bash" {
			return 0
		}
		var in struct {
			Command *string `json:"command"`
		}
		if json.Unmarshal(ev.ToolInput, &in) != nil || in.Command == nil {
			return 0
		}
		d := guard.Classify(*in.Command)
		if !d.Ask {
			return 0
		}
		reason = d.Reason
	}
	var out hookOutput
	out.HookSpecificOutput.HookEventName = "PreToolUse"
	out.HookSpecificOutput.PermissionDecision = "ask"
	out.HookSpecificOutput.PermissionDecisionReason = strings.TrimSpace(reason)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(out) != nil {
		return 0
	}
	_, _ = stdout.Write(buf.Bytes())
	return 0
}
