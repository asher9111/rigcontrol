package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type launch struct {
	exe  string
	args []string
}

type launches struct {
	mu  sync.Mutex
	got []launch
	err error
}

func (l *launches) launch(exe string, args []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, launch{exe, args})
	return l.err
}

func (l *launches) all() []launch {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.got)
}

// newStager is a Stager on a temp install dir that believes it runs as the
// service and never launches anything for real.
func newStager(t *testing.T) (*Stager, *launches, string) {
	t.Helper()
	dir := t.TempDir()
	l := &launches{}
	s := New(Options{
		Dir: dir, DataDir: `C:\ProgramData\RigControl`, Service: "RigControlTest",
		IsService: func() bool { return true },
		SelfSHA:   func() string { return shaOf([]byte("running")) },
		Launch:    l.launch,
	})
	return s, l, dir
}

func stage(s *Stager, body []byte, sha string) (bool, error) {
	return s.Stage(context.Background(), bytes.NewReader(body), int64(len(body)), sha, "v1.2.3")
}

func TestStage_StagesAndLaunchesHelper(t *testing.T) {
	s, l, dir := newStager(t)
	body := []byte("new rc.exe")
	sha := shaOf(body)
	upToDate, err := stage(s, body, strings.ToUpper(sha))
	if err != nil || upToDate {
		t.Fatalf("Stage = %v, %v", upToDate, err)
	}
	if got := content(t, filepath.Join(dir, NewExe)); got != string(body) {
		t.Errorf("rc.new.exe = %q", got)
	}
	if got := content(t, filepath.Join(dir, partExe)); got != "<missing>" {
		t.Errorf("partial file left: %q", got)
	}
	ls := l.all()
	if len(ls) != 1 {
		t.Fatalf("launches: %+v", ls)
	}
	want := []string{"service", "swap", "--service", "RigControlTest", "--dir", dir,
		"--expect-version", "v1.2.3", "--expect-sha", sha, "--data-dir", `C:\ProgramData\RigControl`}
	if ls[0].exe != filepath.Join(dir, NewExe) || !slices.Equal(ls[0].args, want) {
		t.Errorf("launched %s %q\nwant      %s %q", ls[0].exe, ls[0].args, filepath.Join(dir, NewExe), want)
	}
}

func TestStage_ShaMismatchDeletesUpload(t *testing.T) {
	s, l, dir := newStager(t)
	_, err := stage(s, []byte("tampered"), shaOf([]byte("original")))
	if !errors.Is(err, ErrShaMismatch) {
		t.Fatalf("err = %v, want ErrShaMismatch", err)
	}
	for _, n := range []string{NewExe, partExe} {
		if got := content(t, filepath.Join(dir, n)); got != "<missing>" {
			t.Errorf("%s left behind: %q", n, got)
		}
	}
	if len(l.all()) != 0 {
		t.Error("helper launched")
	}
}

func TestStage_NotService(t *testing.T) {
	s, l, dir := newStager(t)
	s.o.IsService = func() bool { return false }
	body := []byte("new")
	if _, err := stage(s, body, shaOf(body)); !errors.Is(err, ErrNotService) {
		t.Fatalf("err = %v, want ErrNotService", err)
	}
	if got := content(t, filepath.Join(dir, NewExe)); got != "<missing>" || len(l.all()) != 0 {
		t.Errorf("staged %q / launched %v", got, l.all())
	}
}

func TestStage_UpToDate(t *testing.T) {
	s, l, dir := newStager(t)
	body := []byte("running")
	upToDate, err := stage(s, body, shaOf(body))
	if err != nil || !upToDate {
		t.Fatalf("Stage = %v, %v; want up to date", upToDate, err)
	}
	if got := content(t, filepath.Join(dir, NewExe)); got != "<missing>" || len(l.all()) != 0 {
		t.Errorf("staged %q / launched %v", got, l.all())
	}
}

func TestStage_TooLarge(t *testing.T) {
	s, _, dir := newStager(t)
	if _, err := s.Stage(context.Background(), strings.NewReader(""), MaxSize+1, shaOf(nil), "v"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("declared size: err = %v, want ErrTooLarge", err)
	}
	// More data than declared is cut off at the declared size.
	body := []byte("0123456789")
	if _, err := s.Stage(context.Background(), bytes.NewReader(body), 4, shaOf(body[:4]), "v"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("overlong body: err = %v, want ErrTooLarge", err)
	}
	// A short body is an error too.
	if _, err := s.Stage(context.Background(), bytes.NewReader(body), 20, shaOf(body), "v"); err == nil {
		t.Fatal("short body accepted")
	}
	for _, n := range []string{NewExe, partExe} {
		if got := content(t, filepath.Join(dir, n)); got != "<missing>" {
			t.Errorf("%s left behind: %q", n, got)
		}
	}
}

func TestStage_LaunchFailureRemovesStaged(t *testing.T) {
	s, l, dir := newStager(t)
	l.err = errors.New("cannot start")
	body := []byte("new")
	if _, err := stage(s, body, shaOf(body)); err == nil || !strings.Contains(err.Error(), "cannot start") {
		t.Fatalf("err = %v", err)
	}
	if got := content(t, filepath.Join(dir, NewExe)); got != "<missing>" {
		t.Errorf("rc.new.exe left behind: %q", got)
	}
	// Nothing blocks the next attempt.
	l.err = nil
	if _, err := stage(s, body, shaOf(body)); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestStage_OneAtATime(t *testing.T) {
	s, _, dir := newStager(t)
	body := []byte("new")

	// A fresh rc.new.exe: a helper is about to swap it in.
	write(t, filepath.Join(dir, NewExe), "staged")
	if _, err := stage(s, body, shaOf(body)); !errors.Is(err, ErrInProgress) {
		t.Fatalf("fresh rc.new.exe: err = %v, want ErrInProgress", err)
	}
	// One left over from an update that died long ago does not block.
	old := time.Now().Add(-6 * time.Minute)
	if err := os.Chtimes(filepath.Join(dir, NewExe), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := stage(s, body, shaOf(body)); err != nil {
		t.Fatalf("stale rc.new.exe: %v", err)
	}
	os.Remove(filepath.Join(dir, NewExe))

	// The helper holds the lock while it swaps and waits for health.
	release, err := HoldLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stage(s, body, shaOf(body)); !errors.Is(err, ErrInProgress) {
		t.Fatalf("locked: err = %v, want ErrInProgress", err)
	}
	release()
	if _, err := stage(s, body, shaOf(body)); err != nil {
		t.Fatalf("after release: %v", err)
	}
	os.Remove(filepath.Join(dir, NewExe))

	// Two uploads at once: the second is refused while the first streams.
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := s.Stage(context.Background(), pr, int64(len(body)), shaOf(body), "v")
		done <- err
	}()
	if _, err := pw.Write(body[:1]); err != nil { // the first upload is now streaming
		t.Fatal(err)
	}
	if _, err := stage(s, body, shaOf(body)); !errors.Is(err, ErrInProgress) {
		t.Fatalf("concurrent: err = %v, want ErrInProgress", err)
	}
	pw.Write(body[1:])
	pw.Close()
	if err := <-done; err != nil {
		t.Fatalf("first upload: %v", err)
	}
}

func TestHashFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	write(t, p, "abc")
	got, err := HashFile(p)
	if err != nil || got != shaOf([]byte("abc")) {
		t.Fatalf("HashFile = %q, %v", got, err)
	}
	if own := OwnSHA(); len(own) != 64 {
		t.Errorf("OwnSHA = %q", own)
	}
}
