package viewer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Rect is a remembered window position and size.
type Rect struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// SettingsData is the persisted shape of viewer.json.
type SettingsData struct {
	Theme   string          `json:"theme"`   // system | light | dark
	Quality string          `json:"quality"` // fast | balanced | sharp
	FPS     int             `json:"fps"`     // 5 | 10 | 20
	Windows map[string]Rect `json:"windows"`
}

// Settings is the viewer's preferences, safe for concurrent use.
type Settings struct {
	SettingsData
	mu   sync.Mutex
	path string
}

func defaultSettings(path string) *Settings {
	return &Settings{SettingsData: SettingsData{Theme: "system", Quality: "balanced", FPS: 10, Windows: map[string]Rect{}}, path: path}
}

// DefaultSettingsPath is %APPDATA%\RigControl\viewer.json.
func DefaultSettingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "RigControl", "viewer.json")
}

// LoadSettings reads path. A missing file yields the defaults; a corrupt one
// yields the defaults too and is kept as path+".bak".
func LoadSettings(path string) (*Settings, error) {
	s := defaultSettings(path)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var in SettingsData
	if err := json.Unmarshal(b, &in); err != nil {
		_ = os.WriteFile(path+".bak", b, 0o600)
		return s, nil
	}
	s.Apply(in.Theme, in.Quality, in.FPS)
	if in.Windows != nil {
		s.Windows = in.Windows
	}
	return s, nil
}

// Apply sets the fields that hold a valid value and ignores the rest.
func (s *Settings) Apply(theme, quality string, fps int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch theme {
	case "system", "light", "dark":
		s.Theme = theme
	}
	switch quality {
	case "fast", "balanced", "sharp":
		s.Quality = quality
	}
	switch fps {
	case 5, 10, 20:
		s.FPS = fps
	}
}

// Snapshot returns a copy safe to marshal.
func (s *Settings) Snapshot() SettingsData {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := make(map[string]Rect, len(s.Windows))
	for k, v := range s.Windows {
		w[k] = v
	}
	return SettingsData{Theme: s.Theme, Quality: s.Quality, FPS: s.FPS, Windows: w}
}

// SetWindow remembers the rectangle of a window kind.
func (s *Settings) SetWindow(kind string, r Rect) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Windows[kind] = r
}

// Save writes the settings atomically.
func (s *Settings) Save() error {
	snap := s.Snapshot()
	b, err := json.MarshalIndent(&snap, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
