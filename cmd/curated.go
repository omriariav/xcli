package cmd

import (
	"fmt"

	"github.com/omriariav/xcli/internal/app"
	"github.com/spf13/cobra"
)

// curatedFactories are registered by the cmd/curated_<area>.go files:
//
//	func init() { registerCurated(<area>.Commands) }
var curatedFactories []func(*app.App) []*cobra.Command

// registerCurated adds a phase-2 area's commands to every root built
// afterwards.
func registerCurated(f func(*app.App) []*cobra.Command) {
	curatedFactories = append(curatedFactories, f)
}

// reservedTopLevel maps every name a curated command may not use to what
// owns it.
func reservedTopLevel() map[string]string {
	m := map[string]string{}
	for _, n := range builtinNames {
		m[n] = "built-in command"
	}
	for _, g := range knownGroups {
		m[g] = "generated API group"
	}
	return m
}

// markCuratedPreviewable marks c and its subcommands previewable: curated
// commands reach the API only through App.Call, App.Paginate and App.Send,
// so a preview prints their requests. A curated command that also changes
// local data sets app.PreviewAnnotation to "false" itself.
func markCuratedPreviewable(c *cobra.Command) {
	markPreviewable(c)
	for _, sub := range c.Commands() {
		markCuratedPreviewable(sub)
	}
}

// addCurated builds the curated commands and adds them to root. A curated
// name or alias that equals a generated group, a built-in or another
// curated command is a programming error: it panics at startup (and a
// test builds the root, so CI catches it first). It returns how many it
// added.
func addCurated(root *cobra.Command, a *app.App) int {
	taken := reservedTopLevel()
	n := 0
	for _, f := range curatedFactories {
		for _, c := range f(a) {
			for _, n := range append([]string{c.Name()}, c.Aliases...) {
				if owner, ok := taken[n]; ok {
					panic(fmt.Sprintf("xcli: curated command %q clashes with %s %q", c.Name(), owner, n))
				}
				taken[n] = "curated command"
			}
			if c.GroupID == "" {
				c.GroupID = groupCurated
			}
			markCuratedPreviewable(c)
			root.AddCommand(c)
			n++
		}
	}
	return n
}
