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
	FPS     int             `json:"fps"`     // 5 | 10 | 20 | 30
	Windows map[string]Rect `json:"windows"`
}

// Settings is the viewer's preferences, safe for concurrent use. Several
// viewer processes share one file: Save re-reads it and writes back only the
// fields this process changed.
type Settings struct {
	mu    sync.Mutex
	path  string
	d     SettingsData
	dirty struct {
		theme, quality, fps bool
		windows             map[string]bool
	}
}

func defaultData() SettingsData {
	return SettingsData{Theme: "system", Quality: "balanced", FPS: 10, Windows: map[string]Rect{}}
}

// DefaultSettingsPath is %APPDATA%\RigControl\viewer.json.
func DefaultSettingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "RigControl", "viewer.json")
}

// readData parses path; ok is false when the file is missing or corrupt
// (a corrupt one is kept as path+".bak").
func readData(path string) (d SettingsData, ok bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultData(), false, nil
	}
	if err != nil {
		return d, false, err
	}
	var in SettingsData
	if err := json.Unmarshal(b, &in); err != nil {
		_ = os.WriteFile(path+".bak", b, 0o600)
		return defaultData(), false, nil
	}
	d = defaultData()
	applyValid(&d, in.Theme, in.Quality, in.FPS)
	for k, v := range in.Windows {
		d.Windows[k] = v
	}
	return d, true, nil
}

// LoadSettings reads path. A missing file yields the defaults; a corrupt one
// yields the defaults too and is kept as path+".bak".
func LoadSettings(path string) (*Settings, error) {
	d, _, err := readData(path)
	if err != nil {
		return nil, err
	}
	s := &Settings{path: path, d: d}
	s.dirty.windows = map[string]bool{}
	return s, nil
}

func applyValid(d *SettingsData, theme, quality string, fps int) (th, q, f bool) {
	switch theme {
	case "system", "light", "dark":
		d.Theme, th = theme, true
	}
	switch quality {
	case "fast", "balanced", "sharp":
		d.Quality, q = quality, true
	}
	switch fps {
	case 5, 10, 20, 30:
		d.FPS, f = fps, true
	}
	return
}

// Apply sets the fields that hold a valid value and ignores the rest.
func (s *Settings) Apply(theme, quality string, fps int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	th, q, f := applyValid(&s.d, theme, quality, fps)
	s.dirty.theme = s.dirty.theme || th
	s.dirty.quality = s.dirty.quality || q
	s.dirty.fps = s.dirty.fps || f
}

// Snapshot returns a copy safe to marshal.
func (s *Settings) Snapshot() SettingsData {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot()
}

func (s *Settings) snapshot() SettingsData {
	w := make(map[string]Rect, len(s.d.Windows))
	for k, v := range s.d.Windows {
		w[k] = v
	}
	out := s.d
	out.Windows = w
	return out
}

// SetWindow remembers the rectangle of a window kind.
func (s *Settings) SetWindow(kind string, r Rect) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Windows[kind] = r
	s.dirty.windows[kind] = true
}

// Save merges this process's changes into the file and writes it atomically.
func (s *Settings) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	merged, _, err := readData(s.path)
	if err != nil {
		merged = defaultData()
	}
	if s.dirty.theme {
		merged.Theme = s.d.Theme
	}
	if s.dirty.quality {
		merged.Quality = s.d.Quality
	}
	if s.dirty.fps {
		merged.FPS = s.d.FPS
	}
	for k := range s.dirty.windows {
		merged.Windows[k] = s.d.Windows[k]
	}
	b, err := json.MarshalIndent(&merged, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "viewer-*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(f.Name())
		return werr
	}
	if err := os.Rename(f.Name(), s.path); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	// Adopt what other windows saved, keeping our own pending values.
	s.d = merged
	s.dirty.theme, s.dirty.quality, s.dirty.fps = false, false, false
	s.dirty.windows = map[string]bool{}
	return nil
}
