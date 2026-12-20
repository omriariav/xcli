// Package apptest builds App values for tests: a FakeRequester instead of
// the HTTP client, a temporary XCLI_HOME, an in-memory credential store and
// the embedded registry. No test that uses it can reach the network or the
// OS keychain.
package apptest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omriariav/xcli/internal/app"
	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// Reply is one queued answer of the FakeRequester.
type Reply struct {
	Response *xapi.Response
	Err      error
	Lines    []string // for Stream
}

// FakeRequester implements xapi.Requester. It records every Do and Stream
// call and answers from a FIFO queue; with the queue empty it answers
// 200 {}. ResolveScheme picks the first accepted scheme that Avail marks
// configured.
type FakeRequester struct {
	mu       sync.Mutex
	Requests []*xapi.Request // Do and Stream calls, in order
	Resolves int             // ResolveScheme calls (local, not requests)
	queue    []Reply
	Avail    map[xapi.Scheme]bool
}

// NewFakeRequester returns a fake with every scheme configured.
func NewFakeRequester() *FakeRequester {
	return &FakeRequester{Avail: map[xapi.Scheme]bool{xapi.OAuth1: true, xapi.OAuth2: true, xapi.Bearer: true}}
}

// Push queues replies.
func (f *FakeRequester) Push(r ...Reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, r...)
}

// PushJSON queues a JSON response with the given status.
func (f *FakeRequester) PushJSON(status int, body string) {
	f.Push(Reply{Response: &xapi.Response{
		Status: status,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   []byte(body),
		Scheme: xapi.OAuth1,
	}})
}

// PushError queues an error.
func (f *FakeRequester) PushError(err error) { f.Push(Reply{Err: err}) }

// Calls returns the number of Do and Stream calls so far.
func (f *FakeRequester) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.Requests)
}

// Last returns the most recent request, or nil.
func (f *FakeRequester) Last() *xapi.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.Requests) == 0 {
		return nil
	}
	return f.Requests[len(f.Requests)-1]
}

func (f *FakeRequester) next(req *xapi.Request) Reply {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, req)
	if len(f.queue) == 0 {
		return Reply{Response: &xapi.Response{Status: 200, Header: http.Header{}, Body: []byte("{}")}}
	}
	r := f.queue[0]
	f.queue = f.queue[1:]
	return r
}

// Do records the request and returns the next queued reply.
func (f *FakeRequester) Do(_ context.Context, req *xapi.Request) (*xapi.Response, error) {
	r := f.next(req)
	if r.Err != nil {
		return nil, r.Err
	}
	resp := r.Response
	if resp != nil && req.Sink != nil {
		if _, err := req.Sink.Write(resp.Body); err != nil {
			return nil, err
		}
		cp := *resp
		cp.Body = nil
		resp = &cp
	}
	return resp, nil
}

// Stream records the request and feeds the next reply's Lines to onLine.
func (f *FakeRequester) Stream(ctx context.Context, req *xapi.Request, onLine func([]byte) error) error {
	r := f.next(req)
	if r.Err != nil {
		return r.Err
	}
	for _, l := range r.Lines {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		if err := onLine([]byte(l)); err != nil {
			if err == xapi.ErrStopStream {
				return nil
			}
			return err
		}
	}
	return nil
}

// ResolveScheme mimics the client's selection without any I/O.
func (f *FakeRequester) ResolveScheme(schemes []xapi.Scheme, _ []string, a xapi.Scheme) (xapi.Scheme, error) {
	f.mu.Lock()
	f.Resolves++
	avail := f.Avail
	f.mu.Unlock()
	if a == xapi.None {
		return xapi.None, nil
	}
	if a != "" && a != xapi.Auto {
		if !avail[a] {
			return "", xerr.Authf("%s is not configured", a)
		}
		return a, nil
	}
	if schemes == nil {
		schemes = xapi.AllSchemes
	}
	for _, s := range xapi.AllSchemes {
		for _, t := range schemes {
			if s == t && avail[s] {
				return s, nil
			}
		}
	}
	if len(schemes) == 1 && schemes[0] == xapi.None {
		return xapi.None, nil
	}
	return "", xerr.Authf("no configured credentials for this operation")
}

// Available reports the fake's configured schemes.
func (f *FakeRequester) Available() map[xapi.Scheme]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[xapi.Scheme]bool{}
	for k, v := range f.Avail {
		out[k] = v
	}
	return out
}

// MemStore is an in-memory auth.Store.
type MemStore struct {
	mu sync.Mutex
	m  map[string]string
}

// NewMemStore returns an empty MemStore.
func NewMemStore() *MemStore { return &MemStore{m: map[string]string{}} }

// Get implements auth.Store.
func (s *MemStore) Get(k string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k], nil
}

// Set implements auth.Store.
func (s *MemStore) Set(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

// Delete implements auth.Store.
func (s *MemStore) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, k)
	return nil
}

// Source implements auth.Store.
func (s *MemStore) Source(k string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[k]; ok {
		return "file"
	}
	return ""
}

// Backend implements auth.Store.
func (s *MemStore) Backend() string { return "memory" }

var _ auth.Store = (*MemStore)(nil)

// Env is what NewApp returns besides the App.
type Env struct {
	App  *app.App
	Fake *FakeRequester
	// Out and ErrOut capture the App's output.
	Out, ErrOut *bytes.Buffer
	Home        string
}

// Option adjusts the App NewApp builds.
type Option func(*app.App)

// WithOptions sets the persistent-flag options.
func WithOptions(o app.Options) Option { return func(a *app.App) { a.Opts = o } }

// WithYes sets --yes.
func WithYes() Option { return func(a *app.App) { a.Opts.Yes = true } }

// WithDryRun sets --dry-run.
func WithDryRun() Option { return func(a *app.App) { a.Opts.DryRun = true } }

// WithStdin sets the App's stdin.
func WithStdin(s string) Option { return func(a *app.App) { a.In = strings.NewReader(s) } }

// WithNow fixes the App's clock.
func WithNow(t time.Time) Option { return func(a *app.App) { a.Now = func() time.Time { return t } } }

// NewApp builds an App wired to a FakeRequester, a MemStore, the embedded
// registry and a temporary XCLI_HOME (also set in the environment, with
// XCLI_CRED_BACKEND=env and the XCLI_CACHE* variables cleared, for the
// test's duration). The post cache lives under that home.
func NewApp(t testing.TB, opts ...Option) *Env {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XCLI_HOME", home)
	t.Setenv("XCLI_CRED_BACKEND", "env")
	t.Setenv("XCLI_SPEC", "")
	// The post cache runs with its defaults unless a test sets these.
	t.Setenv("XCLI_CACHE", "")
	t.Setenv("XCLI_CACHE_TTL", "")
	t.Setenv("XCLI_CACHE_MAX_ENTRIES", "")
	fake := NewFakeRequester()
	store := NewMemStore()
	var out, errOut bytes.Buffer
	a := &app.App{
		Out:          &out,
		ErrOut:       &errOut,
		In:           strings.NewReader(""),
		NewClient:    func() (xapi.Requester, error) { return fake, nil },
		NewStore:     func() (auth.Store, error) { return store, nil },
		LoadRegistry: spec.Embedded,
		Home:         home,
		BaseURL:      app.DefaultBaseURL,
		Now:          time.Now,
	}
	for _, o := range opts {
		o(a)
	}
	return &Env{App: a, Fake: fake, Out: &out, ErrOut: &errOut, Home: home}
}

// JSON decodes the captured stdout as one JSON value.
func (e *Env) JSON(t testing.TB) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(e.Out.Bytes(), &m); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, e.Out.String())
	}
	return m
}
