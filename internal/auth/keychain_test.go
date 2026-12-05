package auth

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/xerr"
	"github.com/zalando/go-keyring"
)

type fakeSecurity struct {
	mu    sync.Mutex
	calls [][]string
	// reply returns stdout, stderr, exit code for an account.
	reply func(ctx context.Context, account string) ([]byte, []byte, int, error)
}

func (f *fakeSecurity) run(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{name}, args...))
	f.mu.Unlock()
	return f.reply(ctx, args[len(args)-1])
}

func (f *fakeSecurity) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// blockUntilDone behaves like `security` stuck on an approval dialog.
func blockUntilDone(ctx context.Context, _ string) ([]byte, []byte, int, error) {
	<-ctx.Done()
	return nil, nil, -1, ctx.Err()
}

func newFakeKeyring(f *fakeSecurity, timeout time.Duration) *securityKeyring {
	return &securityKeyring{run: f.run, timeout: timeout, writer: &countingKeyring{}}
}

func TestSecurityKeyringValues(t *testing.T) {
	vals := map[string]string{
		"plain":   "AAAA1234-python\n",
		"b64":     "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte("multi\nline é")) + "\n",
		"hex":     "go-keyring-encoded:" + hex.EncodeToString([]byte("hexed value")) + "\n",
		"crlf":    "value\r\n",
		"badb64":  "go-keyring-base64:!!!\n",
		"spaces":  "  padded  \n",
		"nolf":    "no-newline",
		"python1": "1234567890-AbCdEf\n",
	}
	f := &fakeSecurity{reply: func(_ context.Context, acct string) ([]byte, []byte, int, error) {
		switch acct {
		case "missing":
			return nil, []byte("security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\n"), 44, nil
		}
		return []byte(vals[acct]), nil, 0, nil
	}}
	k := newFakeKeyring(f, time.Second)
	want := map[string]string{
		"plain": "AAAA1234-python", "b64": "multi\nline é", "hex": "hexed value", "crlf": "value",
		"spaces": "padded", "nolf": "no-newline", "python1": "1234567890-AbCdEf",
	}
	for acct, w := range want {
		got, err := k.Get(Service, acct)
		if err != nil || got != w {
			t.Errorf("Get(%s) = %q, %v; want %q", acct, got, err, w)
		}
	}
	if _, err := k.Get(Service, "badb64"); err == nil || strings.Contains(err.Error(), "!!!") {
		t.Errorf("bad base64: %v", err)
	}
	if _, err := k.Get(Service, "missing"); !errors.Is(err, keyring.ErrNotFound) {
		t.Errorf("exit 44: %v", err)
	}
	if got := strings.Join(f.calls[0], " "); got != "/usr/bin/security find-generic-password -s x-api -wa "+f.calls[0][5] || f.calls[0][3] != "x-api" {
		t.Errorf("argv = %q", got)
	}
	// Writes go to the writer, not the reader.
	if err := k.Set(Service, "a", "b"); err != nil || k.writer.(*countingKeyring).sets != 1 {
		t.Errorf("Set not delegated: %v", err)
	}
}

func TestSecurityKeyringTimeoutFailsFast(t *testing.T) {
	var canceled sync.WaitGroup
	canceled.Add(1)
	f := &fakeSecurity{reply: func(ctx context.Context, a string) ([]byte, []byte, int, error) {
		defer canceled.Done()
		return blockUntilDone(ctx, a)
	}}
	k := newFakeKeyring(f, 50*time.Millisecond)
	start := time.Now()
	_, err := k.Get(Service, "api_key")
	canceled.Wait() // the runner saw its context end (the real runner kills the child here)
	var te *KeychainUnreadableError
	if !errors.As(err, &te) || !IsKeychainLocked(err) || te.Cause != CauseTimeout || te.Timeout != 50*time.Millisecond {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	// The next key is not attempted: no second dialog.
	if _, err := k.Get(Service, "api_secret"); !IsKeychainLocked(err) || f.n() != 1 {
		t.Fatalf("second read: %v, runner calls %d", err, f.n())
	}
}

func TestSecurityKeyringNoLimit(t *testing.T) {
	f := &fakeSecurity{reply: func(ctx context.Context, _ string) ([]byte, []byte, int, error) {
		if _, ok := ctx.Deadline(); ok {
			return nil, nil, -1, errors.New("unexpected deadline")
		}
		return []byte("v\n"), nil, 0, nil
	}}
	if v, err := newFakeKeyring(f, 0).Get(Service, "k"); err != nil || v != "v" {
		t.Fatalf("Get = %q, %v", v, err)
	}
}

func TestStoreKeychainLocked(t *testing.T) {
	f := &fakeSecurity{reply: blockUntilDone}
	k := newFakeKeyring(f, 30*time.Millisecond)
	env := envFunc(map[string]string{"X_BEARER_TOKEN": "from-env"})
	s, err := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: k, Getenv: env})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Get(KeyAPIKey)
	e, ok := xerr.As(err)
	if !ok || e.ExitCode() != 4 || !IsKeychainLocked(err) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"macOS is waiting for approval", "login keychain", "`XCLI_KEYCHAIN_TIMEOUT=0 xcli auth status`", "\"Always Allow\"", "one per stored credential", "X_API_KEY", "XCLI_CRED_BACKEND=file", "30ms"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("message lacks %q: %s", want, e.Message)
		}
	}
	if e.Details["fix"] != KeychainApprovalFix || e.Details["keychain"] != "locked: approval needed" {
		t.Errorf("details = %v", e.Details)
	}
	// Fail fast for every other key; env still answers.
	for _, key := range []string{KeyAPISecret, KeyAccessToken, KeyOAuth2Token} {
		if _, err := s.Get(key); !IsKeychainLocked(err) {
			t.Errorf("%s: %v", key, err)
		}
	}
	if v, err := s.Get(KeyBearerToken); err != nil || v != "from-env" {
		t.Errorf("env value: %q %v", v, err)
	}
	if f.n() != 1 {
		t.Fatalf("security ran %d times, want 1", f.n())
	}
}

func TestParseKeychainTimeout(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", DefaultKeychainTimeout, true},
		{"0", 0, true},
		{"5", 5 * time.Second, true},
		{"1.5", 1500 * time.Millisecond, true},
		{"-1", 0, false},
		{"abc", 0, false},
	}
	for _, c := range cases {
		got, err := ParseKeychainTimeout(envFunc(map[string]string{"XCLI_KEYCHAIN_TIMEOUT": c.in}))
		if (err == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("%q: %v, %v", c.in, got, err)
		}
		if !c.ok && xerr.ExitCode(err) != 2 {
			t.Errorf("%q: want usage error", c.in)
		}
	}
}

func TestDefaultKeyringSelection(t *testing.T) {
	// Construction only: nothing is run.
	k, err := realDefaultKeyring(envFunc(map[string]string{"XCLI_KEYCHAIN_TIMEOUT": "7"}))
	if err != nil {
		t.Fatal(err)
	}
	sk, isSec := k.(*securityKeyring)
	if runtime.GOOS == "darwin" {
		if !isSec || sk.timeout != 7*time.Second || !sk.watchSignals {
			t.Fatalf("darwin keyring = %T", k)
		}
		if err := defaultProbe(sk); err != nil {
			t.Fatalf("probe: %v", err)
		}
	} else if isSec {
		t.Fatalf("non-darwin got the security reader")
	}
	if _, err := realDefaultKeyring(envFunc(map[string]string{"XCLI_KEYCHAIN_TIMEOUT": "x"})); runtime.GOOS == "darwin" && err == nil {
		t.Fatal("bad timeout accepted")
	}
}

func TestSecurityKeyringSignalCancels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM to self on windows")
	}
	var reraised []os.Signal
	var canceled bool
	f := &fakeSecurity{reply: func(ctx context.Context, a string) ([]byte, []byte, int, error) {
		_, _, c, err := blockUntilDone(ctx, a)
		canceled = errors.Is(err, context.Canceled)
		return nil, nil, c, err
	}}
	k := newFakeKeyring(f, time.Minute)
	k.watchSignals = true
	k.reraise = func(s os.Signal) { reraised = append(reraised, s) }
	k.signalHook = func() {
		// Delivered to our handler only (Notify is active), never the default action.
		p, _ := os.FindProcess(os.Getpid())
		if err := p.Signal(syscall.SIGTERM); err != nil {
			t.Error(err)
		}
	}
	start := time.Now()
	_, err := k.Get(Service, "api_key")
	if err == nil || !strings.Contains(err.Error(), "interrupted") || IsKeychainLocked(err) {
		t.Fatalf("err = %v", err)
	}
	if !canceled || fmt.Sprint(reraised) != fmt.Sprint([]os.Signal{syscall.SIGTERM}) {
		t.Fatalf("canceled=%t reraised=%v", canceled, reraised)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("signal did not cancel the read")
	}
}

// Every person-needed condition and the generic failure, by exit status.
func TestKeychainStatusTable(t *testing.T) {
	alt := []string{"X_API_KEY", "XCLI_CRED_BACKEND=file"}
	cases := []struct {
		name     string
		code     int
		stderr   string
		locked   bool   // IsKeychainLocked
		state    string // Details["keychain"]
		fix      string
		contains []string
	}{
		{"dark wake, empty stderr", 24, "", true, "unavailable: no UI possible (screen locked or display asleep)", KeychainApprovalFix,
			[]string{"no UI is possible (the screen is locked or the display is asleep)", "status 24, errSecInDarkWake]", "unlock the Mac, then run `XCLI_KEYCHAIN_TIMEOUT=0 xcli auth status`", "\"Always Allow\""}},
		{"no session", 36, "security: SecKeychainSearchCopyNext: User interaction is not allowed.\nmore", true, "unavailable: no interactive session", KeychainApprovalFix,
			[]string{"no interactive session", "SSH", "status 36, errSecInteractionNotAllowed: security: SecKeychainSearchCopyNext: User interaction is not allowed.]", "logged-in desktop session", "\"Always Allow\""}},
		{"auth failed", 51, "", true, "denied: access refused or dialog dismissed", KeychainApprovalFix,
			[]string{"denied or the approval dialog was dismissed", "status 51, errSecAuthFailed]", "\"Always Allow\""}},
		{"user canceled", 128, "security: User canceled the operation.", true, "denied: access refused or dialog dismissed", KeychainApprovalFix,
			[]string{"dismissed", "status 128, errSecUserCanceled: security: User canceled the operation.]"}},
		{"other status", 99, "", false, "error: /usr/bin/security exited with status 99", KeyringBypassFix,
			[]string{"exited with status 99", "may exist but cannot be read; do not re-enter it", "To bypass the keyring"}},
		{"other status with stderr", 2, "security: weird failure", false, "error: /usr/bin/security exited with status 2 (security: weird failure)", KeyringBypassFix,
			[]string{"status 2 (security: weird failure)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeSecurity{reply: func(context.Context, string) ([]byte, []byte, int, error) {
				return nil, []byte(c.stderr), c.code, nil
			}}
			s, err := NewStoreWith(StoreOptions{Backend: "keyring", Home: t.TempDir(), Keyring: newFakeKeyring(f, time.Second), Getenv: envFunc(nil)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Get(KeyAPIKey)
			e, ok := xerr.As(err)
			if !ok || e.ExitCode() != 4 || !IsKeyringUnreadable(err) || IsKeychainLocked(err) != c.locked {
				t.Fatalf("err = %v (locked=%t)", err, IsKeychainLocked(err))
			}
			if e.Details["keychain"] != c.state || e.Details["fix"] != c.fix {
				t.Errorf("details = %v", e.Details)
			}
			for _, w := range append(c.contains, alt...) {
				if !strings.Contains(e.Message, w) {
					t.Errorf("message lacks %q:\n%s", w, e.Message)
				}
			}
			if strings.Contains(e.Message, "more") {
				t.Errorf("only the first stderr line belongs in the message")
			}
			// One attempt per process.
			if _, err := s.Get(KeyAccessToken); !IsKeyringUnreadable(err) || f.n() != 1 {
				t.Errorf("second key: %v, runs %d", err, f.n())
			}
			t.Logf("message: %s", e.Message)
		})
	}
}

func TestKeychainNotFoundVariants(t *testing.T) {
	for _, c := range []struct {
		code   int
		stderr string
	}{{44, ""}, {44, "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain."}, {1, "The specified item could not be found in the keychain."}} {
		f := &fakeSecurity{reply: func(context.Context, string) ([]byte, []byte, int, error) { return nil, []byte(c.stderr), c.code, nil }}
		k := newFakeKeyring(f, time.Second)
		if _, err := k.Get(Service, "a"); !errors.Is(err, keyring.ErrNotFound) {
			t.Errorf("code %d: %v", c.code, err)
		}
		if _, err := k.Get(Service, "b"); !errors.Is(err, keyring.ErrNotFound) || f.n() != 2 {
			t.Errorf("not-found must not fail fast: %v", err)
		}
	}
}
