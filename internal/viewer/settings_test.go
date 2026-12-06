package viewer

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSettings_RoundTripAndCorruptFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "viewer.json")
	s, err := LoadSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().Theme != "system" || s.Snapshot().Quality != "balanced" || s.Snapshot().FPS != 10 {
		t.Fatalf("defaults: %+v", s.Snapshot())
	}
	s.Apply("dark", "sharp", 20)
	s.Apply("bogus", "bogus", 7) // invalid values are ignored
	s.SetWindow("main", Rect{X: 1, Y: 2, W: 800, H: 600})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	s2, err := LoadSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	if g := s2.Snapshot(); g.Theme != "dark" || g.Quality != "sharp" || g.FPS != 20 || g.Windows["main"] != (Rect{1, 2, 800, 600}) {
		t.Fatalf("round trip: %+v", g)
	}

	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, err := LoadSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	if g := s3.Snapshot(); g.Theme != "system" || g.FPS != 10 {
		t.Fatalf("corrupt file should give defaults: %+v", g)
	}
	if b, err := os.ReadFile(p + ".bak"); err != nil || string(b) != "{not json" {
		t.Fatalf(".bak: %q %v", b, err)
	}
}

func TestSettings_SaveMergesOtherWindows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "viewer.json")
	a, _ := LoadSettings(p)
	b, _ := LoadSettings(p)
	a.Apply("dark", "", 0)
	b.Apply("", "sharp", 0)
	b.SetWindow("files", Rect{W: 500, H: 400})
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}
	if err := b.Save(); err != nil {
		t.Fatal(err)
	}
	c, _ := LoadSettings(p)
	if g := c.Snapshot(); g.Theme != "dark" || g.Quality != "sharp" || g.Windows["files"].W != 500 {
		t.Fatalf("merge lost a change: %+v", g)
	}
	if m, _ := filepath.Glob(filepath.Join(filepath.Dir(p), "*.tmp")); len(m) != 0 {
		t.Fatalf("temp files left: %v", m)
	}
}

func TestSettings_FPSChoices(t *testing.T) {
	s, err := LoadSettings(filepath.Join(t.TempDir(), "viewer.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fps := range []int{5, 10, 20, 30} {
		s.Apply("", "", fps)
		if got := s.Snapshot().FPS; got != fps {
			t.Errorf("Apply(fps %d): FPS = %d", fps, got)
		}
	}
	s.Apply("", "", 60) // not offered: ignored
	if got := s.Snapshot().FPS; got != 30 {
		t.Errorf("Apply(fps 60): FPS = %d, want 30 kept", got)
	}
}
