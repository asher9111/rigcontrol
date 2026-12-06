package update

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func updateViewer(s *Stager, body []byte, sha string) (ViewerResult, error) {
	return s.UpdateViewer(context.Background(), bytes.NewReader(body), int64(len(body)), sha)
}

// onlyFiles fails unless dir holds exactly these files with these contents.
func onlyFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range es {
		got[e.Name()] = content(t, filepath.Join(dir, e.Name()))
	}
	if len(got) != len(want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	for n, c := range want {
		if got[n] != c {
			t.Fatalf("files = %v, want %v", got, want)
		}
	}
}

func TestUpdateViewer_ReplacesTheViewer(t *testing.T) {
	s, l, dir := newStager(t)
	write(t, filepath.Join(dir, ViewerExe), "old viewer")
	res, err := updateViewer(s, []byte("new viewer"), shaOf([]byte("new viewer")))
	if err != nil || res != (ViewerResult{}) {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	onlyFiles(t, dir, map[string]string{ViewerExe: "new viewer"})
	if len(l.all()) != 0 {
		t.Fatalf("launched %v: a viewer update restarts nothing", l.all())
	}
}

func TestUpdateViewer_InstallsAMissingViewer(t *testing.T) {
	s, _, dir := newStager(t)
	if _, err := updateViewer(s, []byte("viewer"), shaOf([]byte("viewer"))); err != nil {
		t.Fatal(err)
	}
	onlyFiles(t, dir, map[string]string{ViewerExe: "viewer"})
}

func TestUpdateViewer_UpToDate(t *testing.T) {
	s, _, dir := newStager(t)
	write(t, filepath.Join(dir, ViewerExe), "same")
	res, err := updateViewer(s, []byte("same"), shaOf([]byte("same")))
	if err != nil || !res.UpToDate {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	onlyFiles(t, dir, map[string]string{ViewerExe: "same"})
}

func TestUpdateViewer_ShaMismatchKeepsTheOldOne(t *testing.T) {
	s, _, dir := newStager(t)
	write(t, filepath.Join(dir, ViewerExe), "old viewer")
	_, err := updateViewer(s, []byte("damaged"), shaOf([]byte("new viewer")))
	if !errors.Is(err, ErrShaMismatch) {
		t.Fatalf("err = %v", err)
	}
	onlyFiles(t, dir, map[string]string{ViewerExe: "old viewer"})
}

func TestUpdateViewer_RefusedUnlessService(t *testing.T) {
	s, _, dir := newStager(t)
	s.o.IsService = func() bool { return false }
	if _, err := updateViewer(s, []byte("v"), shaOf([]byte("v"))); !errors.Is(err, ErrNotService) {
		t.Fatalf("err = %v", err)
	}
	onlyFiles(t, dir, map[string]string{})
}

func TestUpdateViewer_TooLarge(t *testing.T) {
	s, _, _ := newStager(t)
	_, err := s.UpdateViewer(context.Background(), bytes.NewReader(nil), MaxSize+1, shaOf(nil))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// A viewer window that is open holds rc-viewer.exe: the file is moved aside
// (Windows allows renaming a running exe), the new one takes its place, and
// the window keeps running the old one until it is closed. The next upload
// deletes what was moved aside.
func TestUpdateViewer_RunningViewerMovedAside(t *testing.T) {
	s, _, dir := newStager(t)
	cur := filepath.Join(dir, ViewerExe)
	write(t, cur, "running viewer")
	s.fs = &onceBusy{busyFS: busyFS{busy: cur}}
	res, err := updateViewer(s, []byte("new viewer"), shaOf([]byte("new viewer")))
	if err != nil || !res.InUse || res.UpToDate {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if content(t, cur) != "new viewer" {
		t.Fatalf("viewer = %q", content(t, cur))
	}
	ms, _ := filepath.Glob(filepath.Join(dir, trashPattern))
	if len(ms) != 1 || content(t, ms[0]) != "running viewer" {
		t.Fatalf("moved aside = %v", ms)
	}

	s.fs = OSFS{}
	if _, err := updateViewer(s, []byte("newer"), shaOf([]byte("newer"))); err != nil {
		t.Fatal(err)
	}
	onlyFiles(t, dir, map[string]string{ViewerExe: "newer"})
}
