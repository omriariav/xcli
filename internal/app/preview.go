package app

import (
	"context"
	"fmt"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// PreviewAnnotation is the cobra annotation that marks a command as safe to
// run under `xcli preview`: its only effect is the request it would send,
// which a preview prints instead. A command without it ("true") is refused
// there, so a new command is refused until it is marked.
const PreviewAnnotation = "xcli.previewable"

// StartPreview puts the App in preview mode for the rest of its life: every
// request is printed as with --dry-run and none can be sent, because the
// client is replaced by one that refuses every request, the credential
// store refuses writes and deletes, and the state file refuses writes.
// Reading credentials (to show which scheme would be used) still works.
func (a *App) StartPreview() {
	a.clientMu.Lock()
	a.previewing.Store(true)
	if a.clientSet && a.client != nil {
		a.client = previewRequester{a.client}
	}
	a.clientMu.Unlock()
	a.storeMu.Lock()
	if a.storeSet && a.store != nil {
		a.store = readOnlyStore{a.store}
	}
	a.storeMu.Unlock()
	a.stateMu.Lock()
	if a.state != nil {
		a.state.readOnly = true
	}
	a.stateMu.Unlock()
	a.ForcePreview()
}

// Previewing reports whether the App is in preview mode.
func (a *App) Previewing() bool { return a.previewing.Load() }

// ForcePreview re-applies preview mode to the options after flag parsing:
// dry run on, --yes off. A no-op outside preview mode.
func (a *App) ForcePreview() {
	if a.Previewing() {
		a.Opts.DryRun = true
		a.Opts.Yes = false
	}
}

// dryRun is true in a dry run and always in preview mode.
func (a *App) dryRun() bool { return a.Opts.DryRun || a.Previewing() }

// PreviewRefusal is the error of anything preview mode blocks ("sends a
// request", "writes the state file"). Reaching it means a code path forgot
// to check for a dry run: an internal error, exit 1.
func PreviewRefusal(what string) error {
	return &xerr.Error{Kind: xerr.KindError, Message: fmt.Sprintf("internal error: xcli preview never %s; this command tried to (please report it)", what)}
}

// previewRequester refuses every request and stream; scheme resolution and
// credential availability (local reads) pass through.
type previewRequester struct{ inner xapi.Requester }

func (p previewRequester) Do(_ context.Context, req *xapi.Request) (*xapi.Response, error) {
	return nil, PreviewRefusal(fmt.Sprintf("sends a request (%s %s)", req.Method, req.Path))
}

func (p previewRequester) Stream(_ context.Context, req *xapi.Request, _ func([]byte) error) error {
	return PreviewRefusal(fmt.Sprintf("opens a stream (%s %s)", req.Method, req.Path))
}

func (p previewRequester) ResolveScheme(schemes []xapi.Scheme, scopes []string, auth xapi.Scheme) (xapi.Scheme, error) {
	return p.inner.ResolveScheme(schemes, scopes, auth)
}

func (p previewRequester) ResolveSchemeFor(operation string, schemes []xapi.Scheme, scopes []string, auth xapi.Scheme) (xapi.Scheme, error) {
	if r, ok := p.inner.(xapi.OperationResolver); ok {
		return r.ResolveSchemeFor(operation, schemes, scopes, auth)
	}
	return p.inner.ResolveScheme(schemes, scopes, auth)
}

func (p previewRequester) Available() map[xapi.Scheme]bool { return p.inner.Available() }

func (p previewRequester) BaseURL() string {
	if b, ok := p.inner.(interface{ BaseURL() string }); ok {
		return b.BaseURL()
	}
	return ""
}

// readOnlyStore refuses writes and deletes; reads pass through.
type readOnlyStore struct{ inner auth.Store }

func (s readOnlyStore) Get(key string) (string, error) { return s.inner.Get(key) }
func (s readOnlyStore) Set(string, string) error       { return PreviewRefusal("writes credentials") }
func (s readOnlyStore) Delete(string) error            { return PreviewRefusal("deletes credentials") }
func (s readOnlyStore) Source(key string) string       { return s.inner.Source(key) }
func (s readOnlyStore) Backend() string                { return s.inner.Backend() }
