package cmd

import (
	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/authcmd"
	"github.com/spf13/cobra"
)

// newAuthCommand wires `xcli auth`. The registry is loaded only when a
// subcommand calls Security or Operation (auth login, scopes, check), so
// `xcli auth status` stays free of spec parsing.
func newAuthCommand(a *app.App) *cobra.Command {
	return authcmd.New(authcmd.Deps{
		Store:                  a.Store,
		Client:                 a.Client,
		BeforeCredentialChange: func() error { return a.State().ClearIdentity() },
		Security: func() (string, string, []string) {
			reg, err := a.Registry()
			if err != nil {
				return "", "", nil
			}
			return reg.Security()
		},
		Operation: func(name string) (*authcmd.OperationInfo, error) {
			reg, err := a.Registry()
			if err != nil {
				return nil, err
			}
			op, err := reg.Get(name)
			if err != nil {
				return nil, err
			}
			return &authcmd.OperationInfo{ID: op.ID, Method: op.Method, Path: op.Path, Schemes: op.Schemes, Scopes: op.Scopes}, nil
		},
		Out:    a.Out,
		ErrOut: a.ErrOut,
		JSON:   func() bool { return a.Opts.JSON },
		Yes:    func() bool { return a.Opts.Yes },
	})
}
