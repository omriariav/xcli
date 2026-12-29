//go:build darwin || linux

package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOutputRefusesUserLinkToDevice(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	for name, args := range outputCommands {
		r := e.run("", append(args, "--output", link)...)
		if r.code != 2 || e.fake.Calls() != 0 || !strings.Contains(r.errOut, "symbolic link") {
			t.Fatalf("%s: %+v, requests %d", name, r, e.fake.Calls())
		}
	}
}

// Run the CLI with real descriptors so /dev/stdout and process substitution
// exercise the platform's descriptor aliases, including symlinks on Linux.
func TestOutputStreams(t *testing.T) {
	const body = "payload"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		fmt.Fprint(w, body)
	}))
	defer server.Close()
	bin := buildBinary(t)
	env := append(binaryEnv(t), "XCLI_BASE_URL="+server.URL,
		"X_API_KEY=fake", "X_API_SECRET=fake", "X_ACCESS_TOKEN=fake", "X_ACCESS_TOKEN_SECRET=fake")
	for name, args := range outputCommands {
		for _, dest := range []string{"/dev/null", "/dev/stdout", "/dev/fd/3", "fifo"} {
			t.Run(name+"/"+filepath.Base(dest), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				c := exec.CommandContext(ctx, bin, append(args, "--output", dest)...)
				c.Env, c.Dir = env, t.TempDir()
				var reader, writer *os.File
				var err error
				switch dest {
				case "fifo":
					path := filepath.Join(c.Dir, dest)
					if err := syscall.Mkfifo(path, 0o600); err != nil {
						t.Fatal(err)
					}
					reader, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				case "/dev/fd/3":
					reader, writer, err = os.Pipe()
					c.ExtraFiles = []*os.File{writer}
				}
				if err != nil {
					t.Fatal(err)
				}
				if reader != nil {
					defer reader.Close()
				}
				out, err := c.CombinedOutput()
				if writer != nil {
					writer.Close()
				}
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				if reader != nil {
					b, err := io.ReadAll(reader)
					if err != nil || string(b) != body {
						t.Fatalf("stream = %q, %v", b, err)
					}
				}
				summary := string(out)
				if dest == "/dev/stdout" {
					var ok bool
					if summary, ok = strings.CutPrefix(summary, body); !ok {
						t.Fatalf("missing body before summary: %s", out)
					}
				}
				var got map[string]any
				if err := json.Unmarshal([]byte(summary), &got); err != nil || got["output"] != dest || got["status"] != float64(200) {
					t.Fatalf("bad summary: %s", summary)
				}
				if name == "binary" && (got["bytes"] != float64(len(body)) || got["content_type"] != "application/octet-stream") {
					t.Fatalf("bad binary summary: %s", summary)
				}
			})
		}
	}
}
