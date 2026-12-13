package cmd

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/spf13/cobra"
)

// Version information, set with -ldflags at build time. `go install`
// builds fall back to the module version and VCS stamps.
var (
	Version   = ""
	Commit    = ""
	BuildDate = ""
)

func init() {
	if Version == "" || Commit == "" || BuildDate == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			if Version == "" && info.Main.Version != "" && info.Main.Version != "(devel)" {
				Version = info.Main.Version
			}
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" && Commit == "" && len(s.Value) >= 7 {
					Commit = s.Value[:7]
				}
				if s.Key == "vcs.time" && BuildDate == "" {
					BuildDate = s.Value
				}
			}
		}
	}
	if Version == "" {
		Version = "dev"
	}
	if Commit == "" {
		Commit = "unknown"
	}
	if BuildDate == "" {
		BuildDate = "unknown"
	}
}

func versionString() string {
	return fmt.Sprintf("%s (commit %s, built %s)", Version, Commit, BuildDate)
}

func newVersionCommand(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:         "version",
		Short:       "Print version information",
		Args:        noArgs,
		Annotations: map[string]string{app.PreviewAnnotation: "true"},
		RunE: func(c *cobra.Command, _ []string) error {
			if a.Opts.JSON {
				return printer.JSON(a.Out, map[string]string{
					"version": Version, "commit": Commit, "built": BuildDate,
					"go": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
				})
			}
			fmt.Fprintf(a.Out, "xcli version %s\n", Version)
			fmt.Fprintf(a.Out, "  commit:  %s\n", Commit)
			fmt.Fprintf(a.Out, "  built:   %s\n", BuildDate)
			fmt.Fprintf(a.Out, "  go:      %s\n", runtime.Version())
			fmt.Fprintf(a.Out, "  os/arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
			fmt.Fprintln(a.Out, "  unofficial: by Omri Ariav, not affiliated with X Corp.")
			return nil
		},
	}
}
