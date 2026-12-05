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
	if s.Theme != "system" || s.Quality != "balanced" || s.FPS != 10 {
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
