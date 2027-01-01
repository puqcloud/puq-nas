// SPDX-License-Identifier: GPL-3.0-or-later

package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/puqcloud/puq-nas/internal/fsutil"
)

// SecretString wraps a sensitive string and prevents accidental leakage in logs or JSON marshaling.
type SecretString string

// String redacts the secret when formatted.
func (s SecretString) String() string {
	if s == "" {
		return ""
	}
	return "[REDACTED]"
}

// GoString redacts the secret in %#v formatting.
func (s SecretString) GoString() string {
	return s.String()
}

// MarshalJSON redacts the secret when serialized in API responses.
func (s SecretString) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.String())
}

// Raw returns the underlying secret value.
func (s SecretString) Raw() string {
	return string(s)
}

// Store persists keyed secrets (e.g. PBS passwords/tokens) in a 0600 vault-backed file or via vault callbacks.
type Store struct {
	mu        sync.RWMutex
	path      string
	readHook  func() ([]byte, error)
	writeHook func([]byte) error
	data      map[string]string
}

// NewStore opens or initializes a secret store at path.
func NewStore(path string) (*Store, error) {
	return NewStoreWithVault(path, nil, nil)
}

// NewStoreWithVault opens a secret store backed by optional readHook/writeHook (e.g. vault.luks) or path fallback.
func NewStoreWithVault(path string, readHook func() ([]byte, error), writeHook func([]byte) error) (*Store, error) {
	clean := filepath.Clean(path)
	if (clean == "" || clean == ".") && readHook == nil {
		return nil, errors.New("secrets store path is required")
	}
	s := &Store{
		path:      clean,
		readHook:  readHook,
		writeHook: writeHook,
		data:      make(map[string]string),
	}
	if readHook != nil {
		raw, err := readHook()
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read secrets vault: %w", err)
			}
			return s, nil
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &s.data); uerr != nil {
				return nil, fmt.Errorf("parse secrets vault JSON: %w", uerr)
			}
		}
		return s, nil
	}
	if clean != "" && clean != "." {
		raw, err := os.ReadFile(clean)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read secrets file: %w", err)
			}
			return s, nil
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if uerr := json.Unmarshal(raw, &s.data); uerr != nil {
				return nil, fmt.Errorf("parse secrets JSON: %w", uerr)
			}
		}
	}
	return s, nil
}

// Set stores or updates a secret under key.
func (s *Store) Set(key, val string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if val == "" {
		delete(s.data, key)
	} else {
		s.data[key] = val
	}
	return s.saveLocked()
}

// Get retrieves a secret under key.
func (s *Store) Get(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok && v != ""
}

// Delete removes a secret under key.
func (s *Store) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return s.saveLocked()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	if s.writeHook != nil {
		return s.writeHook(raw)
	}
	return fsutil.WriteFileAtomic(s.path, raw, 0o600)
}
