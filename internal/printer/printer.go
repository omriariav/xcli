// Package printer writes xcli's output: results on stdout as JSON (or the
// markdown a curated command renders), and errors on stderr as one line of
// JSON.
package printer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/omriariav/xcli/internal/xerr"
)

// JSON writes v as indented JSON followed by a newline. HTML characters are
// not escaped, so text from the API stays readable.
func JSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// RawJSON re-indents an API payload without decoding it, so the server's
// key order survives. A body that is not JSON is written unchanged. An
// empty body is written as "{}".
func RawJSON(w io.Writer, body []byte) error {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		_, err := io.WriteString(w, "{}\n")
		return err
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, body, "", "  "); err != nil {
		if _, err := w.Write(body); err != nil {
			return err
		}
		_, err = io.WriteString(w, "\n")
		return err
	}
	buf.WriteByte('\n')
	_, err := w.Write(buf.Bytes())
	return err
}

// Error writes err as one line of JSON: an *xerr.Error as it marshals, any
// other error as {"error": "...", "kind": "error"}.
func Error(w io.Writer, err error) {
	if err == nil {
		return
	}
	e, ok := xerr.As(err)
	if !ok {
		e = &xerr.Error{Kind: xerr.KindError, Message: err.Error(), Err: err}
	}
	b, merr := json.Marshal(e)
	if merr != nil {
		b, _ = json.Marshal(map[string]string{"error": err.Error(), "kind": string(xerr.KindError)})
	}
	fmt.Fprintf(w, "%s\n", unescapeHTML(b))
}

// unescapeHTML turns the \u003c, \u003e and \u0026 escapes json.Marshal
// writes back into <, > and &, so messages such as "<CLIENT_ID>" stay
// readable. It walks escape sequences pairwise, so an escaped backslash
// followed by "u003c" text is left alone.
func unescapeHTML(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u00`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			continue
		}
		if b[i+1] == 'u' && i+5 < len(b) {
			switch string(b[i+2 : i+6]) {
			case "003c":
				out = append(out, '<')
				i += 5
				continue
			case "003e":
				out = append(out, '>')
				i += 5
				continue
			case "0026":
				out = append(out, '&')
				i += 5
				continue
			}
		}
		out = append(out, b[i], b[i+1])
		i++
	}
	return out
}

// Note writes one diagnostic line to w (stderr), prefixed with "xcli: ".
func Note(w io.Writer, format string, a ...any) {
	fmt.Fprintf(w, "xcli: "+format+"\n", a...)
}
