package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeController is the service: Start makes it run whatever rc.exe holds
// now, and Healthy reports that exe's "hash" (its content) once healthy says so.
type fakeController struct {
	dir string

	mu      sync.Mutex
	calls   []string
	stopErr error
	// startErr is returned by the n-th Start (1-based); missing means nil.
	startErr map[int]error
	starts   int
	running  string // content of the exe the service runs, "" when stopped
	// healthy decides whether the running exe answers.
	healthy func(running string) bool
}

func (f *fakeController) Stop(time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "stop")
	if f.stopErr != nil {
		return f.stopErr
	}
	f.running = ""
	return nil
}

func (f *fakeController) Start() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start")
	f.starts++
	if err := f.startErr[f.starts]; err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(f.dir, CurExe))
	if err != nil {
		return err
	}
	f.running = string(b)
	return nil
}

func (f *fakeController) Healthy(context.Context) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == "" || (f.healthy != nil && !f.healthy(f.running)) {
		return "", false
	}
	return f.running, true
}

func (f *fakeController) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// swapDir is an install dir with rc.exe ("old") running and rc.new.exe
// ("new") staged.
func swapDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, CurExe), "old")
	write(t, filepath.Join(dir, NewExe), "new")
	return dir
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// content returns the file's content, or "<missing>".
func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "<missing>"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fastPoll(t *testing.T) {
	op, ol := pollEvery, logf
	pollEvery = 5 * time.Millisecond
	logf = t.Logf
	t.Cleanup(func() { pollEvery, logf = op, ol })
}

func TestSwap_Success(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	write(t, filepath.Join(dir, OldExe), "older") // a previous update's backup
	c := &fakeController{dir: dir, running: "old"}
	if err := Swap(c, OSFS{}, dir, "new", time.Second); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.got(), ","); got != "stop,start" {
		t.Errorf("calls %s, want stop,start", got)
	}
	for name, want := range map[string]string{CurExe: "new", OldExe: "old", NewExe: "<missing>", FailedExe: "<missing>"} {
		if got := content(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestSwap_RollsBackWhenNewVersionFailsHealthCheck(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	// The new exe starts but never answers; the old one would.
	c := &fakeController{dir: dir, running: "old", healthy: func(r string) bool { return r != "new" }}
	start := time.Now()
	err := Swap(c, OSFS{}, dir, "new", 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v, want a rolled-back error", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("gave up after %s, before the wait elapsed", d)
	}
	if got := strings.Join(c.got(), ","); got != "stop,start,stop,start" {
		t.Errorf("calls %s, want stop,start,stop,start (Start twice)", got)
	}
	for name, want := range map[string]string{CurExe: "old", FailedExe: "new", NewExe: "<missing>", OldExe: "<missing>"} {
		if got := content(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if sha, ok := c.Healthy(context.Background()); !ok || sha != "old" {
		t.Errorf("service runs %q (ok %v), want the old exe", sha, ok)
	}
}

func TestSwap_RollsBackWhenNewVersionAnswersWithWrongExe(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old"}
	// Healthy answers, but with another exe than the one pushed.
	err := Swap(c, OSFS{}, dir, "something-else", 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	if got := content(t, filepath.Join(dir, CurExe)); got != "old" {
		t.Errorf("rc.exe = %q, want old", got)
	}
}

func TestSwap_RollsBackWhenStartFails(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", startErr: map[int]error{1: errors.New("service did not start")}}
	err := Swap(c, OSFS{}, dir, "new", time.Second)
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "service did not start") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(c.got(), ","); got != "stop,start,stop,start" {
		t.Errorf("calls %s, want stop,start,stop,start", got)
	}
	for name, want := range map[string]string{CurExe: "old", FailedExe: "new", OldExe: "<missing>"} {
		if got := content(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if sha, ok := c.Healthy(context.Background()); !ok || sha != "old" {
		t.Errorf("service runs %q (ok %v), want the old exe", sha, ok)
	}
}

func TestSwap_StopFailsChangesNothing(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", stopErr: errors.New("access denied")}
	err := Swap(c, OSFS{}, dir, "new", time.Second)
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(c.got(), ","); got != "stop" {
		t.Errorf("calls %s, want only stop", got)
	}
	for name, want := range map[string]string{CurExe: "old", NewExe: "new", OldExe: "<missing>"} {
		if got := content(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestSwap_NothingStaged(t *testing.T) {
	fastPoll(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, CurExe), "old")
	c := &fakeController{dir: dir, running: "old"}
	if err := Swap(c, OSFS{}, dir, "new", time.Second); err == nil {
		t.Fatal("swap without rc.new.exe succeeded")
	}
	if len(c.got()) != 0 {
		t.Errorf("controller was called: %v", c.got())
	}
}

// The second rename failing (rc.new.exe cannot become rc.exe) puts the old
// exe back and restarts it.
type failRename struct {
	OSFS
	from string
}

func (f failRename) Rename(oldpath, newpath string) error {
	if filepath.Base(oldpath) == f.from {
		return errors.New("sharing violation")
	}
	return f.OSFS.Rename(oldpath, newpath)
}

func TestSwap_RenameFailureRestartsOld(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old"}
	err := Swap(c, failRename{from: NewExe}, dir, "new", time.Second)
	if err == nil || !strings.Contains(err.Error(), "sharing violation") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(c.got(), ","); got != "stop,start" {
		t.Errorf("calls %s, want stop,start", got)
	}
	if got := content(t, filepath.Join(dir, CurExe)); got != "old" {
		t.Errorf("rc.exe = %q, want old", got)
	}
	if sha, ok := c.Healthy(context.Background()); !ok || sha != "old" {
		t.Errorf("service runs %q (ok %v), want the old exe", sha, ok)
	}
}
