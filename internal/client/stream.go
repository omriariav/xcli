package client

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// Stream opens a long-lived GET and calls onLine for every non-empty line
// (keep-alive newlines are skipped). On disconnect, connection failure or a
// 5xx it reconnects with exponential backoff (1s doubling to 60s; reset
// after a connection that delivered data). It returns nil when ctx is
// canceled or onLine returns xapi.ErrStopStream, and an error for any other
// onLine error or a 4xx response.
func (c *Client) Stream(ctx context.Context, req *xapi.Request, onLine func(line []byte) error) error {
	if req != nil && req.Method != "" && req.Method != http.MethodGet {
		return xerr.Usagef("streaming requests must be GET, got %s", req.Method)
	}
	p, err := c.prepare(req)
	if err != nil {
		return err
	}
	backoff := time.Second
	refreshed := false
	wait := func() error {
		c.tracef("stream disconnected; reconnecting in %s", backoff)
		if err := c.sleep(ctx, backoff); err != nil {
			return err
		}
		backoff *= 2
		if backoff > maxStreamBackoff {
			backoff = maxStreamBackoff
		}
		return nil
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		hr, err := c.newHTTPRequest(ctx, p)
		if err != nil {
			return err
		}
		c.tracef("%s %s (stream, auth: %s)", p.method, redactURL(p.u), p.scheme)
		resp, err := c.streamHC.Do(hr)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, errForeignRedirect) {
				return c.transportError(p, err)
			}
			if wait() != nil {
				return nil
			}
			continue
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized && p.scheme == xapi.OAuth2 && !refreshed && c.canRefresh():
			drain(resp)
			refreshed = true
			if err := c.refreshOAuth2(ctx); err != nil {
				return err
			}
			continue
		case resp.StatusCode == http.StatusTooManyRequests:
			body := readLimited(resp)
			return c.rateLimitError(p, resp, body, parseRateLimit(resp.Header))
		case resp.StatusCode >= 500:
			drain(resp)
			if wait() != nil {
				return nil
			}
			continue
		case resp.StatusCode >= 300:
			body := readLimited(resp)
			return apiError(p, resp.StatusCode, resp.Header, body)
		}
		got, err := readLines(resp.Body, onLine)
		resp.Body.Close()
		switch {
		case errors.Is(err, xapi.ErrStopStream):
			return nil
		case err != nil && !isReadErr(err):
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if got {
			backoff = time.Second
		}
		if wait() != nil {
			return nil
		}
	}
}

// readErr marks a transport read failure (reconnect) as opposed to an
// onLine error (return it).
type readErr struct{ error }

func isReadErr(err error) bool {
	var r readErr
	return errors.As(err, &r)
}

func readLines(body io.Reader, onLine func([]byte) error) (bool, error) {
	r := bufio.NewReaderSize(body, 64<<10)
	got := false
	for {
		line, err := r.ReadBytes('\n')
		line = bytes.TrimRight(line, "\r\n")
		if len(bytes.TrimSpace(line)) > 0 {
			got = true
			if cerr := onLine(line); cerr != nil {
				return got, cerr
			}
		}
		if err != nil {
			if err == io.EOF {
				return got, nil
			}
			return got, readErr{err}
		}
	}
}
