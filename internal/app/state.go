package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/omriariav/xcli/internal/xerr"
)

// State is a small JSON key/value file, $XCLI_HOME/state.json, for caches
// such as the authenticated user and handle -> id lookups. Writes are
// atomic (temp file + rename); the directory is created 0700 and the file
// 0600. A missing or corrupt file reads as empty.
type State struct {
	path     string
	mu       sync.Mutex
	readOnly bool // preview mode: writes refused
}

// NewState returns the state stored in dir/state.json.
func NewState(dir string) *State {
	return &State{path: filepath.Join(dir, "state.json")}
}

// Path is the state file's location.
func (s *State) Path() string { return s.path }

func (s *State) read() (map[string]json.RawMessage, error) {
	m := map[string]json.RawMessage{}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]json.RawMessage{}, nil
	}
	return m, nil
}

// Get decodes the value stored under key into v and reports whether it was
// present and decodable.
func (s *State) Get(key string, v any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, _ := s.read()
	raw, ok := m[key]
	if !ok {
		return false
	}
	return json.Unmarshal(raw, v) == nil
}

// Set stores v under key. A nil v deletes the key.
func (s *State) Set(key string, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		return PreviewRefusal("writes the state file")
	}
	m, err := s.read()
	if err != nil {
		return err
	}
	if v == nil {
		delete(m, key)
	} else {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		m[key] = b
	}
	return s.write(m)
}

// ClearIdentity removes all cached identities, including the old scheme-less key,
// in one update. Leave handle lookups and bookmark history alone.
func (s *State) ClearIdentity() error {
	if err := s.clearMe(); err != nil {
		return (&xerr.Error{Kind: xerr.KindError, Message: "could not clear the cached identity in state.json", Err: err}).
			With("fix", "Make sure state.json is a readable file and its directory is writable, then retry the auth command.")
	}
	return nil
}

func (s *State) clearMe() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readOnly {
		return PreviewRefusal("writes the state file")
	}
	m, err := s.read()
	if err != nil {
		return err
	}
	before := len(m)
	for k := range m {
		if k == "me" || strings.HasPrefix(k, "me:") {
			delete(m, k)
		}
	}
	if len(m) == before {
		return nil
	}
	return s.write(m)
}

// write replaces the state file while the caller holds s.mu.
func (s *State) write(m map[string]json.RawMessage) error {
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}
