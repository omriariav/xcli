// Package app is the context every xcli command runs in: options from the
// persistent flags, lazily built client/store/registry/state, and the one
// path every request takes to the API (Send), which applies --auth, --wait,
// the mutation guard and --dry-run.
package app

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omriariav/xcli/internal/auth"
	"github.com/omriariav/xcli/internal/postcache"
	"github.com/omriariav/xcli/internal/printer"
	"github.com/omriariav/xcli/internal/spec"
	"github.com/omriariav/xcli/internal/xapi"
	"github.com/omriariav/xcli/internal/xerr"
)

// DefaultBaseURL is the API host shown in request previews when
// XCLI_BASE_URL is not set.
const DefaultBaseURL = "https://api.x.com"

// Options are the persistent flags.
type Options struct {
	JSON, DryRun, Yes, Wait, Verbose bool
	Auth                             xapi.Scheme
}

// ParseScheme validates an --auth value.
func ParseScheme(s string) (xapi.Scheme, error) {
	switch xapi.Scheme(strings.ToLower(strings.TrimSpace(s))) {
	case "", xapi.Auto:
		return xapi.Auto, nil
	case xapi.OAuth1:
		return xapi.OAuth1, nil
	case xapi.OAuth2:
		return xapi.OAuth2, nil
	case xapi.Bearer:
		return xapi.Bearer, nil
	case xapi.None:
		return xapi.None, nil
	}
	return "", xerr.Usagef("invalid --auth %q: use auto, oauth1, oauth2, bearer or none", s)
}

// App is shared by every command of one process.
type App struct {
	Opts   Options
	Out    io.Writer
	ErrOut io.Writer
	In     io.Reader

	// Factories, replaceable in tests. NewClient has no default: cmd wires
	// the real HTTP client, apptest a FakeRequester.
	NewClient    func() (xapi.Requester, error)
	NewStore     func() (auth.Store, error)
	LoadRegistry func() (*spec.Registry, error)

	// BaseURL is only used to show full URLs in previews; "" means
	// $XCLI_BASE_URL, else DefaultBaseURL.
	BaseURL string
	// Home overrides the state directory; "" means spec.Home().
	Home string
	// Now is the clock used for cache expiry (state lookups and the post
	// cache).
	Now func() time.Time

	clientMu  sync.Mutex
	storeMu   sync.Mutex
	regMu     sync.Mutex
	stateMu   sync.Mutex
	client    xapi.Requester
	clientErr error
	clientSet bool
	store     auth.Store
	storeErr  error
	storeSet  bool
	reg       *spec.Registry
	regErr    error
	regSet    bool
	state     *State

	cacheMu     sync.Mutex
	cache       *postcache.Cache
	cacheErr    error // invalid cache variables, for the warning
	cacheSet    bool
	cacheNoted  atomic.Bool
	cacheWarned atomic.Bool

	warnMu   sync.Mutex
	warnings []string

	previewing atomic.Bool
}

// Warn writes one warning line to stderr ("xcli: warning: ...") and records
// it, so a request preview (--dry-run, or a confirmation error) lists it
// under "warnings" instead of mixing free text into stdout.
func (a *App) Warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	a.warnMu.Lock()
	a.warnings = append(a.warnings, msg)
	a.warnMu.Unlock()
	printer.Note(a.errOut(), "warning: %s", msg)
}

// Warnings returns the warnings recorded so far.
func (a *App) Warnings() []string {
	a.warnMu.Lock()
	defer a.warnMu.Unlock()
	return append([]string(nil), a.warnings...)
}

// New returns an App writing to the process's standard streams.
func New() *App {
	return &App{
		Out:          os.Stdout,
		ErrOut:       os.Stderr,
		In:           os.Stdin,
		NewStore:     auth.NewStore,
		LoadRegistry: spec.Load,
		Now:          time.Now,
	}
}

// Client returns the API client, built on first use. Each lazy accessor
// has its own lock because NewClient itself calls Store.
func (a *App) Client() (xapi.Requester, error) {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	if !a.clientSet {
		a.clientSet = true
		if a.NewClient == nil {
			a.clientErr = xerr.Authf("no API client configured")
		} else {
			a.client, a.clientErr = a.NewClient()
		}
		if a.client != nil && a.Previewing() {
			a.client = previewRequester{a.client}
		}
	}
	return a.client, a.clientErr
}

// Store returns the credential store, opened on first use.
func (a *App) Store() (auth.Store, error) {
	a.storeMu.Lock()
	defer a.storeMu.Unlock()
	if !a.storeSet {
		a.storeSet = true
		f := a.NewStore
		if f == nil {
			f = auth.NewStore
		}
		a.store, a.storeErr = f()
		if a.store != nil && a.Previewing() {
			a.store = readOnlyStore{a.store}
		}
	}
	return a.store, a.storeErr
}

// Registry returns the operation registry, loaded on first use.
func (a *App) Registry() (*spec.Registry, error) {
	a.regMu.Lock()
	defer a.regMu.Unlock()
	if !a.regSet {
		a.regSet = true
		f := a.LoadRegistry
		if f == nil {
			f = spec.Load
		}
		a.reg, a.regErr = f()
	}
	return a.reg, a.regErr
}

// State returns the persistent state file.
func (a *App) State() *State {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	if a.state == nil {
		a.state = NewState(a.HomeDir())
		a.state.readOnly = a.Previewing()
	}
	return a.state
}

// HomeDir is xcli's state directory.
func (a *App) HomeDir() string {
	if a.Home != "" {
		return a.Home
	}
	return spec.Home()
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) baseURL() string {
	if a.BaseURL != "" {
		return strings.TrimRight(a.BaseURL, "/")
	}
	if b := os.Getenv("XCLI_BASE_URL"); b != "" {
		return strings.TrimRight(strings.TrimSpace(b), "/")
	}
	return DefaultBaseURL
}

func (a *App) errOut() io.Writer {
	if a.ErrOut != nil {
		return a.ErrOut
	}
	return io.Discard
}

func (a *App) out() io.Writer {
	if a.Out != nil {
		return a.Out
	}
	return io.Discard
}
