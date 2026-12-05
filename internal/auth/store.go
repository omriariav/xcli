// Package auth holds xcli's credential store and the OAuth 1.0a, OAuth 2.0
// and app-only bearer flows.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/omriariav/xcli/internal/xerr"
	"github.com/zalando/go-keyring"
)

// Service is the keychain service name. It matches the Python plugin's
// `keyring.set_password('x-api', ...)` so existing credentials keep working.
const Service = "x-api"

// Credential keys.
const (
	KeyAPIKey             = "api_key"
	KeyAPISecret          = "api_secret"
	KeyAccessToken        = "access_token"
	KeyAccessTokenSecret  = "access_token_secret"
	KeyBearerToken        = "bearer_token"
	KeyOAuth2ClientID     = "oauth2_client_id"
	KeyOAuth2ClientSecret = "oauth2_client_secret"
	KeyOAuth2Token        = "oauth2_token"
)

// OAuth1Keys are the four OAuth 1.0a keys, in setup order.
var OAuth1Keys = []string{KeyAPIKey, KeyAPISecret, KeyAccessToken, KeyAccessTokenSecret}

// AllKeys lists every key the store knows.
var AllKeys = []string{KeyAPIKey, KeyAPISecret, KeyAccessToken, KeyAccessTokenSecret, KeyBearerToken, KeyOAuth2ClientID, KeyOAuth2ClientSecret, KeyOAuth2Token}

// EnvVars maps keys to the environment variables that override them.
var EnvVars = map[string]string{
	KeyAPIKey:             "X_API_KEY",
	KeyAPISecret:          "X_API_SECRET",
	KeyAccessToken:        "X_ACCESS_TOKEN",
	KeyAccessTokenSecret:  "X_ACCESS_TOKEN_SECRET",
	KeyBearerToken:        "X_BEARER_TOKEN",
	KeyOAuth2ClientID:     "X_OAUTH2_CLIENT_ID",
	KeyOAuth2ClientSecret: "X_OAUTH2_CLIENT_SECRET",
}

// Store reads and writes credentials.
type Store interface {
	Get(key string) (string, error) // "" and nil error when absent
	Set(key, value string) error
	Delete(key string) error
	Source(key string) string // "env" | "keyring" | "file" | ""
	Backend() string
}

// Backend names.
const (
	BackendAuto    = "auto"
	BackendKeyring = "keyring"
	BackendFile    = "file"
	BackendEnv     = "env"
)

// Keyring is the subset of go-keyring the store uses (injectable in tests).
type Keyring interface {
	Get(service, user string) (string, error)
	Set(service, user, password string) error
	Delete(service, user string) error
}

type goKeyring struct{}

func (goKeyring) Get(s, u string) (string, error) { return keyring.Get(s, u) }
func (goKeyring) Set(s, u, p string) error        { return keyring.Set(s, u, p) }
func (goKeyring) Delete(s, u string) error        { return keyring.Delete(s, u) }

// StoreOptions configures NewStoreWith. Zero values mean "from the
// environment / defaults".
type StoreOptions struct {
	Backend string                // auto|keyring|file|env; "" = $XCLI_CRED_BACKEND or auto
	Home    string                // "" = $XCLI_HOME or ~/.config/xcli
	Keyring Keyring               // nil = go-keyring
	Getenv  func(string) string   // nil = os.Getenv
	Probe   func(k Keyring) error // nil = default usability probe (auto mode)
}

// NewStore returns the store configured by XCLI_CRED_BACKEND and XCLI_HOME.
func NewStore() (Store, error) { return NewStoreWith(StoreOptions{}) }

// NewStoreWith builds a store from explicit options.
func NewStoreWith(o StoreOptions) (Store, error) {
	getenv := o.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	mode := strings.ToLower(strings.TrimSpace(o.Backend))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(getenv("XCLI_CRED_BACKEND")))
	}
	if mode == "" {
		mode = BackendAuto
	}
	switch mode {
	case BackendAuto, BackendKeyring, BackendFile, BackendEnv:
	default:
		return nil, xerr.Usagef("XCLI_CRED_BACKEND=%q is not valid; use auto, keyring, file or env", mode)
	}
	home := o.Home
	if home == "" {
		h, err := Home(getenv)
		if err != nil {
			return nil, err
		}
		home = h
	}
	kr := o.Keyring
	if kr == nil && (mode == BackendAuto || mode == BackendKeyring) {
		k, err := defaultKeyring(getenv)
		if err != nil {
			return nil, err
		}
		kr = k
	}
	if kr == nil {
		kr = goKeyring{}
	}
	probe := o.Probe
	if probe == nil {
		probe = defaultProbe
	}
	s := &store{
		mode:   mode,
		kr:     kr,
		probe:  probe,
		file:   &fileBackend{path: filepath.Join(home, "credentials.json")},
		getenv: getenv,
		cache:  map[string]entry{},
	}
	return s, nil
}

// Home returns $XCLI_HOME, or ~/.config/xcli.
func Home(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if h := getenv("XCLI_HOME"); h != "" {
		return h, nil
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", &xerr.Error{Kind: xerr.KindError, Message: "cannot locate the home directory; set XCLI_HOME", Err: err}
	}
	return filepath.Join(u, ".config", "xcli"), nil
}

// defaultProbe decides whether the OS keyring is usable without touching
// any stored item where possible. On macOS go-keyring shells out to
// /usr/bin/security, so its presence is the test. Elsewhere a lookup of a
// key that never exists distinguishes "works, not found" from "no keyring".
func defaultProbe(k Keyring) error {
	if _, ok := k.(*securityKeyring); ok {
		_, err := os.Stat(securityPath) // never read an item just to probe
		return err
	}
	if _, ok := k.(goKeyring); ok && runtime.GOOS == "darwin" {
		_, err := os.Stat(securityPath)
		return err
	}
	_, err := k.Get(Service, "__xcli_probe__")
	if err == nil || errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

type entry struct {
	value  string
	source string
}

type store struct {
	mode   string
	kr     Keyring
	probe  func(Keyring) error
	file   *fileBackend
	getenv func(string) string

	mu        sync.Mutex
	lockErr   *xerr.Error // a keyring read failed; no further reads this process
	probed    bool
	krUsable  bool
	cache     map[string]entry
	fileCache map[string]string
	fileRead  bool
}

func (s *store) String() string { return "auth.Store{backend=" + s.Backend() + "}" }

// Format redacts: the cache holds secrets.
func (s *store) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(s.String())) }

func (s *store) useKeyring() bool {
	switch s.mode {
	case BackendKeyring:
		return true
	case BackendAuto:
		if !s.probed {
			s.probed = true
			s.krUsable = s.probe(s.kr) == nil
		}
		return s.krUsable
	}
	return false
}

func (s *store) useFile() bool {
	return s.mode == BackendFile || s.mode == BackendAuto
}

func (s *store) Backend() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.mode {
	case BackendAuto:
		if s.useKeyring() {
			return BackendKeyring
		}
		return BackendFile
	default:
		return s.mode
	}
}

func (s *store) envValue(key string) (string, bool) {
	name, ok := EnvVars[key]
	if !ok {
		return "", false
	}
	if isOAuth1Key(key) {
		for _, k := range OAuth1Keys {
			if s.getenv(EnvVars[k]) == "" {
				return "", false
			}
		}
	}
	v := s.getenv(name)
	return v, v != ""
}

func isOAuth1Key(key string) bool {
	for _, k := range OAuth1Keys {
		if k == key {
			return true
		}
	}
	return false
}

func validKey(key string) error {
	for _, k := range AllKeys {
		if k == key {
			return nil
		}
	}
	return xerr.Usagef("unknown credential key %q", key)
}

func (s *store) Get(key string) (string, error) {
	if err := validKey(key); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.cache[key]; ok {
		return e.value, nil
	}
	e, err := s.lookup(key)
	if err != nil {
		return "", err
	}
	s.cache[key] = e
	return e.value, nil
}

func (s *store) lookup(key string) (entry, error) {
	if v, ok := s.envValue(key); ok {
		return entry{v, BackendEnv}, nil
	}
	if s.useKeyring() {
		if s.lockErr != nil {
			// An earlier keyring read failed: fail fast (one attempt, at most
			// one dialog per process). The credential is unknown, not absent.
			return entry{}, s.lockErr
		}
		v, err := s.kr.Get(Service, key)
		switch {
		case err == nil && v != "":
			return entry{v, BackendKeyring}, nil
		case err == nil, errors.Is(err, keyring.ErrNotFound):
		default:
			var ke *KeychainUnreadableError
			if errors.As(err, &ke) {
				s.lockErr = keychainError(ke)
			} else {
				s.lockErr = genericKeyringError(key, err)
			}
			return entry{}, s.lockErr
		}
	}
	if s.useFile() {
		m, err := s.readFile()
		if err != nil {
			return entry{}, err
		}
		if v := m[key]; v != "" {
			return entry{v, BackendFile}, nil
		}
	}
	return entry{}, nil
}

func (s *store) readFile() (map[string]string, error) {
	if s.fileRead {
		return s.fileCache, nil
	}
	m, err := s.file.load()
	if err != nil {
		return nil, err
	}
	s.fileCache, s.fileRead = m, true
	return m, nil
}

func (s *store) Set(key, value string) error {
	if err := validKey(key); err != nil {
		return err
	}
	if value == "" {
		return s.Delete(key)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.mode == BackendEnv:
		return xerr.Authf("credential backend is env (XCLI_CRED_BACKEND=env): nothing can be stored; set %s in the environment instead", envHint(key))
	case s.useKeyring():
		if err := s.kr.Set(Service, key, value); err != nil {
			return &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("writing %q to the OS keyring failed: %s; set XCLI_CRED_BACKEND=file to store credentials in %s instead", key, safeErr(err), s.file.path), Err: err}
		}
		s.cache[key] = entry{value, BackendKeyring}
	default:
		m, err := s.readFile()
		if err != nil {
			return err
		}
		next := make(map[string]string, len(m)+1)
		for k, v := range m {
			next[k] = v
		}
		next[key] = value
		if err := s.file.save(next); err != nil {
			return err
		}
		s.fileCache = next
		s.cache[key] = entry{value, BackendFile}
	}
	// An environment value still wins on the next process; keep this one
	// consistent with that rule.
	if v, ok := s.envValue(key); ok {
		s.cache[key] = entry{v, BackendEnv}
	}
	return nil
}

func (s *store) Delete(key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cache, key)
	if s.mode == BackendEnv {
		return nil
	}
	if s.useKeyring() {
		if err := s.kr.Delete(Service, key); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("deleting %q from the OS keyring failed: %s", key, safeErr(err)), Err: err}
		}
	}
	if s.useFile() {
		m, err := s.readFile()
		if err != nil {
			return err
		}
		if _, ok := m[key]; ok {
			next := make(map[string]string, len(m))
			for k, v := range m {
				if k != key {
					next[k] = v
				}
			}
			if err := s.file.save(next); err != nil {
				return err
			}
			s.fileCache = next
		}
	}
	return nil
}

func (s *store) Source(key string) string {
	if _, err := s.Get(key); err != nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cache[key].source
}

func envHint(key string) string {
	if n, ok := EnvVars[key]; ok {
		return n
	}
	return "the matching X_* variable"
}

// safeErr returns an error's text with anything after a newline dropped
// (command output can be multi-line); go-keyring errors never carry values.
func safeErr(err error) string {
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return msg
}

// fileBackend is a 0600 JSON object of key -> value.
type fileBackend struct{ path string }

func (f *fileBackend) load() (map[string]string, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("reading credentials file %s failed", f.path), Err: err}
	}
	m := map[string]string{}
	if len(strings.TrimSpace(string(b))) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(b, &m); err != nil {
		// Never echo the file's content (or the decoder's excerpt of it).
		return nil, xerr.Authf("credentials file %s is not a JSON object of strings; fix or delete it", f.path)
	}
	return m, nil
}

func (f *fileBackend) save(m map[string]string) error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("creating %s failed", dir), Err: err}
	}
	b, err := json.MarshalIndent(m, "", "  ") // map keys are sorted
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".credentials-*.json")
	if err != nil {
		return &xerr.Error{Kind: xerr.KindAuth, Message: fmt.Sprintf("writing credentials file in %s failed", dir), Err: err}
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		cleanup()
		return &xerr.Error{Kind: xerr.KindAuth, Message: "setting credentials file mode failed", Err: err}
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		cleanup()
		return &xerr.Error{Kind: xerr.KindAuth, Message: "writing credentials file failed", Err: err}
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return &xerr.Error{Kind: xerr.KindAuth, Message: "writing credentials file failed", Err: err}
	}
	if err := os.Rename(name, f.path); err != nil {
		cleanup()
		return &xerr.Error{Kind: xerr.KindAuth, Message: "replacing credentials file failed", Err: err}
	}
	return nil
}

// MemoryStore is an in-memory Store for tests and dry runs.
type MemoryStore struct {
	mu     sync.Mutex
	Values map[string]string
	// ReadOnly makes Set/Delete fail like the env backend.
	ReadOnly bool
}

// NewMemoryStore returns a MemoryStore holding a copy of values.
func NewMemoryStore(values map[string]string) *MemoryStore {
	m := &MemoryStore{Values: map[string]string{}}
	for k, v := range values {
		m.Values[k] = v
	}
	return m
}

func (m *MemoryStore) String() string { return "auth.MemoryStore{***}" }

// Format redacts values.
func (m *MemoryStore) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte(m.String())) }

func (m *MemoryStore) Get(key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Values[key], nil
}

func (m *MemoryStore) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ReadOnly {
		return xerr.Authf("credential store is read-only")
	}
	if m.Values == nil {
		m.Values = map[string]string{}
	}
	if value == "" {
		delete(m.Values, key)
	} else {
		m.Values[key] = value
	}
	return nil
}

func (m *MemoryStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ReadOnly {
		return xerr.Authf("credential store is read-only")
	}
	delete(m.Values, key)
	return nil
}

func (m *MemoryStore) Source(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Values[key] != "" {
		return "memory"
	}
	return ""
}

func (m *MemoryStore) Backend() string { return "memory" }

// LoadOAuth1 reads the four OAuth 1.0a values. Missing values leave the
// corresponding field empty (check Complete()).
func LoadOAuth1(s Store) (OAuth1Credentials, error) {
	var vals [4]string
	for i, k := range OAuth1Keys {
		v, err := s.Get(k)
		if err != nil {
			return OAuth1Credentials{}, err
		}
		vals[i] = v
	}
	return OAuth1Credentials{vals[0], vals[1], vals[2], vals[3]}, nil
}
