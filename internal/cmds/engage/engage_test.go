package engage_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/cmds/engage"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

const (
	meReply  = `{"data":{"id":"1000","username":"me_user"}}`
	bobReply = `{"data":{"id":"2000","username":"bob"}}`
	okReply  = `{"data":{"liked":true}}`
)

func execute(env *apptest.Env, args ...string) error {
	root := &cobra.Command{Use: "xcli", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(engage.Commands(env.App)...)
	root.SetArgs(args)
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	return root.ExecuteContext(context.Background())
}

type wire struct {
	method, path, body string
}

func lastWire(t *testing.T, env *apptest.Env) wire {
	t.Helper()
	r := env.Fake.Last()
	if r == nil {
		t.Fatal("no request recorded")
	}
	b := ""
	if r.JSONBody != nil {
		raw, _ := json.Marshal(r.JSONBody)
		b = string(raw)
	}
	return wire{r.Method, r.Path, b}
}

func nonGET(env *apptest.Env) int {
	n := 0
	for _, r := range env.Fake.Requests {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

const postURL = "https://x.com/someone/status/555"

func TestSimpleCommands(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		replies []string // queued before the write
		want    wire
		op      string
	}{
		{"like", []string{"like", postURL}, []string{meReply}, wire{"POST", "/2/users/1000/likes", `{"tweet_id":"555"}`}, "likePost"},
		{"unlike", []string{"unlike", "555"}, []string{meReply}, wire{"DELETE", "/2/users/1000/likes/555", ""}, "unlikePost"},
		{"repost", []string{"repost", postURL}, []string{meReply}, wire{"POST", "/2/users/1000/retweets", `{"tweet_id":"555"}`}, "repostPost"},
		{"unrepost", []string{"unrepost", postURL}, []string{meReply}, wire{"DELETE", "/2/users/1000/retweets/555", ""}, "unrepostPost"},
		{"bookmark", []string{"bookmark", postURL}, []string{meReply}, wire{"POST", "/2/users/1000/bookmarks", `{"tweet_id":"555"}`}, "createUsersBookmark"},
		{"unbookmark", []string{"unbookmark", "555"}, []string{meReply}, wire{"DELETE", "/2/users/1000/bookmarks/555", ""}, "deleteUsersBookmark"},
		{"follow id", []string{"follow", "2000"}, []string{meReply}, wire{"POST", "/2/users/1000/following", `{"target_user_id":"2000"}`}, "followUser"},
		{"follow handle", []string{"follow", "@bob"}, []string{bobReply, meReply}, wire{"POST", "/2/users/1000/following", `{"target_user_id":"2000"}`}, "followUser"},
		{"unfollow handle", []string{"unfollow", "bob"}, []string{bobReply, meReply}, wire{"DELETE", "/2/users/1000/following/2000", ""}, "unfollowUser"},
		{"mute", []string{"mute", "@bob"}, []string{bobReply, meReply}, wire{"POST", "/2/users/1000/muting", `{"target_user_id":"2000"}`}, "muteUser"},
		{"unmute", []string{"unmute", "2000"}, []string{meReply}, wire{"DELETE", "/2/users/1000/muting/2000", ""}, "unmuteUser"},
		{"block", []string{"block", "@bob"}, []string{bobReply, meReply}, wire{"POST", "/2/users/1000/blocking", `{"target_user_id":"2000"}`}, "usersIdBlock"},
		{"unblock", []string{"unblock", "2000"}, []string{meReply}, wire{"DELETE", "/2/users/1000/blocking/2000", ""}, "usersIdUnblock"},
		{"hide-reply", []string{"hide-reply", postURL}, nil, wire{"PUT", "/2/tweets/555/hidden", `{"hidden":true}`}, "hidePostsReply"},
		{"unhide-reply", []string{"unhide-reply", "555"}, nil, wire{"PUT", "/2/tweets/555/hidden", `{"hidden":false}`}, "hidePostsReply"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := apptest.NewApp(t, apptest.WithYes())
			for _, r := range tc.replies {
				env.Fake.PushJSON(200, r)
			}
			env.Fake.PushJSON(200, okReply)
			if err := execute(env, tc.args...); err != nil {
				t.Fatalf("error: %v", err)
			}
			if got := lastWire(t, env); got != tc.want {
				t.Fatalf("sent %+v, want %+v", got, tc.want)
			}
			if nonGET(env) != 1 {
				t.Fatalf("want exactly one write, got %d", nonGET(env))
			}
			res := env.JSON(t)
			if res["ok"] != true || res["action"] != tc.args[0] || res["data"] == nil || res["target"] == "" {
				t.Fatalf("bad output: %v", res)
			}
			if strings.Count(env.Out.String(), "\n") != 1 {
				t.Fatalf("output is not one compact line: %q", env.Out.String())
			}
		})
	}
}

// Every write command, with every kind of reference, sends nothing without
// --yes: not even the GET that would resolve @handle or me.
func TestNoYesSendsNothing(t *testing.T) {
	cmds := []struct {
		name string
		user bool
	}{
		{"like", false}, {"unlike", false}, {"repost", false}, {"unrepost", false},
		{"bookmark", false}, {"unbookmark", false}, {"hide-reply", false}, {"unhide-reply", false},
		{"follow", true}, {"unfollow", true}, {"mute", true}, {"unmute", true}, {"block", true}, {"unblock", true},
	}
	for _, c := range cmds {
		refs := []string{postURL}
		if c.user {
			refs = []string{"@bob", "bob", "me", "2000"}
		}
		for _, ref := range refs {
			t.Run(c.name+" "+ref, func(t *testing.T) {
				env := apptest.NewApp(t)
				err := execute(env, c.name, ref)
				e, ok := xerr.As(err)
				if !ok || e.Kind != xerr.KindConfirmation || e.ExitCode() != 3 {
					t.Fatalf("want confirmation error (exit 3), got %v", err)
				}
				if n := env.Fake.Calls(); n != 0 {
					t.Fatalf("%d request(s) sent without --yes: %+v", n, env.Fake.Requests)
				}
				if env.Out.Len() != 0 {
					t.Fatalf("unexpected stdout: %q", env.Out.String())
				}
			})
		}
	}
	t.Run("dm send", func(t *testing.T) {
		env := apptest.NewApp(t)
		err := execute(env, "dm", "send", "@bob", "hi")
		if e, ok := xerr.As(err); !ok || e.Kind != xerr.KindConfirmation {
			t.Fatalf("want confirmation error, got %v", err)
		}
		if env.Fake.Calls() != 0 {
			t.Fatalf("requests sent without --yes: %+v", env.Fake.Requests)
		}
	})
}

func TestNoYesPreviewMarksUnresolvedReferences(t *testing.T) {
	env := apptest.NewApp(t)
	err := execute(env, "follow", "@bob")
	e, _ := xerr.As(err)
	p, _ := json.Marshal(e.Details["request"])
	if env.Fake.Calls() != 0 || !strings.Contains(string(p), `"target_user_id":"{id of @bob}"`) ||
		!strings.Contains(string(p), "/2/users/{id of me}/following") || strings.Count(string(p), "is not a real id") != 2 {
		t.Fatalf("preview should mark the unresolved references: %s", p)
	}
}

func TestDryRunNoNetwork(t *testing.T) {
	for _, args := range [][]string{
		{"like", postURL}, {"follow", "@bob"}, {"unfollow", "@bob"}, {"hide-reply", "555"},
		{"dm", "send", "@bob", "hi"},
	} {
		env := apptest.NewApp(t, apptest.WithDryRun(), apptest.WithYes())
		err := execute(env, args...)
		if err == nil || !strings.Contains(err.Error(), "dry run") {
			t.Fatalf("%v: want dry-run sentinel, got %v", args, err)
		}
		if env.Fake.Calls() != 0 {
			t.Fatalf("%v: network I/O in a dry run", args)
		}
		if !strings.Contains(env.Out.String(), `"dry_run": true`) {
			t.Fatalf("%v: no preview: %s", args, env.Out.String())
		}
	}
}

func TestHandleLookedUpOnce(t *testing.T) {
	env := apptest.NewApp(t, apptest.WithYes())
	env.Fake.PushJSON(200, bobReply)
	env.Fake.PushJSON(200, meReply)
	env.Fake.PushJSON(200, okReply)
	env.Fake.PushJSON(200, okReply)
	for _, args := range [][]string{{"mute", "@bob"}, {"follow", "bob"}} {
		if err := execute(env, args...); err != nil {
			t.Fatal(err)
		}
	}
	lookups := 0
	for _, r := range env.Fake.Requests {
		if r.Method == "GET" && strings.Contains(r.Path, "/by/username/") {
			lookups++
		}
	}
	if lookups != 1 {
		t.Fatalf("handle looked up %d times, want 1", lookups)
	}
}

func TestUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no argument", []string{"like"}},
		{"bad post", []string{"like", "not-a-post"}},
		{"bad user", []string{"follow", "no spaces!"}},
		{"dm empty", []string{"dm", "send", "2000", "   "}},
		{"dm no text", []string{"dm", "send", "2000"}},
		{"dm bad media", []string{"dm", "send", "2000", "hi", "--media-id", "abc"}},
		{"dm unknown sub", []string{"dm", "nope"}},
		{"dm list limit", []string{"dm", "list", "--limit", "0"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := apptest.NewApp(t, apptest.WithYes())
			err := execute(env, tc.args...)
			if e, ok := xerr.As(err); !ok || e.Kind != xerr.KindUsage {
				t.Fatalf("want usage error, got %v", err)
			}
			if env.Fake.Calls() != 0 {
				t.Fatal("request sent despite usage error")
			}
		})
	}
}

func TestDMSend(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "m.txt")
	if err := os.WriteFile(file, []byte("from file\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		args []string
		in   string
		body string
	}{
		{"arg", []string{"dm", "send", "2000", "hello there"}, "", `{"text":"hello there"}`},
		{"file", []string{"dm", "send", "2000", "--from-file", file}, "", `{"text":"from file"}`},
		{"stdin", []string{"dm", "send", "2000", "--from-file", "-"}, "piped\n", `{"text":"piped"}`},
		{"media only", []string{"dm", "send", "2000", "--media-id", "77"}, "", `{"attachments":[{"media_id":"77"}]}`},
		{"text and media", []string{"dm", "send", "2000", "hi", "--media-id", "77"}, "", `{"attachments":[{"media_id":"77"}],"text":"hi"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := apptest.NewApp(t, apptest.WithYes(), apptest.WithStdin(tc.in))
			env.Fake.PushJSON(201, `{"data":{"dm_conversation_id":"c1","dm_event_id":"e1"}}`)
			if err := execute(env, tc.args...); err != nil {
				t.Fatal(err)
			}
			want := wire{"POST", "/2/dm_conversations/with/2000/messages", tc.body}
			if got := lastWire(t, env); got != want {
				t.Fatalf("sent %+v, want %+v", got, want)
			}
			if env.JSON(t)["target"] != "2000" {
				t.Fatalf("bad output %s", env.Out.String())
			}
		})
	}
	t.Run("both text and file", func(t *testing.T) {
		env := apptest.NewApp(t, apptest.WithYes())
		err := execute(env, "dm", "send", "2000", "hi", "--from-file", file)
		if e, ok := xerr.As(err); !ok || e.Kind != xerr.KindUsage {
			t.Fatalf("want usage error, got %v", err)
		}
	})
	t.Run("handle resolved", func(t *testing.T) {
		env := apptest.NewApp(t, apptest.WithYes())
		env.Fake.PushJSON(200, bobReply)
		env.Fake.PushJSON(201, `{"data":{}}`)
		if err := execute(env, "dm", "send", "@bob", "hi"); err != nil {
			t.Fatal(err)
		}
		if got := lastWire(t, env).path; got != "/2/dm_conversations/with/2000/messages" {
			t.Fatalf("path %s", got)
		}
	})
	t.Run("api error is returned", func(t *testing.T) {
		env := apptest.NewApp(t, apptest.WithYes())
		env.Fake.PushError(errors.New("boom"))
		if err := execute(env, "dm", "send", "2000", "hi"); err == nil {
			t.Fatal("want error")
		}
	})
}

const dmPayload = `{
 "data":[
  {"id":"1","event_type":"MessageCreate","text":"hello\nsecond line","sender_id":"2000","created_at":"2026-12-05T10:30:00.000Z","dm_conversation_id":"1000-2000"},
  {"id":"2","event_type":"MessageCreate","text":"hi bob","sender_id":"1000","created_at":"2026-12-05T10:29:00.000Z","dm_conversation_id":"1000-2000"}
 ],
 "includes":{"users":[{"id":"2000","username":"bob"}]},
 "meta":{"result_count":2}
}`

func TestDMList(t *testing.T) {
	t.Run("all conversations", func(t *testing.T) {
		env := apptest.NewApp(t)
		env.Fake.PushJSON(200, dmPayload)
		if err := execute(env, "dm", "list"); err != nil {
			t.Fatal(err)
		}
		r := env.Fake.Last()
		if r.Method != "GET" || r.Path != "/2/dm_events" {
			t.Fatalf("sent %s %s", r.Method, r.Path)
		}
		if got := r.Query.Get("max_results"); got != "20" {
			t.Fatalf("max_results %q, want 20", got)
		}
		for k, v := range map[string]string{
			"event_types": "MessageCreate", "expansions": "sender_id", "user.fields": "username,name",
			"dm_event.fields": "id,text,created_at,sender_id,event_type,dm_conversation_id",
		} {
			if r.Query.Get(k) != v {
				t.Fatalf("query %s=%q, want %q", k, r.Query.Get(k), v)
			}
		}
		want := "# Direct messages (2)\n" +
			"\n**@bob** · 2026-12-05 10:30 UTC · conversation 1000-2000\n> hello\n> second line\n" +
			"\n**1000** · 2026-12-05 10:29 UTC · conversation 1000-2000\n> hi bob\n"
		if env.Out.String() != want {
			t.Fatalf("rendered:\n%q\nwant:\n%q", env.Out.String(), want)
		}
	})
	t.Run("with a handle and limit", func(t *testing.T) {
		env := apptest.NewApp(t)
		env.Fake.PushJSON(200, bobReply)
		env.Fake.PushJSON(200, dmPayload)
		if err := execute(env, "dm", "list", "--with", "@bob", "--limit", "5"); err != nil {
			t.Fatal(err)
		}
		r := env.Fake.Last()
		if r.Path != "/2/dm_conversations/with/2000/dm_events" || r.Query.Get("max_results") != "5" {
			t.Fatalf("sent %s ?%v", r.Path, r.Query)
		}
		if strings.Contains(env.Out.String(), "conversation 1000-2000") {
			t.Fatal("conversation id should be omitted with --with")
		}
	})
	t.Run("json", func(t *testing.T) {
		env := apptest.NewApp(t)
		env.App.Opts.JSON = true
		env.Fake.PushJSON(200, dmPayload)
		if err := execute(env, "dm", "list"); err != nil {
			t.Fatal(err)
		}
		if env.JSON(t)["data"] == nil {
			t.Fatal("no data in --json output")
		}
	})
	t.Run("empty", func(t *testing.T) {
		env := apptest.NewApp(t)
		env.Fake.PushJSON(200, `{"meta":{"result_count":0}}`)
		if err := execute(env, "dm", "list"); err != nil {
			t.Fatal(err)
		}
		if env.Out.String() != "No direct messages found.\n" {
			t.Fatalf("got %q", env.Out.String())
		}
	})
}

func TestNamesAreUnique(t *testing.T) {
	env := apptest.NewApp(t)
	seen := map[string]bool{}
	for _, c := range engage.Commands(env.App) {
		if seen[c.Name()] {
			t.Fatalf("duplicate command %s", c.Name())
		}
		seen[c.Name()] = true
	}
	if len(seen) != 15 {
		t.Fatalf("got %d top-level commands, want 15 (14 wrappers + dm)", len(seen))
	}
}
