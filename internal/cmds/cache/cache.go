// Package cache holds `xcli cache stats` and `xcli cache clear`, which
// inspect and empty the local post cache (internal/postcache). Both are
// local only: no credentials, no network.
package cache

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// What one `xcli read` cost, as measured. ONE measurement, taken from
// `xcli balance` differences on the date below (the balance moves in whole
// cents, so it is approximate), and documented in README.md, section
// "Cost". X's pricing page (https://docs.x.com/x-api/getting-started/pricing,
// read 2026-12-20) lists $0.005 per post and $0.010 per user returned, so a
// read of a post with its author is at least $0.015; $0.019 is the measured
// average, which includes referenced posts and their authors. Prices change,
// so never present it as a price: the wording is always "measured" and
// "estimated".
//
// The estimate multiplies saved reads, not all hits: X bills a post once per
// UTC day, so a cache hit on the day the post was last charged saves nothing.
const (
	readMeasuredUSD = 0.019
	readMeasuredOn  = "2026-12-20"
	savedNote       = "Estimate: saved reads x about $0.019 per read (one measurement from balance differences on 2026-12-20). A saved read is a cache hit on a later UTC day than the post was last charged; X bills a post only once per UTC day, so same-day repeats would have cost nothing anyway and are not counted. Prices change; compare `xcli balance` before and after."
)

// Commands returns the cache command.
func Commands(a *app.App) []*cobra.Command {
	c := &cobra.Command{
		Use:   "cache",
		Short: "Inspect or clear the local post cache (no network)",
		Long: `The post cache keeps posts already fetched by read (and listed by bookmarks,
timeline, mentions, likes and search) under $XCLI_HOME/cache, so a later
read of the same post needs no request. X bills a post once per UTC day, so
on the day a post was fetched a cached read saves time, not money; from the
next UTC day until the copy expires it saves the charge. See xcli read --help.

  xcli cache stats            entries, size, hits, misses, estimated savings
  xcli cache clear            remove every cached post and the counters
  xcli cache clear --expired  remove only expired entries

Environment: XCLI_CACHE=off turns the cache off; XCLI_CACHE_TTL sets how
long a post is served (default 7d; e.g. 72h or 3d); XCLI_CACHE_MAX_ENTRIES
bounds the number of posts kept (default 5000, least recently used go
first). An invalid XCLI_CACHE_TTL or XCLI_CACHE_MAX_ENTRIES prints one
warning: reads and lists then run without the cache, and these commands
use the default. The cache belongs to the machine user, not to one X
account: run xcli cache clear after switching accounts. Neither command
needs credentials or the network.`,
		Annotations: map[string]string{app.PreviewAnnotation: "false"},
		Args:        cobra.ArbitraryArgs,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return xerr.Usagef("unknown cache command %q: use xcli cache stats or xcli cache clear", args[0])
			}
			return c.Help()
		},
	}
	c.AddCommand(newStats(a), newClear(a))
	return []*cobra.Command{c}
}

func noArgs(c *cobra.Command, args []string) error {
	if len(args) > 0 {
		return xerr.Usagef("%s takes no arguments, got %q", c.CommandPath(), strings.Join(args, " "))
	}
	return nil
}

// statsOut is the --json output of `cache stats`.
type statsOut struct {
	Path              string         `json:"path"`
	Enabled           bool           `json:"enabled"`
	Entries           int            `json:"entries"`
	Bytes             int64          `json:"bytes"`
	ByShape           map[string]int `json:"by_shape"`
	Expired           int            `json:"expired"`
	Unreadable        int            `json:"unreadable,omitempty"`
	OldestFetchedAt   string         `json:"oldest_fetched_at,omitempty"`
	NewestFetchedAt   string         `json:"newest_fetched_at,omitempty"`
	ReadHits          int64          `json:"read_hits"`
	SavedReads        int64          `json:"saved_reads"`
	ReadMisses        int64          `json:"read_misses"`
	Writes            int64          `json:"writes"`
	Since             string         `json:"since,omitempty"`
	TTL               string         `json:"ttl"`
	MaxEntries        int            `json:"max_entries"`
	EstimatedSavedUSD float64        `json:"estimated_saved_usd"`
	ReadMeasuredUSD   float64        `json:"read_measured_usd"`
	MeasuredOn        string         `json:"measured_on"`
	Note              string         `json:"note"`
}

func newStats(a *app.App) *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Entries, size, hits and misses of the local post cache, and the estimated savings",
		Long: `Print the local post cache: where it is, how many posts it holds (by shape:
"read" from xcli read, "list" from the list commands), their total size,
the oldest and newest fetch time, read hits and misses since the counters
started, the lifetime (XCLI_CACHE_TTL) and bound (XCLI_CACHE_MAX_ENTRIES)
in effect, and the savings.

X bills a post once per UTC day, so a hit on the day the post was last
charged saves nothing. saved_reads counts only the hits on a later UTC day
(at most one per post per day), and estimated_saved_usd is saved_reads x
about $0.019, the cost of one read as measured once from balance
differences on 2026-12-20 (an estimate, not a price). read_hits counts
every hit. Markdown by default, JSON with --json. No credentials or
network needed.`,
		Example:     "  xcli cache stats\n  xcli cache stats --json",
		Args:        noArgs,
		Annotations: map[string]string{app.PreviewAnnotation: "false"},
		RunE: func(c *cobra.Command, _ []string) error {
			pc := a.PostCacheAdmin()
			sum, err := pc.Summarize()
			if err != nil {
				return &xerr.Error{Kind: xerr.KindError, Message: "reading the post cache: " + err.Error(), Err: err}
			}
			st := pc.ReadStats()
			set := pc.Settings()
			out := statsOut{
				Path:              pc.Dir(),
				Enabled:           set.Enabled,
				Entries:           sum.Entries,
				Bytes:             sum.Bytes,
				ByShape:           map[string]int{postcache.ShapeRead: sum.ByShape[postcache.ShapeRead], postcache.ShapeList: sum.ByShape[postcache.ShapeList]},
				Expired:           sum.Expired,
				Unreadable:        sum.Unreadable,
				ReadHits:          st.ReadHits,
				SavedReads:        st.SavedReads,
				ReadMisses:        st.ReadMisses,
				Writes:            st.Writes,
				Since:             st.Since,
				TTL:               postcache.FormatTTL(set.TTL),
				MaxEntries:        set.MaxEntries,
				EstimatedSavedUSD: math.Round(float64(st.SavedReads)*readMeasuredUSD*1000) / 1000,
				ReadMeasuredUSD:   readMeasuredUSD,
				MeasuredOn:        readMeasuredOn,
				Note:              savedNote,
			}
			if !sum.Oldest.IsZero() {
				out.OldestFetchedAt = sum.Oldest.Format(time.RFC3339)
				out.NewestFetchedAt = sum.Newest.Format(time.RFC3339)
			}
			if a.Opts.JSON {
				return printer.JSON(a.Out, out)
			}
			_, err = io.WriteString(a.Out, statsMarkdown(out))
			return err
		},
	}
}

func statsMarkdown(s statsOut) string {
	var b strings.Builder
	b.WriteString("# Post cache\n\n")
	fmt.Fprintf(&b, "- **Path:** %s\n", s.Path)
	if !s.Enabled {
		b.WriteString("- **Off:** XCLI_CACHE=off, so nothing is looked up or written\n")
	}
	fmt.Fprintf(&b, "- **Entries:** %d (%s) · read %d, list %d · expired %d", s.Entries, size(s.Bytes), s.ByShape[postcache.ShapeRead], s.ByShape[postcache.ShapeList], s.Expired)
	if s.Unreadable > 0 {
		fmt.Fprintf(&b, " · unreadable %d", s.Unreadable)
	}
	b.WriteString("\n")
	if s.OldestFetchedAt != "" {
		fmt.Fprintf(&b, "- **Fetched:** oldest %s, newest %s\n", s.OldestFetchedAt, s.NewestFetchedAt)
	}
	since := ""
	if s.Since != "" {
		since = " since " + s.Since
	}
	fmt.Fprintf(&b, "- **Reads:** %d hits (%d on a later UTC day than the post's last charge), %d misses%s · %d writes\n", s.ReadHits, s.SavedReads, s.ReadMisses, since, s.Writes)
	fmt.Fprintf(&b, "- **Lifetime:** %s · **Bound:** %d entries\n", s.TTL, s.MaxEntries)
	fmt.Fprintf(&b, "- **Estimated saved:** $%.3f (%d saved reads x $%.3f, measured %s)\n", s.EstimatedSavedUSD, s.SavedReads, s.ReadMeasuredUSD, s.MeasuredOn)
	b.WriteString("\n_" + s.Note + "_\n")
	return b.String()
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

func newClear(a *app.App) *cobra.Command {
	var expired bool
	c := &cobra.Command{
		Use:   "clear",
		Short: "Remove every cached post (or only expired ones with --expired)",
		Long: `Remove every entry of the local post cache and its counters, and print how
many entries were removed. --expired removes only expired (and unreadable)
entries and keeps the counters. Nothing on X changes and nothing here is
irreplaceable (the next read fetches the post again), so no --yes is
needed. With --dry-run it only counts. No credentials or network needed.`,
		Example:     "  xcli cache clear\n  xcli cache clear --expired",
		Args:        noArgs,
		Annotations: map[string]string{app.PreviewAnnotation: "false"},
		RunE: func(c *cobra.Command, _ []string) error {
			pc := a.PostCacheAdmin()
			dry := a.Opts.DryRun
			n, err := pc.Clear(expired, dry)
			if err != nil {
				return &xerr.Error{Kind: xerr.KindError, Message: fmt.Sprintf("clearing the post cache (%d removed before the failure): %v", n, err), Err: err}
			}
			if a.Opts.JSON {
				out := map[string]any{"removed": n, "expired_only": expired}
				if dry {
					out = map[string]any{"dry_run": true, "would_remove": n, "expired_only": expired}
				}
				return printer.JSON(a.Out, out)
			}
			what := "cached post"
			if expired {
				what = "expired cached post"
			}
			if n != 1 {
				what += "s"
			}
			msg := fmt.Sprintf("Removed %d %s.\n", n, what)
			if dry {
				msg = fmt.Sprintf("Dry run: would remove %d %s.\n", n, what)
			}
			_, err = io.WriteString(a.Out, msg)
			return err
		},
	}
	c.Flags().BoolVar(&expired, "expired", false, "remove only expired entries; keep the rest and the counters")
	return c
}
