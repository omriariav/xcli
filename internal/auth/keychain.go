package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/omriariav/xcli/internal/xerr"
	"github.com/zalando/go-keyring"
)

// DefaultKeychainTimeout bounds one macOS keychain read.
const DefaultKeychainTimeout = 30 * time.Second

// securityPath is the macOS keychain tool go-keyring also uses.
const securityPath = "/usr/bin/security"

// securityExitNotFound is errSecItemNotFound as `security` reports it.
const securityExitNotFound = 44

// Prefixes go-keyring puts on values it writes (keyring_darwin.go).
const (
	goKeyringHexPrefix    = "go-keyring-encoded:"
	goKeyringBase64Prefix = "go-keyring-base64:"
)

// KeychainApprovalFix is what a person runs once to approve keychain access.
const KeychainApprovalFix = "XCLI_KEYCHAIN_TIMEOUT=0 xcli auth status"

// ErrKeychainLocked is matched (errors.Is) by every error meaning "the
// keychain item exists (or may exist) but cannot be read without a person":
// an unanswered approval prompt, no UI possible, no interactive session, or
// access denied/dismissed.
var ErrKeychainLocked = errors.New("keychain approval needed")

// ErrKeyringUnreadable is matched by every failed keyring read, including
// ErrKeychainLocked cases and generic failures. A credential behind such an
// error is "unknown", never "absent".
var ErrKeyringUnreadable = errors.New("keyring unreadable")

// KeychainCause says why a keychain item could not be read.
type KeychainCause string

const (
	CauseTimeout   KeychainCause = "timeout"    // approval dialog waiting
	CauseNoUI      KeychainCause = "no_ui"      // status 24, errSecInDarkWake (-25320)
	CauseNoSession KeychainCause = "no_session" // status 36, errSecInteractionNotAllowed (-25308)
	CauseDenied    KeychainCause = "denied"     // status 51 errSecAuthFailed (-25293), 128 errSecUserCanceled (-128)
)

// keychainStatusCause maps `security` exit statuses (the low byte of the
// OSStatus) to causes. stderr can be empty, so the status is what counts.
var keychainStatusCause = map[int]KeychainCause{
	24:  CauseNoUI,
	36:  CauseNoSession,
	51:  CauseDenied,
	128: CauseDenied,
}

var keychainStatusName = map[int]string{
	24:  "errSecInDarkWake",
	36:  "errSecInteractionNotAllowed",
	51:  "errSecAuthFailed",
	128: "errSecUserCanceled",
}

// KeychainUnreadableError reports a keychain item that needs a person to be
// read (or was skipped because an earlier read in this process needed one).
type KeychainUnreadableError struct {
	Key     string
	Cause   KeychainCause
	Status  int           // `security` exit status, 0 for a timeout
	Stderr  string        // first line of stderr, if any (never holds a secret)
	Timeout time.Duration // for CauseTimeout
}

func (e *KeychainUnreadableError) Error() string {
	if e.Cause == CauseTimeout {
		return fmt.Sprintf("reading %q from the macOS keychain timed out after %s", e.Key, e.Timeout)
	}
	return fmt.Sprintf("reading %q from the macOS keychain failed (%s, security exit status %d)", e.Key, e.Cause, e.Status)
}

// Is matches ErrKeychainLocked and ErrKeyringUnreadable.
func (e *KeychainUnreadableError) Is(target error) bool {
	return target == ErrKeychainLocked || target == ErrKeyringUnreadable
}

// IsKeychainLocked reports whether err means a person must act before the
// keychain can be read.
func IsKeychainLocked(err error) bool { return errors.Is(err, ErrKeychainLocked) }

// IsKeyringUnreadable reports whether err comes from any failed keyring read.
func IsKeyringUnreadable(err error) bool { return errors.Is(err, ErrKeyringUnreadable) }

const keychainAlternatives = "Alternatives: export X_API_KEY, X_API_SECRET, X_ACCESS_TOKEN and X_ACCESS_TOKEN_SECRET " +
	"(and X_BEARER_TOKEN if used) in the environment, or set XCLI_CRED_BACKEND=file and store the credentials again " +
	"with `xcli auth setup`."

const alwaysAllow = "choose \"Always Allow\" for each prompt (one per stored credential; the prompt may name `security`, " +
	"the macOS tool xcli uses to read the keychain)."

// KeychainMessage is the text an agent can relay to a person verbatim.
func KeychainMessage(e *KeychainUnreadableError) string {
	what := fmt.Sprintf("xcli could not read its X credentials from the macOS login keychain (service %q)", Service)
	status := ""
	if e.Status != 0 {
		status = fmt.Sprintf(" [security exit status %d, %s", e.Status, keychainStatusName[e.Status])
		if e.Stderr != "" {
			status += ": " + e.Stderr
		}
		status += "]"
	}
	var cause, action string
	switch e.Cause {
	case CauseNoUI:
		cause = "macOS cannot show the keychain approval prompt right now: no UI is possible (the screen is locked or the display is asleep)"
		action = fmt.Sprintf("A person has to unlock the Mac, then run `%s` in a terminal and %s", KeychainApprovalFix, alwaysAllow)
	case CauseNoSession:
		cause = "there is no interactive session to show the keychain approval prompt (for example over SSH or from a background service)"
		action = fmt.Sprintf("A person has to run `%s` in a terminal of a logged-in desktop session and %s", KeychainApprovalFix, alwaysAllow)
	case CauseDenied:
		cause = "access to the keychain item was denied or the approval dialog was dismissed"
		action = fmt.Sprintf("A person has to run `%s` in a terminal and %s", KeychainApprovalFix, alwaysAllow)
	default: // timeout
		wait := "the time limit"
		if e.Timeout > 0 {
			wait = e.Timeout.String()
		}
		return fmt.Sprintf("macOS is waiting for approval to let xcli read its X credentials from the login keychain "+
			"(service %q), and nobody answered within %s. A person has to run `%s` in a terminal once and %s %s",
			Service, wait, KeychainApprovalFix, alwaysAllow, keychainAlternatives)
	}
	return fmt.Sprintf("%s: %s%s. %s %s", what, cause, status, action, keychainAlternatives)
}

// KeychainState is the short state `auth status` reports.
func KeychainState(c KeychainCause) string {
	switch c {
	case CauseNoUI:
		return "unavailable: no UI possible (screen locked or display asleep)"
	case CauseNoSession:
		return "unavailable: no interactive session"
	case CauseDenied:
		return "denied: access refused or dialog dismissed"
	}
	return "locked: approval needed"
}

// KeychainLockedMessage is the timeout message (kept for callers/tests).
func KeychainLockedMessage(timeout time.Duration) string {
	return KeychainMessage(&KeychainUnreadableError{Cause: CauseTimeout, Timeout: timeout})
}

func keychainError(e *KeychainUnreadableError) *xerr.Error {
	return (&xerr.Error{Kind: xerr.KindAuth, Message: KeychainMessage(e), Err: e}).
		With("fix", KeychainApprovalFix).
		With("keychain", KeychainState(e.Cause))
}

// KeyringBypassFix is the fix for a generic keyring failure.
const KeyringBypassFix = "XCLI_CRED_BACKEND=file xcli auth setup"

// keyringReadError marks a generic keyring read failure as unreadable.
type keyringReadError struct{ err error }

func (e *keyringReadError) Error() string        { return e.err.Error() }
func (e *keyringReadError) Unwrap() error        { return e.err }
func (e *keyringReadError) Is(target error) bool { return target == ErrKeyringUnreadable }

func genericKeyringError(key string, err error) *xerr.Error {
	msg := fmt.Sprintf("reading %q from the OS keyring (service %q) failed: %s. The credential may exist but cannot be read; "+
		"do not re-enter it. To bypass the keyring, export X_API_KEY, X_API_SECRET, X_ACCESS_TOKEN and X_ACCESS_TOKEN_SECRET "+
		"(and X_BEARER_TOKEN if used), or set XCLI_CRED_BACKEND=file and store the credentials with `xcli auth setup`.",
		key, Service, safeErr(err))
	return (&xerr.Error{Kind: xerr.KindAuth, Message: msg, Err: &keyringReadError{err}}).
		With("fix", KeyringBypassFix).
		With("keychain", "error: "+safeErr(err))
}

// ParseKeychainTimeout reads XCLI_KEYCHAIN_TIMEOUT (seconds; 0 = no limit).
func ParseKeychainTimeout(getenv func(string) string) (time.Duration, error) {
	raw := strings.TrimSpace(getenv("XCLI_KEYCHAIN_TIMEOUT"))
	if raw == "" {
		return DefaultKeychainTimeout, nil
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || f < 0 || f > 86400 {
		return 0, xerr.Usagef("XCLI_KEYCHAIN_TIMEOUT=%q is not valid: want seconds (0 = wait without limit)", raw)
	}
	return time.Duration(f * float64(time.Second)), nil
}

// commandRunner runs name with args, killing it when ctx ends. exitCode is
// -1 when the process did not exit normally.
type commandRunner func(ctx context.Context, name string, args ...string) (stdout, stderr []byte, exitCode int, err error)

// execRunner runs a real command. The child stays in xcli's process group
// (so a terminal Ctrl-C reaches it too) and is SIGKILLed when ctx ends.
func execRunner(ctx context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 2 * time.Second // do not hang on pipes after the kill
	err := cmd.Run()
	if ctx.Err() != nil {
		return out.Bytes(), errb.Bytes(), -1, ctx.Err()
	}
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return out.Bytes(), errb.Bytes(), -1, err
		}
		code = ee.ExitCode()
	}
	return out.Bytes(), errb.Bytes(), code, nil
}

// securityKeyring reads macOS keychain items through /usr/bin/security with
// a timeout and signal-safe cancellation; writes and deletes go to
// go-keyring.
type securityKeyring struct {
	run     commandRunner
	timeout time.Duration // 0 = no limit
	writer  Keyring       // Set/Delete
	// watchSignals cancels a pending read on SIGINT/SIGTERM (killing the
	// child) and then re-raises the signal.
	watchSignals bool
	reraise      func(os.Signal)
	// signalHook, if set, is called once the signal handler is installed (tests).
	signalHook func()

	mu     sync.Mutex
	locked *KeychainUnreadableError // set after the first person-needed failure: fail fast
}

func newSecurityKeyring(timeout time.Duration) *securityKeyring {
	return &securityKeyring{run: execRunner, timeout: timeout, writer: goKeyring{}, watchSignals: true, reraise: reraiseSignal}
}

func reraiseSignal(sig os.Signal) {
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(sig)
	}
}

func (k *securityKeyring) Set(s, u, p string) error { return k.writer.Set(s, u, p) }
func (k *securityKeyring) Delete(s, u string) error { return k.writer.Delete(s, u) }

// Get runs `security find-generic-password -s <service> -wa <user>` (the
// arguments go-keyring uses) and decodes go-keyring's prefixes.
func (k *securityKeyring) Get(service, user string) (string, error) {
	k.mu.Lock()
	if k.locked != nil {
		prev := *k.locked
		k.mu.Unlock()
		prev.Key = user
		return "", &prev
	}
	k.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	if k.timeout > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), k.timeout)
	}
	defer cancel()

	var (
		sigMu sync.Mutex
		got   os.Signal
	)
	if k.watchSignals {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			select {
			case s := <-ch:
				sigMu.Lock()
				got = s
				sigMu.Unlock()
				cancel() // kills the security child
			case <-done:
			}
		}()
		defer func() {
			close(done)
			signal.Stop(ch)
			sigMu.Lock()
			s := got
			sigMu.Unlock()
			if s != nil && k.reraise != nil {
				k.reraise(s) // default action (exit) now that our handler is gone
			}
		}()
		if k.signalHook != nil {
			k.signalHook()
		}
	}

	out, stderr, code, err := k.run(ctx, securityPath, "find-generic-password", "-s", service, "-wa", user)
	sigMu.Lock()
	interrupted := got != nil
	sigMu.Unlock()
	switch {
	case interrupted:
		return "", xerr.Authf("interrupted while reading %q from the macOS keychain", user)
	case errors.Is(err, context.DeadlineExceeded) || (err != nil && ctx.Err() == context.DeadlineExceeded):
		return "", k.lock(&KeychainUnreadableError{Key: user, Cause: CauseTimeout, Timeout: k.timeout})
	case err != nil:
		return "", fmt.Errorf("running %s failed: %s", securityPath, safeErr(err))
	case code == securityExitNotFound:
		return "", keyring.ErrNotFound
	case code != 0:
		// stderr of `security` describes the failure, never the secret.
		line := firstLine(string(stderr))
		if cause, ok := keychainStatusCause[code]; ok {
			return "", k.lock(&KeychainUnreadableError{Key: user, Cause: cause, Status: code, Stderr: line})
		}
		if strings.Contains(line, "could not be found") {
			return "", keyring.ErrNotFound
		}
		msg := fmt.Sprintf("%s exited with status %d", securityPath, code)
		if line != "" {
			msg += " (" + line + ")"
		}
		return "", errors.New(msg)
	}
	return decodeKeychainValue(string(out))
}

func (k *securityKeyring) lock(e *KeychainUnreadableError) error {
	k.mu.Lock()
	k.locked = e
	k.mu.Unlock()
	return e
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// decodeKeychainValue trims the trailing newline `security -w` prints (and
// surrounding whitespace, as go-keyring does) and decodes go-keyring's
// encodings. Plain values (e.g. written by Python keyring) pass unchanged.
func decodeKeychainValue(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	switch {
	case strings.HasPrefix(v, goKeyringBase64Prefix):
		b, err := base64.StdEncoding.DecodeString(v[len(goKeyringBase64Prefix):])
		if err != nil {
			return "", errors.New("keychain value has a go-keyring-base64 prefix but is not valid base64")
		}
		return string(b), nil
	case strings.HasPrefix(v, goKeyringHexPrefix):
		b, err := hex.DecodeString(v[len(goKeyringHexPrefix):])
		if err != nil {
			return "", errors.New("keychain value has a go-keyring-encoded prefix but is not valid hex")
		}
		return string(b), nil
	}
	return v, nil
}

// defaultKeyring returns the platform keyring: the timeout-bounded
// security reader on macOS, go-keyring elsewhere. Tests replace it.
var defaultKeyring = func(getenv func(string) string) (Keyring, error) {
	if runtime.GOOS != "darwin" {
		return goKeyring{}, nil
	}
	t, err := ParseKeychainTimeout(getenv)
	if err != nil {
		return nil, err
	}
	return newSecurityKeyring(t), nil
}
