// Package xerr defines the single error type xcli reports to its caller and
// the process exit code that goes with each kind of failure.
package xerr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// Kind classifies an error and selects the process exit code.
type Kind string

const (
	KindError        Kind = "error"                 // exit 1
	KindUsage        Kind = "usage"                 // exit 2
	KindConfirmation Kind = "confirmation_required" // exit 3
	KindAuth         Kind = "auth"                  // exit 4
	KindAPI          Kind = "api"                   // exit 5
	KindRateLimit    Kind = "rate_limit"            // exit 6
	KindNetwork      Kind = "network"               // exit 7
)

// Error is the structured error every xcli command returns.
type Error struct {
	Kind       Kind
	Message    string
	Status     int               // HTTP status (API / rate-limit)
	Title      string            // problem+json title
	Detail     string            // problem+json detail
	Errors     []json.RawMessage // problem+json / {"errors":[...]} entries
	Method     string
	Path       string
	ResetAt    int64          // epoch seconds (rate limit), 0 = unknown
	RetryAfter int            // seconds, 0 = unknown
	Details    map[string]any // extra structured fields (e.g. missing_scopes)
	Err        error          // wrapped cause
}

// Error returns the message, or the wrapped cause's message when the
// message is empty.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.kind())
}

// Unwrap returns the wrapped cause.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *Error) kind() Kind {
	if e.Kind == "" {
		return KindError
	}
	return e.Kind
}

// ExitCode maps the kind to the process exit code.
func (e *Error) ExitCode() int {
	if e == nil {
		return 0
	}
	switch e.kind() {
	case KindUsage:
		return 2
	case KindConfirmation:
		return 3
	case KindAuth:
		return 4
	case KindAPI:
		return 5
	case KindRateLimit:
		return 6
	case KindNetwork:
		return 7
	default:
		return 1
	}
}

// With sets Details[key] = value and returns e for chaining.
func (e *Error) With(key string, value any) *Error {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = value
	return e
}

// MarshalJSON renders {"error": Message, "kind": Kind, ...non-zero fields,
// ...Details}. Keys are emitted in a fixed order; Details keys are sorted and
// never override the fixed fields.
func (e *Error) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	first := true
	seen := map[string]bool{}
	add := func(key string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if !first {
			buf.WriteByte(',')
		}
		first = false
		k, _ := json.Marshal(key)
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(b)
		seen[key] = true
		return nil
	}
	fields := []struct {
		key  string
		v    any
		zero bool
	}{
		{"error", e.Error(), false},
		{"kind", e.kind(), false},
		{"status", e.Status, e.Status == 0},
		{"title", e.Title, e.Title == ""},
		{"detail", e.Detail, e.Detail == ""},
		{"errors", e.Errors, len(e.Errors) == 0},
		{"method", e.Method, e.Method == ""},
		{"path", e.Path, e.Path == ""},
		{"reset_at", e.ResetAt, e.ResetAt == 0},
		{"retry_after", e.RetryAfter, e.RetryAfter == 0},
	}
	for _, f := range fields {
		if f.zero {
			continue
		}
		if err := add(f.key, f.v); err != nil {
			return nil, err
		}
	}
	keys := make([]string, 0, len(e.Details))
	for k := range e.Details {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if seen[k] {
			continue
		}
		if err := add(k, e.Details[k]); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// Usagef returns a usage error (exit 2).
func Usagef(format string, a ...any) *Error {
	return &Error{Kind: KindUsage, Message: fmt.Sprintf(format, a...)}
}

// Confirmationf returns a confirmation-required error (exit 3).
func Confirmationf(format string, a ...any) *Error {
	return &Error{Kind: KindConfirmation, Message: fmt.Sprintf(format, a...)}
}

// Authf returns an authentication/authorization error (exit 4).
func Authf(format string, a ...any) *Error {
	return &Error{Kind: KindAuth, Message: fmt.Sprintf(format, a...)}
}

// Networkf returns a network error (exit 7) wrapping err. The cause's text
// is appended to the message.
func Networkf(err error, format string, a ...any) *Error {
	msg := fmt.Sprintf(format, a...)
	if err != nil {
		if msg == "" {
			msg = err.Error()
		} else {
			msg += ": " + err.Error()
		}
	}
	return &Error{Kind: KindNetwork, Message: msg, Err: err}
}

// As finds the first *Error in err's chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e, true
	}
	return nil, false
}

// ExitCode returns the exit code for err: the code of the first *Error in
// the chain, 1 for any other non-nil error, 0 for nil.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if e, ok := As(err); ok {
		return e.ExitCode()
	}
	return 1
}
