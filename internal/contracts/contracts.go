// Package contracts loads pinned Hubject/GIREVE OpenAPI/AsyncAPI contracts and profiles from .contracts/ or EV_PNC_CONTRACTS_DIR.
package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Store caches loaded contracts and profiles for a given contracts directory.
type Store struct {
	Dir   string
	mu    sync.RWMutex
	cache map[string]map[string]any
}

// ResolveDir locates EV_PNC_CONTRACTS_DIR or .contracts/ walking upward from startDir.
func ResolveDir(startDir string) (string, error) {
	if env := strings.TrimSpace(os.Getenv("EV_PNC_CONTRACTS_DIR")); env != "" {
		if st, err := os.Stat(filepath.Join(env, "_sources")); err == nil && st.IsDir() {
			return env, nil
		}
		return "", fmt.Errorf("EV_PNC_CONTRACTS_DIR=%q lacks _sources", env)
	}
	dir := strings.TrimSpace(startDir)
	if dir == "" {
		if wd, err := os.Getwd(); err == nil {
			dir = wd
		}
	}
	for i := 0; i < 6; i++ {
		cand := filepath.Join(dir, ".contracts")
		if st, err := os.Stat(filepath.Join(cand, "_sources")); err == nil && st.IsDir() {
			return cand, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("no hub-contracts checkout found under %s; run `make contracts` or set EV_PNC_CONTRACTS_DIR", startDir)
}

// Open resolves the contracts directory and creates a cached Store.
func Open(startDir string) (*Store, error) {
	dir, err := ResolveDir(startDir)
	if err != nil {
		return nil, err
	}
	return &Store{Dir: dir, cache: map[string]map[string]any{}}, nil
}

// Source loads a pinned contract under _sources/.
func (s *Store) Source(name string) (map[string]any, error) {
	return s.load(filepath.Join(s.Dir, "_sources", name))
}

// Profile loads a hub profile under profiles/.
func (s *Store) Profile(name string) (map[string]any, error) {
	return s.load(filepath.Join(s.Dir, "profiles", name))
}

// SourceSHA256 reads the recorded SHA-256 digest from _sources/SHA256SUMS.
func (s *Store) SourceSHA256(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.Dir, "_sources", "SHA256SUMS"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == name {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("no SHA256SUMS entry for %s", name)
}

// ProfileSHA256 computes the live SHA-256 digest of a profile file.
func (s *Store) ProfileSHA256(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.Dir, "profiles", name))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Store) load(path string) (map[string]any, error) {
	s.mu.RLock()
	if cached, ok := s.cache[path]; ok {
		s.mu.RUnlock()
		return cached, nil
	}
	s.mu.RUnlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if strings.HasSuffix(path, ".json") {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	} else {
		if err := yaml.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	s.mu.Lock()
	s.cache[path] = out
	s.mu.Unlock()
	return out, nil
}
