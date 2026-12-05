package cmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xerr"
	"github.com/spf13/cobra"
)

// maxSpecBytes bounds a downloaded spec.
const maxSpecBytes = 64 << 20

func newSpecCommand(a *app.App, d deps) *cobra.Command {
	c := &cobra.Command{
		Use:   "spec",
		Short: "Show, update or diff the OpenAPI spec xcli is generated from",
		Args:  groupArgs,
		RunE:  groupHelp,
	}
	c.AddCommand(&cobra.Command{
		Use:   "version",
		Short: "Print the active spec's version and source, and the embedded version",
		Args:  noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			reg, err := a.Registry()
			if err != nil {
				return err
			}
			emb, err := spec.Embedded()
			if err != nil {
				return err
			}
			out := map[string]any{
				"version":          reg.Version(),
				"source":           reg.Source(),
				"operations":       len(reg.Operations()),
				"embedded_version": emb.Version(),
				"user_spec":        spec.UserSpecPath(),
			}
			if a.Opts.JSON {
				return printer.JSON(a.Out, out)
			}
			fmt.Fprintf(a.Out, "spec %s (%s, %d operations); embedded %s\n", reg.Version(), reg.Source(), len(reg.Operations()), emb.Version())
			return nil
		},
	})
	c.AddCommand(&cobra.Command{
		Use:   "update",
		Short: "Download the current spec from X into $XCLI_HOME/spec/ (used instead of the embedded copy)",
		Args:  noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return specUpdate(c.Context(), a, d)
		},
	})
	c.AddCommand(&cobra.Command{
		Use:   "diff [FILE]",
		Short: "Compare a spec (FILE, else the active one) with the embedded snapshot",
		Args: func(c *cobra.Command, args []string) error {
			if len(args) > 1 {
				return xerr.Usagef("spec diff takes at most one FILE")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			emb, err := spec.Embedded()
			if err != nil {
				return err
			}
			var other *spec.Registry
			if len(args) == 1 {
				other, err = spec.LoadFile(args[0])
			} else {
				other, err = a.Registry()
			}
			if err != nil {
				return err
			}
			return printer.JSON(a.Out, diffRegistries(emb, other))
		},
	})
	return c
}

func specUpdate(ctx context.Context, a *app.App, d deps) error {
	dest := spec.UserSpecPath()
	if a.Opts.DryRun {
		return printer.JSON(a.Out, map[string]any{"dry_run": true, "method": "GET", "url": d.specURL, "destination": dest})
	}
	hc := d.httpClient
	if hc == nil {
		hc = &http.Client{}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.specURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "xcli/"+Version)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return xerr.Networkf(err, "download spec")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &xerr.Error{Kind: xerr.KindAPI, Status: resp.StatusCode, Method: "GET", Path: d.specURL, Message: fmt.Sprintf("download spec: HTTP %d", resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSpecBytes+1))
	if err != nil {
		return xerr.Networkf(err, "download spec")
	}
	if len(raw) > maxSpecBytes {
		return xerr.Usagef("downloaded spec is larger than %d bytes", maxSpecBytes)
	}
	data, err := spec.Normalize(raw)
	if err != nil {
		return &xerr.Error{Kind: xerr.KindAPI, Message: "downloaded spec is not JSON: " + err.Error(), Err: err}
	}
	next, err := spec.Parse(data, dest)
	if err != nil {
		return &xerr.Error{Kind: xerr.KindAPI, Message: "downloaded spec does not parse: " + err.Error(), Err: err}
	}
	gz, err := spec.Compress(data)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(dest, gz); err != nil {
		return err
	}
	prev, err := spec.Embedded()
	if err != nil {
		return err
	}
	diff := diffRegistries(prev, next)
	return printer.JSON(a.Out, map[string]any{
		"updated":          true,
		"path":             dest,
		"version":          next.Version(),
		"embedded_version": prev.Version(),
		"operations":       len(next.Operations()),
		"added":            diff.Added,
		"removed":          diff.Removed,
		"changed":          len(diff.Changed),
	})
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".spec-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

type specRef struct {
	Version    string `json:"version"`
	Source     string `json:"source"`
	Operations int    `json:"operations"`
}

type opChange struct {
	ID      string   `json:"id"`
	Changes []string `json:"changes"`
}

type specDiff struct {
	From    specRef    `json:"from"`
	To      specRef    `json:"to"`
	Added   []string   `json:"added"`
	Removed []string   `json:"removed"`
	Changed []opChange `json:"changed"`
}

func diffRegistries(from, to *spec.Registry) specDiff {
	d := specDiff{
		From:    specRef{from.Version(), from.Source(), len(from.Operations())},
		To:      specRef{to.Version(), to.Source(), len(to.Operations())},
		Added:   []string{},
		Removed: []string{},
		Changed: []opChange{},
	}
	a := map[string]*spec.Operation{}
	for _, op := range from.Operations() {
		a[op.ID] = op
	}
	b := map[string]*spec.Operation{}
	for _, op := range to.Operations() {
		b[op.ID] = op
	}
	for id := range b {
		if a[id] == nil {
			d.Added = append(d.Added, id)
		}
	}
	for id, x := range a {
		y := b[id]
		if y == nil {
			d.Removed = append(d.Removed, id)
			continue
		}
		if ch := opChanges(x, y); len(ch) > 0 {
			d.Changed = append(d.Changed, opChange{ID: id, Changes: ch})
		}
	}
	sort.Strings(d.Added)
	sort.Strings(d.Removed)
	sort.Slice(d.Changed, func(i, j int) bool { return d.Changed[i].ID < d.Changed[j].ID })
	return d
}

func opChanges(x, y *spec.Operation) []string {
	var ch []string
	if x.Method != y.Method || x.Path != y.Path {
		ch = append(ch, fmt.Sprintf("endpoint %s %s -> %s %s", x.Method, x.Path, y.Method, y.Path))
	}
	if !reflect.DeepEqual(x.Schemes, y.Schemes) {
		ch = append(ch, fmt.Sprintf("schemes %v -> %v", x.Schemes, y.Schemes))
	}
	if !reflect.DeepEqual(x.Scopes, y.Scopes) {
		ch = append(ch, fmt.Sprintf("scopes %v -> %v", x.Scopes, y.Scopes))
	}
	px := map[string]spec.Param{}
	for _, p := range x.Params {
		px[p.In+":"+p.Name] = p
	}
	py := map[string]spec.Param{}
	for _, p := range y.Params {
		py[p.In+":"+p.Name] = p
	}
	var keys []string
	for k := range px {
		keys = append(keys, k)
	}
	for k := range py {
		if _, ok := px[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		p, inX := px[k]
		q, inY := py[k]
		switch {
		case !inX:
			ch = append(ch, "param added "+k)
		case !inY:
			ch = append(ch, "param removed "+k)
		case !reflect.DeepEqual(p, q):
			ch = append(ch, "param changed "+k)
		}
	}
	switch {
	case (x.Body == nil) != (y.Body == nil):
		ch = append(ch, "body added or removed")
	case x.Body != nil && !reflect.DeepEqual(*x.Body, *y.Body):
		ch = append(ch, "body changed")
	}
	return ch
}
