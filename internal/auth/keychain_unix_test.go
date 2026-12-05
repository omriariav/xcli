//go:build unix

package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The real runner kills its child when the context ends. It runs /bin/sh
// (never /usr/bin/security).
func TestExecRunnerKillsChildOnTimeout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, code, err := execRunner(ctx, "/bin/sh", "-c", `echo $$ > "$0"; exec sleep 30`, pidFile)
	if !errors.Is(err, context.DeadlineExceeded) || code != -1 {
		t.Fatalf("err = %v code = %d", err, code)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 {
		t.Fatalf("pid %q", b)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("child %d still alive (kill 0 = %v)", pid, err)
	}
}

func TestExecRunnerExitCode(t *testing.T) {
	out, _, code, err := execRunner(context.Background(), "/bin/sh", "-c", "printf 'v\\n'; exit 44")
	if err != nil || code != 44 || string(out) != "v\n" {
		t.Fatalf("out=%q code=%d err=%v", out, code, err)
	}
}
