package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// State is a small JSON key/value file, $XCLI_HOME/state.json, for caches
// such as the authenticated user and handle -> id lookups. Writes are
// atomic (temp file + rename); the directory is created 0700 and the file
// 0600. A missing or corrupt file reads as empty.
type State struct {
	path     string
	mu       sync.Mutex
	readOnly bool // preview mode: Set refuses
}

// NewState returns the state stored in dir/state.json.
func NewState(dir string) *State {
	return &State{path: filepath.Join(dir, "state.json")}
}

// Path is the state file's location.
func (s *State) Path() string { return s.path }

func (s *State) read() map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	b, err := os.ReadFile(s.path)
	if err != nil {
		return m
	}
	if json.Unmarshal(b, &m) != nil {
		return map[string]json.RawMessage{}
	}
	return m
}

// Get decodes the value stored under key into v and reports whether it was
// present and decodable.
func (s *State) Get(key string, v any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.read()[key]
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
	m := s.read()
	if v == nil {
		delete(m, key)
	} else {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		m[key] = b
	}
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
