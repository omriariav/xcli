package read

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/render"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

var handleRe = regexp.MustCompile(`^@?([A-Za-z0-9_]{1,15})$`)

func newUser(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "user <ref>",
		Short: "Profile card for a user (me, @handle, handle or id)",
		Long: `One user lookup (getUsersByUsername, getUsersById or getUsersMe): name,
handle, id, bio, location, url, created, verified, follower / following /
post counts and the pinned post id.`,
		Example: "  xcli user @jack\n  xcli user 12",
		Args:    oneArg("me, @handle, handle or numeric id"),
		RunE: func(c *cobra.Command, args []string) error {
			ref := strings.TrimSpace(args[0])
			q := url.Values{}
			q.Set("user.fields", profileUserFields)
			var op string
			in := app.CallInput{Query: q}
			switch {
			case strings.EqualFold(ref, "me"):
				op = "getUsersMe"
			case isDigits(ref):
				op, in.PathParams = "getUsersById", map[string]string{"id": ref}
			default:
				m := handleRe.FindStringSubmatch(ref)
				if m == nil {
					return xerr.Usagef("not a user reference: %q (use me, @handle or a numeric id)", ref)
				}
				op, in.PathParams = "getUsersByUsername", map[string]string{"username": m[1]}
			}
			payload, err := a.Call(c.Context(), op, in)
			if err != nil {
				return err
			}
			u, _ := payload["data"].(map[string]any)
			if u == nil {
				return notFound("user "+ref, payload)
			}
			return emit(a, payload, func() string { return render.User(u) })
		},
	}
}

func newWhoami(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "whoami",
		Short: "The authenticated user (id, handle, name); refreshes the cached identity",
		Long: `One call to getUsersMe, bypassing the cached identity, and then refreshing
it so that "me" resolves to this account in every other command.`,
		Args: noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			// RefreshMe bypasses the cached identity and rewrites it, so
			// "me" resolves to this account in every other command.
			_, _, payload, err := a.RefreshMe(c.Context())
			if err != nil {
				if payload != nil {
					return notFound("authenticated user", payload)
				}
				return err
			}
			u, _ := payload["data"].(map[string]any)
			return emit(a, payload, func() string {
				return fmt.Sprintf("**@%s** · %s · id %s\n", render.Str(u, "username"), render.Str(u, "name"), render.Str(u, "id"))
			})
		},
	}
}
