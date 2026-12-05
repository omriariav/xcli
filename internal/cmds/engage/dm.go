package engage

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

var mediaIDRe = regexp.MustCompile(`^[0-9]{1,19}$`)

func newDM(a *app.App) *cobra.Command {
	dm := &cobra.Command{
		Use:   "dm",
		Short: "Send and list direct messages",
		Args: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return xerr.Usagef("unknown command %q for %q", args[0], c.CommandPath())
			}
			return nil
		},
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	dm.AddCommand(newDMSend(a), newDMList(a))
	return dm
}

func newDMSend(a *app.App) *cobra.Command {
	var fromFile, mediaID string
	c := &cobra.Command{
		Use:   "send <user> [TEXT]",
		Short: "Send a direct message",
		Long: "Send a direct message to a user (me, @handle, handle or numeric id).\n" +
			"The text is the second argument or --from-file (- reads stdin), never both.\n" +
			"Sent only with --yes; without it the preview is printed (exit 3).",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return xerr.Usagef("usage: xcli dm send <user> [TEXT] [--from-file PATH] [--media-id ID]")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := messageText(a, args, fromFile, cmd.Flags().Changed("from-file"))
			if err != nil {
				return err
			}
			if mediaID != "" && !mediaIDRe.MatchString(mediaID) {
				return xerr.Usagef("--media-id must be a numeric media id, got %q", mediaID)
			}
			if text == "" && mediaID == "" {
				return xerr.Usagef("empty message: give TEXT, --from-file or --media-id")
			}
			ctx := cmd.Context()
			pid, err := resolveUser(ctx, a, http.MethodPost, args[0])
			if err != nil {
				return err
			}
			body := map[string]any{}
			if text != "" {
				body["text"] = text
			}
			if mediaID != "" {
				body["attachments"] = []any{map[string]any{"media_id": mediaID}}
			}
			payload, err := a.Call(ctx, "createDirectMessagesByParticipantId", app.CallInput{
				PathParams: map[string]string{"participant_id": pid},
				JSONBody:   body,
			})
			if err != nil {
				return err
			}
			return writeResult(a, "dm send", pid, payload)
		},
	}
	c.Flags().StringVar(&fromFile, "from-file", "", "read the message text from a file (- for stdin)")
	c.Flags().StringVar(&mediaID, "media-id", "", "attach an uploaded media id")
	return c
}

// messageText returns the message text from the positional argument or the
// file, never both. Trailing newlines of file text are stripped; a text
// that is only whitespace counts as empty.
func messageText(a *app.App, args []string, fromFile string, fileSet bool) (string, error) {
	var text string
	switch {
	case fileSet && len(args) > 1:
		return "", xerr.Usagef("give the text as an argument or with --from-file, not both")
	case fileSet:
		var b []byte
		var err error
		if fromFile == "-" {
			if a.In == nil {
				return "", xerr.Usagef("no stdin available")
			}
			b, err = io.ReadAll(a.In)
		} else {
			b, err = os.ReadFile(fromFile)
		}
		if err != nil {
			return "", xerr.Usagef("cannot read --from-file %q: %v", fromFile, err)
		}
		text = strings.TrimRight(string(b), "\r\n")
	case len(args) > 1:
		text = args[1]
	}
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	return text, nil
}

func newDMList(a *app.App) *cobra.Command {
	var with string
	var limit int
	c := &cobra.Command{
		Use:   "list",
		Short: "List recent direct messages",
		Long: "List recent direct-message events, newest first: across all conversations, or with one\n" +
			"user (--with). Each message is a billed read; --limit defaults to 20.",
		Args: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return xerr.Usagef("%s takes no arguments, got %q", c.CommandPath(), strings.Join(args, " "))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 {
				return xerr.Usagef("--limit must be at least 1")
			}
			ctx := cmd.Context()
			q := url.Values{
				"event_types":     {"MessageCreate"},
				"dm_event.fields": {"id,text,created_at,sender_id,event_type,dm_conversation_id"},
				"expansions":      {"sender_id"},
				"user.fields":     {"username,name"},
			}
			in := app.CallInput{Query: q}
			op := "getDirectMessagesEvents"
			if with != "" {
				pid, err := a.UserID(ctx, with)
				if err != nil {
					return err
				}
				op = "getDirectMessagesEventsByParticipantId"
				in.PathParams = map[string]string{"participant_id": pid}
			}
			payload, err := a.Paginate(ctx, op, in, limit, 0)
			if err != nil {
				return err
			}
			if a.Opts.JSON {
				return printer.JSON(a.Out, payload)
			}
			_, err = io.WriteString(a.Out, renderDMs(payload, with == ""))
			return err
		},
	}
	c.Flags().StringVar(&with, "with", "", "only the conversation with this user (me, @handle, handle or id)")
	c.Flags().IntVar(&limit, "limit", 20, "maximum number of messages")
	return c
}

// renderDMs renders the DM events as markdown: sender, time, text.
func renderDMs(payload map[string]any, showConversation bool) string {
	events, _ := payload["data"].([]any)
	users := map[string]string{}
	if inc, ok := payload["includes"].(map[string]any); ok {
		us, _ := inc["users"].([]any)
		for _, u := range us {
			m, _ := u.(map[string]any)
			id, _ := m["id"].(string)
			if un, _ := m["username"].(string); id != "" && un != "" {
				users[id] = "@" + un
			}
		}
	}
	var b strings.Builder
	if len(events) == 0 {
		return "No direct messages found.\n"
	}
	fmt.Fprintf(&b, "# Direct messages (%d)\n", len(events))
	for _, e := range events {
		m, _ := e.(map[string]any)
		sender, _ := m["sender_id"].(string)
		who := users[sender]
		if who == "" {
			who = sender
		}
		if who == "" {
			who = "unknown"
		}
		fmt.Fprintf(&b, "\n**%s** · %s", who, dmTime(m["created_at"]))
		if showConversation {
			if cid, _ := m["dm_conversation_id"].(string); cid != "" {
				fmt.Fprintf(&b, " · conversation %s", cid)
			}
		}
		b.WriteString("\n")
		text, _ := m["text"].(string)
		if text == "" {
			if et, _ := m["event_type"].(string); et != "" {
				text = "(" + et + ")"
			} else {
				text = "(no text)"
			}
		}
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			b.WriteString("> " + line + "\n")
		}
	}
	return b.String()
}

func dmTime(v any) string {
	s, _ := v.(string)
	if s == "" {
		return "unknown time"
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
	return s
}
