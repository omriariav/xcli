package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// WriteAPIOutput handles --output on the raw api command, even when its
// path matches a binary operation. Only generated commands report bytes.
func (a *App) WriteAPIOutput(ctx context.Context, op *spec.Operation, req *xapi.Request, output string) error {
	return a.runOutput(ctx, op, req, output, false)
}

func (a *App) runOutput(ctx context.Context, op *spec.Operation, req *xapi.Request, output string, binary bool) error {
	// Let Send produce previews and confirmation errors before any file I/O.
	if a.Blocked(req.Method) {
		_, err := a.Send(ctx, op, req)
		return err
	}
	if output == "-" {
		req.Sink = a.out()
		_, err := a.Send(ctx, op, req)
		return err
	}
	if a.Previewing() {
		return PreviewRefusal("writes an --output file")
	}

	dir, _ := filepath.Split(output)
	info, err := os.Lstat(output)
	if err != nil && !os.IsNotExist(err) {
		return xerr.Usagef("cannot write %s: %v", output, err)
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		// Standard streams and process substitution use descriptor aliases
		// that may themselves be links. Never write through one to a file.
		if output == "/dev/stdout" || output == "/dev/stderr" || dir == "/dev/fd/" {
			if target, err := os.Stat(output); err == nil && outputStream(target) {
				return a.writeStreamOutput(ctx, op, req, output, binary)
			}
		}
		return xerr.Usagef("cannot write %s: target is a symbolic link, give the real path instead", output)
	}
	if outputStream(info) {
		return a.writeStreamOutput(ctx, op, req, output, binary)
	}
	if info != nil && !info.Mode().IsRegular() {
		if binary && info.IsDir() {
			// Binary downloads report a directory collision as a rename error (exit 1).
			return fmt.Errorf("cannot replace directory %s with a file", output)
		}
		return xerr.Usagef("cannot write %s: --output requires a regular file, pipe or character device", output)
	}

	// Raw requests previously opened the existing file for writing. Check
	// that permission before sending, since rename only checks the directory.
	if !binary && info != nil {
		dst, err := os.OpenFile(output, os.O_WRONLY, 0)
		if err != nil {
			return xerr.Usagef("cannot write %s: %v", output, err)
		}
		if err := dst.Close(); err != nil {
			return err
		}
	}

	// Keep the temporary file on the same filesystem as the destination.
	// Split preserves symlink/.. components, and a bare name belongs in ".".
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, ".xcli-output-*")
	if err != nil {
		return xerr.Usagef("cannot write %s: %v", output, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()

	out, err := a.sendOutput(ctx, op, req, output, binary, f)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}

	if !binary && info != nil {
		// Only raw --output retained the original file's permissions.
		if err := f.Chmod(info.Mode().Perm()); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return xerr.Networkf(err, "download canceled")
	}
	if err := os.Rename(f.Name(), output); err != nil {
		return err
	}
	committed = true
	return printer.JSON(a.out(), out)
}

func outputStream(info os.FileInfo) bool {
	return info != nil && info.Mode()&(os.ModeNamedPipe|os.ModeCharDevice) != 0
}

// Pipes and character devices must be written directly, never renamed over.
func (a *App) writeStreamOutput(ctx context.Context, op *spec.Operation, req *xapi.Request, output string, binary bool) error {
	f, err := os.OpenFile(output, os.O_WRONLY, 0)
	if err != nil {
		return xerr.Usagef("cannot write %s: %v", output, err)
	}
	// Check the opened descriptor in case the path changed after Lstat.
	if info, err := f.Stat(); err != nil || !outputStream(info) {
		_ = f.Close()
		return xerr.Usagef("cannot write %s: expected a pipe or character device", output)
	}
	out, err := a.sendOutput(ctx, op, req, output, binary, f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return printer.JSON(a.out(), out)
}

func (a *App) sendOutput(ctx context.Context, op *spec.Operation, req *xapi.Request, output string, binary bool, f *os.File) (map[string]any, error) {
	req.Sink = f
	cw := &countWriter{f: f}
	if binary {
		req.Sink = cw
	}
	resp, err := a.Send(ctx, op, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, xerr.Networkf(nil, "missing response")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, &xerr.Error{Kind: xerr.KindAPI, Status: resp.Status, Message: fmt.Sprintf("unexpected HTTP status %d", resp.Status)}
	}
	out := map[string]any{"output": output, "status": resp.Status}
	if binary {
		out["bytes"] = cw.n
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			out["content_type"] = ct
		}
	}
	return out, nil
}

type countWriter struct {
	f *os.File
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.f.Write(p)
	c.n += int64(n)
	return n, err
}
