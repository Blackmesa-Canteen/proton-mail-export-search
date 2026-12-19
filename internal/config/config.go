// Package config persists the small amount of state pmf keeps between runs:
// recently opened export folders, saved queries and the last output directory.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

const (
	appDir    = "pmf"
	stateFile = "state.json"

	// MaxRecent is how many recent directories are remembered.
	MaxRecent = 10
)

// State is the content of state.json.
type State struct {
	RecentDirs   []string          `json:"recent_dirs"` // most recent first
	SavedQueries map[string]string `json:"saved_queries"`
	LastOutDir   string            `json:"last_out_dir"`
}

func empty() *State { return &State{SavedQueries: map[string]string{}} }

// xdgDir returns $<envVar>, or ~/<fallback> when it is unset. The XDG
// specification says relative values are invalid and must be ignored.
func xdgDir(envVar, fallback string) (string, error) {
	if dir := os.Getenv(envVar); filepath.IsAbs(dir) {
		return filepath.Join(dir, appDir), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: %s is not set and the home directory is unknown: %w", envVar, err)
	}
	return filepath.Join(home, fallback, appDir), nil
}

// Path returns the location of the state file.
func Path() (string, error) {
	dir, err := xdgDir("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, stateFile), nil
}

// CacheDir returns the directory for pmf's caches ($XDG_CACHE_HOME/pmf,
// falling back to ~/.cache/pmf). It does not create the directory.
func CacheDir() (string, error) {
	return xdgDir("XDG_CACHE_HOME", ".cache")
}

// Load reads the saved state. The returned State is always usable: a missing
// file gives an empty state and a nil error; an unreadable or corrupt file
// gives an empty state together with an error the caller may show (saving
// afterwards replaces the bad file).
func Load() (*State, error) {
	path, err := Path()
	if err != nil {
		return empty(), err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty(), nil
	}
	if err != nil {
		return empty(), fmt.Errorf("config: read state: %w", err)
	}
	s := empty()
	if err := json.Unmarshal(data, s); err != nil {
		return empty(), fmt.Errorf("config: %s is corrupt, starting with empty settings: %w", path, err)
	}
	if s.SavedQueries == nil { // the file said "saved_queries": null
		s.SavedQueries = map[string]string{}
	}
	if len(s.RecentDirs) > MaxRecent {
		s.RecentDirs = s.RecentDirs[:MaxRecent]
	}
	return s, nil
}

// Save writes the state atomically: a reader, or a crash halfway, sees either
// the old file or the new one, never a truncated mix.
func (s *State) Save() error {
	path, err := Path()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create config directory: %w", err)
	}
	// Same directory as the target so the rename cannot cross filesystems.
	// CreateTemp makes the file 0600, which is what we want to end up with:
	// recent paths and queries can reveal who the user corresponds with.
	tmp, err := os.CreateTemp(dir, stateFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("config: create temporary state file: %w", err)
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name()) // best effort; the write error is what matters
		return fmt.Errorf("config: save state: %w", err)
	}
	return nil
}

// AddRecent moves dir to the front of RecentDirs, dropping an earlier entry
// for the same path and anything beyond MaxRecent.
func (s *State) AddRecent(dir string) {
	if dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	s.RecentDirs = slices.DeleteFunc(s.RecentDirs, func(d string) bool { return filepath.Clean(d) == dir })
	s.RecentDirs = slices.Insert(s.RecentDirs, 0, dir)
	if len(s.RecentDirs) > MaxRecent {
		s.RecentDirs = s.RecentDirs[:MaxRecent]
	}
}

// SaveQuery stores q under name, replacing a query of the same name.
func (s *State) SaveQuery(name, q string) {
	if s.SavedQueries == nil {
		s.SavedQueries = map[string]string{}
	}
	s.SavedQueries[name] = q
}

// DeleteQuery removes the saved query called name, if there is one.
func (s *State) DeleteQuery(name string) {
	delete(s.SavedQueries, name)
}
