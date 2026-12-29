package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/apptest"
	"github.com/omriariav/xcli/internal/client"
	"github.com/omriariav/xcli/internal/xapi"
)

var outputCommands = map[string][]string{
	"raw":    {"api", "GET", "/2/users/me"},
	"binary": {"call", "chatMediaDownload", "--id", "1", "--media-hash-key", "k"},
}

// Pass the first byte through to the real file, then simulate a full disk.
type fullDisk struct{ dst io.Writer }

func (d fullDisk) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := d.dst.Write(p[:1])
	if err != nil {
		return n, err
	}
	return n, syscall.ENOSPC
}

type fullDiskRequester struct{ xapi.Requester }

func (c fullDiskRequester) Do(ctx context.Context, req *xapi.Request) (*xapi.Response, error) {
	req.Sink = fullDisk{req.Sink}
	return c.Requester.Do(ctx, req)
}

func TestOutputRequestFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
	}{
		{"offline", 7},
		{"http-error", 5},
		{"truncated", 7},
		{"disk-full", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.name == "http-error" {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if tc.name == "truncated" {
					w.Header().Set("Content-Length", "100")
				}
				fmt.Fprint(w, "partial")
			}))
			defer srv.Close()
			if tc.name == "offline" {
				srv.Close()
			}
			e.d.newClient = func(*app.App) (xapi.Requester, error) {
				c := client.New(e.store, client.WithBaseURL(srv.URL),
					client.WithSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() }))
				if tc.name == "disk-full" {
					return fullDiskRequester{c}, nil
				}
				return c, nil
			}
			for _, key := range []string{"api_key", "api_secret", "access_token", "access_token_secret"} {
				if err := e.store.Set(key, "fake-"+key); err != nil {
					t.Fatal(err)
				}
			}
			for name, args := range outputCommands {
				for _, exists := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/existing=%t", name, exists), func(t *testing.T) {
						dir := t.TempDir()
						target := filepath.Join(dir, "out")
						if exists {
							writeOutputFixture(t, target)
						}
						writeOutputFixture(t, target+".part")
						r := e.run("", append(args, "--output", target)...)
						if r.code != tc.code || r.out != "" {
							t.Fatalf("exit %d, stdout %q, stderr %s", r.code, r.out, r.errOut)
						}
						r.errJSON(t)
						if tc.name == "disk-full" && !strings.Contains(r.errOut, syscall.ENOSPC.Error()) {
							t.Errorf("expected the write error, got %s", r.errOut)
						}
						checkOutputFiles(t, dir, exists)
					})
				}
			}
		})
	}
}

func writeOutputFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func checkOutputFiles(t *testing.T, dir string, exists bool) {
	t.Helper()
	want := []string{"out.part"}
	if exists {
		want = []string{"out", "out.part"}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name())
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("files after failure = %v, want %v", names, want)
	}
	for _, name := range want {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != "original" {
			t.Errorf("%s after failure = %q, %v", name, b, err)
		}
	}
}

func TestOutputSuccess(t *testing.T) {
	for name, args := range outputCommands {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			dir := t.TempDir()
			target := filepath.Join(dir, "out")
			writeOutputFixture(t, target+".part")
			for _, exists := range []bool{false, true} {
				if exists {
					if err := os.Chmod(target, 0o640); err != nil {
						t.Fatal(err)
					}
				}
				body := fmt.Sprintf("new-%t", exists)
				e.fake.PushJSON(201, body)
				r := e.run("", append(args, "--output", target)...)
				if r.code != 0 {
					t.Fatal(r.errOut)
				}
				want := map[string]any{"output": target, "status": float64(201)}
				if name == "binary" {
					want["bytes"] = float64(len(body))
					want["content_type"] = "application/json"
				}
				if got := r.json(t); !reflect.DeepEqual(got, want) {
					t.Errorf("summary = %v, want %v", got, want)
				}
				if b, err := os.ReadFile(target); err != nil || string(b) != body {
					t.Fatalf("file = %q, %v", b, err)
				}
				mode := os.FileMode(0o600)
				if exists && name == "raw" {
					mode = 0o640
				}
				if info, err := os.Stat(target); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != mode {
					t.Errorf("file info = %v, %v, want mode %o", info, err, mode)
				}
				if b, err := os.ReadFile(target + ".part"); err != nil || string(b) != "original" {
					t.Errorf("unrelated .part = %q, %v", b, err)
				}
			}
			e.fake.PushJSON(200, "body")
			if r := e.run("", append(args, "--output", "-")...); r.code != 0 || r.out != "body" {
				t.Errorf("stdout = %+v", r)
			}
		})
	}
}

// Simulate cancellation after the last write, before the sender returns.
type cancelOutputRequester struct {
	xapi.Requester
	cancel context.CancelFunc
}

func (c cancelOutputRequester) Do(ctx context.Context, req *xapi.Request) (*xapi.Response, error) {
	resp, err := c.Requester.Do(ctx, req)
	c.cancel()
	return resp, err
}

func TestOutputCanceled(t *testing.T) {
	for name, args := range outputCommands {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.fake.PushJSON(200, "complete")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.d.newClient = func(*app.App) (xapi.Requester, error) {
				return cancelOutputRequester{e.fake, cancel}, nil
			}
			dir := t.TempDir()
			target := filepath.Join(dir, "out")
			writeOutputFixture(t, target)
			writeOutputFixture(t, target+".part")
			var out, stderr bytes.Buffer
			code := run(ctx, e.d, append(args, "--output", target), strings.NewReader(""), &out, &stderr)
			if code != 7 || out.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %s", code, out.String(), stderr.String())
			}
			checkOutputFiles(t, dir, true)
		})
	}
}

func TestOutputSymlink(t *testing.T) {
	for name, args := range outputCommands {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			dir := t.TempDir()
			dst, link := filepath.Join(dir, "data"), filepath.Join(dir, "link")
			if err := os.Symlink(dst, link); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlinks unavailable: %v", err)
				}
				t.Fatal(err)
			}
			for _, exists := range []bool{false, true} {
				if exists {
					writeOutputFixture(t, dst)
				}
				r := e.run("", append(args, "--output", link)...)
				if r.code != 2 || e.fake.Calls() != 0 {
					t.Fatalf("symlink: %+v, requests %d", r, e.fake.Calls())
				}
				if !strings.Contains(r.errOut, "symbolic link") || !strings.Contains(r.errOut, "real path") {
					t.Errorf("missing link guidance: %s", r.errOut)
				}
				if got, err := os.Readlink(link); err != nil || got != dst {
					t.Fatalf("link changed: %q, %v", got, err)
				}
				b, err := os.ReadFile(dst)
				if exists && (err != nil || string(b) != "original") || !exists && !os.IsNotExist(err) {
					t.Fatalf("symlink target changed: %q, %v", b, err)
				}
			}
		})
	}
}

func TestOutputGates(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "out")
	writeOutputFixture(t, dst)
	writeOutputFixture(t, dst+".part")
	for name, args := range outputCommands {
		want := 2
		if name == "binary" {
			want = 1
		}
		if r := e.run("", append(args, "--output", dir)...); r.code != want {
			t.Fatalf("%s directory: %+v", name, r)
		}
		cmd := append(args, "--output", dst)
		for _, preview := range [][]string{append([]string{"preview"}, cmd...), append(cmd, "--dry-run")} {
			r := e.run("", preview...)
			if r.code != 0 || r.json(t)["dry_run"] != true {
				t.Fatalf("%s preview: %+v", name, r)
			}
		}
	}
	if r := e.run("", "api", "POST", "/2/tweets", "--output", dst); r.code != 3 {
		t.Fatalf("confirmation: %+v", r)
	}
	if e.fake.Calls() != 0 {
		t.Fatalf("sent %d requests", e.fake.Calls())
	}
	checkOutputFiles(t, dir, true)
}

func TestOutputRequiresSuccessfulResponse(t *testing.T) {
	for name, args := range outputCommands {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			dir := t.TempDir()
			target := filepath.Join(dir, "out")
			writeOutputFixture(t, target)
			writeOutputFixture(t, target+".part")
			e.fake.PushJSON(302, "redirect")
			e.fake.Push(apptest.Reply{})
			for _, code := range []int{5, 7} {
				r := e.run("", append(args, "--output", target)...)
				if r.code != code || r.out != "" {
					t.Errorf("want exit %d and no summary, got %+v", code, r)
				}
				checkOutputFiles(t, dir, true)
			}
		})
	}
}
