package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// isolate points every directory the package could touch into a temp dir.
func isolate(t *testing.T) (configHome, cacheHome string) {
	t.Helper()
	base := t.TempDir()
	configHome = filepath.Join(base, "config")
	cacheHome = filepath.Join(base, "cache")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("HOME", filepath.Join(base, "home"))
	return configHome, cacheHome
}

func TestLoadMissingFile(t *testing.T) {
	configHome, _ := isolate(t)
	s, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s == nil || len(s.RecentDirs) != 0 || s.SavedQueries == nil || len(s.SavedQueries) != 0 || s.LastOutDir != "" {
		t.Errorf("state = %+v, want empty and usable", s)
	}
	if _, err := os.Stat(configHome); !os.IsNotExist(err) {
		t.Error("Load created something on disk")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	configHome, _ := isolate(t)
	s, _ := Load()
	s.AddRecent("/mail/a")
	s.AddRecent("/mail/b")
	s.SaveQuery("蔬菜", `vege,acme.com -newsletter "john smith"`)
	s.SaveQuery("recent", "after:2026-11")
	s.LastOutDir = "/tmp/export"
	if err := s.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	path := filepath.Join(configHome, "pmf", "state.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("state.json mode = %v, want 0600", info.Mode().Perm())
	}
	if dir, _ := os.Stat(filepath.Dir(path)); dir.Mode().Perm() != 0o700 {
		t.Errorf("config dir mode = %v, want 0700", dir.Mode().Perm())
	}
	if p, _ := Path(); p != path {
		t.Errorf("Path() = %s, want %s", p, path)
	}

	got, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, s) {
		t.Errorf("round trip: got %+v, want %+v", got, s)
	}

	// Saving again replaces the file and leaves no temporary files behind.
	got.DeleteQuery("recent")
	got.LastOutDir = "/elsewhere"
	if err := got.Save(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Errorf("config dir contains %v, want only state.json", entries)
	}
	again, _ := Load()
	if _, ok := again.SavedQueries["recent"]; ok || again.LastOutDir != "/elsewhere" || len(again.SavedQueries) != 1 {
		t.Errorf("second save not reflected: %+v", again)
	}
}

func TestSaveKeepsRestrictivePermissions(t *testing.T) {
	configHome, _ := isolate(t)
	path := filepath.Join(configHome, "pmf", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// An older, world-readable file must not pass its mode on.
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode after save = %v, want 0600", info.Mode().Perm())
	}
}

func TestLoadCorruptFile(t *testing.T) {
	configHome, _ := isolate(t)
	path := filepath.Join(configHome, "pmf", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{`{"recent_dirs": ["/a"`, `not json`, ``, `{"recent_dirs": "oops"}`, `[]`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load()
		if err == nil {
			t.Errorf("Load of %q: no error", content)
		} else if !strings.Contains(err.Error(), path) {
			t.Errorf("error %q should name the file", err)
		}
		if s == nil || len(s.RecentDirs) != 0 || s.SavedQueries == nil || len(s.SavedQueries) != 0 {
			t.Errorf("Load of %q: state = %+v, want empty and usable", content, s)
		}
	}
	// The empty state can be used and saved, which repairs the file.
	s, _ := Load()
	s.SaveQuery("q", "x")
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(); err != nil || got.SavedQueries["q"] != "x" {
		t.Errorf("after repair: %+v, %v", got, err)
	}
}

func TestLoadTolerantOfShape(t *testing.T) {
	configHome, _ := isolate(t)
	path := filepath.Join(configHome, "pmf", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for i := range 15 {
		dirs = append(dirs, fmt.Sprintf(`"/d%d"`, i))
	}
	content := `{"recent_dirs": [` + strings.Join(dirs, ",") + `], "saved_queries": null, "future_field": 1}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(s.RecentDirs) != MaxRecent || s.RecentDirs[0] != "/d0" {
		t.Errorf("RecentDirs = %v", s.RecentDirs)
	}
	s.SaveQuery("a", "b") // must not panic on the null map
}

func TestAddRecent(t *testing.T) {
	var s State
	s.AddRecent("/a")
	s.AddRecent("/b")
	s.AddRecent("/c")
	s.AddRecent("/a/") // same directory, different spelling
	s.AddRecent("")
	if want := []string{"/a", "/c", "/b"}; !slices.Equal(s.RecentDirs, want) {
		t.Errorf("RecentDirs = %v, want %v", s.RecentDirs, want)
	}
	s.AddRecent("/a")
	if want := []string{"/a", "/c", "/b"}; !slices.Equal(s.RecentDirs, want) {
		t.Errorf("re-adding the head changed the list: %v", s.RecentDirs)
	}
	for i := range 20 {
		s.AddRecent(fmt.Sprintf("/dir%02d", i))
	}
	if len(s.RecentDirs) != MaxRecent || MaxRecent != 10 {
		t.Fatalf("len = %d, want 10", len(s.RecentDirs))
	}
	if s.RecentDirs[0] != "/dir19" || s.RecentDirs[9] != "/dir10" {
		t.Errorf("RecentDirs = %v", s.RecentDirs)
	}
	s.AddRecent("/dir12")
	if s.RecentDirs[0] != "/dir12" || len(s.RecentDirs) != 10 || s.RecentDirs[9] != "/dir10" ||
		slices.Index(s.RecentDirs[1:], "/dir12") != -1 {
		t.Errorf("after bumping an existing entry: %v", s.RecentDirs)
	}
}

func TestQueries(t *testing.T) {
	var s State // nil map
	s.DeleteQuery("nothing")
	s.SaveQuery("a", "one")
	s.SaveQuery("a", "two")
	s.SaveQuery("b", "three")
	if want := map[string]string{"a": "two", "b": "three"}; !reflect.DeepEqual(s.SavedQueries, want) {
		t.Errorf("SavedQueries = %v, want %v", s.SavedQueries, want)
	}
	s.DeleteQuery("a")
	s.DeleteQuery("missing")
	if want := map[string]string{"b": "three"}; !reflect.DeepEqual(s.SavedQueries, want) {
		t.Errorf("SavedQueries = %v, want %v", s.SavedQueries, want)
	}
}

func TestDirectoriesAndFallbacks(t *testing.T) {
	_, cacheHome := isolate(t)
	home := os.Getenv("HOME")

	if got, err := CacheDir(); err != nil || got != filepath.Join(cacheHome, "pmf") {
		t.Errorf("CacheDir() = %q, %v", got, err)
	}
	if _, err := os.Stat(cacheHome); !os.IsNotExist(err) {
		t.Error("CacheDir created the directory")
	}

	// Unset and relative values both fall back to the home directory.
	for _, v := range []string{"", "relative/dir"} {
		t.Setenv("XDG_CONFIG_HOME", v)
		t.Setenv("XDG_CACHE_HOME", v)
		if got, err := CacheDir(); err != nil || got != filepath.Join(home, ".cache", "pmf") {
			t.Errorf("XDG_CACHE_HOME=%q: CacheDir() = %q, %v", v, got, err)
		}
		if got, err := Path(); err != nil || got != filepath.Join(home, ".config", "pmf", "state.json") {
			t.Errorf("XDG_CONFIG_HOME=%q: Path() = %q, %v", v, got, err)
		}
	}
	s, _ := Load()
	s.LastOutDir = "/x"
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "pmf", "state.json")); err != nil {
		t.Errorf("fallback location not written: %v", err)
	}
}

func TestSaveReportsFailure(t *testing.T) {
	configHome, _ := isolate(t)
	// A file where the directory should be makes the save impossible.
	if err := os.WriteFile(configHome, []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&State{}).Save(); err == nil {
		t.Error("Save succeeded although the config directory cannot exist")
	}
	if _, err := Load(); err == nil {
		t.Error("Load should report an unreadable state file")
	}
}
