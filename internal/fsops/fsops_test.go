package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p string, age time.Duration, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-age)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func TestList_GlobNewerRecursive(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	write(t, filepath.Join(root, "a.fits"), time.Hour, now)
	write(t, filepath.Join(root, "b.fits"), 30*time.Hour, now)
	write(t, filepath.Join(root, "sub", "c.FITS"), 2*time.Hour, now)
	write(t, filepath.Join(root, "d.txt"), time.Minute, now)

	got, err := List(root, ListOptions{Glob: "*.fits", Newer: 18 * time.Hour, Recursive: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	var rel []string
	for _, e := range got {
		r, _ := filepath.Rel(root, e.Path)
		rel = append(rel, filepath.ToSlash(r))
		if e.IsDir {
			t.Errorf("dir listed in recursive mode: %s", e.Path)
		}
	}
	want := []string{"a.fits"}
	if caseInsensitive { // glob is case-insensitive only on Windows
		want = append(want, "sub/c.FITS")
	}
	if strings.Join(rel, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", rel, want)
	}
}

func TestList_NonRecursiveListsDirs(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	write(t, filepath.Join(root, "sub", "c.fits"), time.Hour, now)
	write(t, filepath.Join(root, "a.fits"), time.Hour, now)
	got, err := List(root, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a.fits" || got[1].Name != "sub" || !got[1].IsDir {
		t.Fatalf("got %+v", got)
	}
	if got[0].Mtime.Location() != time.UTC {
		t.Error("mtime not UTC")
	}
}

func TestList_Errors(t *testing.T) {
	if _, err := List(filepath.Join(t.TempDir(), "nope"), ListOptions{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
}

func TestList_LongPath(t *testing.T) {
	root := t.TempDir()
	dir := root
	for len(dir) < 300 {
		dir = filepath.Join(dir, strings.Repeat("d", 50))
	}
	if err := os.MkdirAll(LongPath(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "f.fits")
	if err := os.WriteFile(LongPath(f), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := List(dir, ListOptions{})
	if err != nil || len(got) != 1 || got[0].Name != "f.fits" {
		t.Fatalf("list: %v %+v", err, got)
	}
	e, err := Stat(f)
	if err != nil || e.Size != 5 || e.Path != f {
		t.Fatalf("stat: %v %+v", err, e)
	}
}

func TestMove_RefusesExisting(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	a, b, c := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c")
	write(t, a, 0, now)
	write(t, b, 0, now)
	if err := Move(a, b); !errors.Is(err, ErrExists) {
		t.Fatalf("got %v", err)
	}
	if err := Move(a, c); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Error("src still exists")
	}
}

func TestMkdirRemove(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "x", "y")
	if err := Mkdir(d); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d, "f"), 0, time.Now())
	if err := Remove(filepath.Join(root, "x"), false); err == nil {
		t.Error("non-recursive remove of non-empty dir succeeded")
	}
	if err := Remove(filepath.Join(root, "x"), true); err != nil {
		t.Fatal(err)
	}
	if err := Remove(filepath.Join(root, "x"), true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
	if err := Remove(filepath.VolumeName(root)+string(filepath.Separator), false); !errors.Is(err, ErrVolumeRoot) {
		t.Fatalf("volume root: %v", err)
	}
}
