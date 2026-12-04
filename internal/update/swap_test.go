package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeController is the service: Start makes it run whatever rc.exe holds
// now, and Healthy reports the SHA-256 of that exe's content once healthy
// says it answers.
type fakeController struct {
	dir string

	mu      sync.Mutex
	calls   []string
	stopErr error
	// startErr is returned by the n-th Start (1-based); missing means nil.
	startErr map[int]error
	// raceAt: the n-th Start finds the SCM's recovery already restarted the
	// failed new build ("new") and returns ErrAlreadyRunning.
	raceAt  int
	starts  int
	running string // content of the exe the service runs, "" when stopped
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
	if f.starts == f.raceAt {
		f.running = "new"
		return ErrAlreadyRunning
	}
	if f.running != "" {
		return ErrAlreadyRunning
	}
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
	return sha(f.running), true
}

func (f *fakeController) got() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func (f *fakeController) runs() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func sha(s string) string { return shaOf([]byte(s)) }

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

func wantFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	for name, w := range want {
		if got := content(t, filepath.Join(dir, name)); got != w {
			t.Errorf("%s = %q, want %q", name, got, w)
		}
	}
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
	if err := Swap(c, OSFS{}, dir, sha("new"), time.Second); err != nil {
		t.Fatal(err)
	}
	if got := c.got(); got != "stop,start" {
		t.Errorf("calls %s, want stop,start", got)
	}
	wantFiles(t, dir, map[string]string{CurExe: "new", OldExe: "old", NewExe: "<missing>", FailedExe: "<missing>"})
}

func TestSwap_RollsBackWhenNewVersionFailsHealthCheck(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	// The new exe starts but never answers; the old one does.
	c := &fakeController{dir: dir, running: "old", healthy: func(r string) bool { return r != "new" }}
	start := time.Now()
	err := Swap(c, OSFS{}, dir, sha("new"), 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "rolled back to the previous version") {
		t.Fatalf("err = %v, want a rolled-back error", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Errorf("gave up after %s, before the wait elapsed", d)
	}
	if got := c.got(); got != "stop,start,stop,start" {
		t.Errorf("calls %s, want stop,start,stop,start (Start twice)", got)
	}
	wantFiles(t, dir, map[string]string{CurExe: "old", FailedExe: "new", NewExe: "<missing>", OldExe: "<missing>"})
	if r := c.runs(); r != "old" {
		t.Errorf("service runs %q, want the old exe", r)
	}
}

func TestSwap_RollsBackWhenNewVersionAnswersWithWrongExe(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old"}
	// Healthy answers, but with another exe than the one pushed.
	err := Swap(c, OSFS{}, dir, sha("something-else"), time.Minute)
	if err == nil || !strings.Contains(err.Error(), "rolled back to the previous version") {
		t.Fatalf("err = %v", err)
	}
	wantFiles(t, dir, map[string]string{CurExe: "old"})
}

func TestSwap_RollsBackWhenStartFails(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", startErr: map[int]error{1: errors.New("service did not start")}}
	err := Swap(c, OSFS{}, dir, sha("new"), time.Second)
	if err == nil || !strings.Contains(err.Error(), "rolled back to the previous version") || !strings.Contains(err.Error(), "service did not start") {
		t.Fatalf("err = %v", err)
	}
	if got := c.got(); got != "stop,start,stop,start" {
		t.Errorf("calls %s, want stop,start,stop,start", got)
	}
	wantFiles(t, dir, map[string]string{CurExe: "old", FailedExe: "new", OldExe: "<missing>"})
	if r := c.runs(); r != "old" {
		t.Errorf("service runs %q, want the old exe", r)
	}
}

// The SCM's restart-on-failure restarted the broken build between the
// rollback's Stop and Start: the rollback stops it again, starts the old
// version and confirms it answers with the old SHA.
func TestSwap_RollbackSurvivesSCMRecoveryRestart(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", raceAt: 2, healthy: func(r string) bool { return r != "new" }}
	err := Swap(c, OSFS{}, dir, sha("new"), 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "rolled back to the previous version") {
		t.Fatalf("err = %v", err)
	}
	if got := c.got(); got != "stop,start,stop,start,stop,start" {
		t.Errorf("calls %s, want stop,start,stop,start(already running),stop,start", got)
	}
	if r := c.runs(); r != "old" {
		t.Errorf("service runs %q, want the old exe", r)
	}
	wantFiles(t, dir, map[string]string{CurExe: "old", FailedExe: "new"})
}

func TestSwap_RollbackNotConfirmedIsReported(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", healthy: func(string) bool { return false }}
	err := Swap(c, OSFS{}, dir, sha("new"), 20*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("did not come up after %d attempts", startAttempts)) {
		t.Fatalf("err = %v", err)
	}
	if got := c.got(); got != "stop,start,stop,start,stop,start,stop,start" {
		t.Errorf("calls %s: want the new start and %d rollback starts", got, startAttempts)
	}
	wantFiles(t, dir, map[string]string{CurExe: "old"})
}

func TestSwap_StopFailsChangesNothing(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	c := &fakeController{dir: dir, running: "old", stopErr: errors.New("access denied")}
	err := Swap(c, OSFS{}, dir, sha("new"), time.Second)
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("err = %v", err)
	}
	if got := c.got(); got != "stop" {
		t.Errorf("calls %s, want only stop", got)
	}
	// The staged exe is discarded so it does not block the next update.
	wantFiles(t, dir, map[string]string{CurExe: "old", NewExe: "<missing>", OldExe: "<missing>"})
}

func TestSwap_NothingStaged(t *testing.T) {
	fastPoll(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, CurExe), "old")
	c := &fakeController{dir: dir, running: "old"}
	if err := Swap(c, OSFS{}, dir, sha("new"), time.Second); err == nil {
		t.Fatal("swap without rc.new.exe succeeded")
	}
	if c.got() != "" {
		t.Errorf("controller was called: %v", c.got())
	}
}

// faultFS fails the n-th mutating call (Rename, Link, Remove; 1-based) and
// checks after every call that rc.exe exists, except right after rc.exe was
// moved aside to make room (the next rename fills its place again).
type faultFS struct {
	OSFS
	t       *testing.T
	dir     string
	failAt  int
	n       int
	aside   bool
	missing []string
}

func (f *faultFS) op(desc string, do func() error) error {
	f.n++
	var err error
	if f.n == f.failAt {
		err = fmt.Errorf("injected failure of %s", desc)
	} else {
		err = do()
	}
	if f.aside {
		f.aside = false // checked after the next call
	} else if !f.OSFS.Exists(filepath.Join(f.dir, CurExe)) {
		f.missing = append(f.missing, desc)
	}
	return err
}

func (f *faultFS) Rename(o, n string) error {
	// Moving rc.exe aside to a trash name: the next rename refills it.
	f.aside = filepath.Base(o) == CurExe && strings.HasPrefix(filepath.Base(n), "rc.trash.")
	return f.op("rename "+filepath.Base(o)+" "+filepath.Base(n), func() error { return f.OSFS.Rename(o, n) })
}

func (f *faultFS) Link(o, n string) error {
	return f.op("link "+filepath.Base(o)+" "+filepath.Base(n), func() error { return f.OSFS.Link(o, n) })
}

func (f *faultFS) Remove(n string) error {
	return f.op("remove "+filepath.Base(n), func() error { return f.OSFS.Remove(n) })
}

// At every injected failure point, in a successful swap and in a rollback,
// the install dir keeps an rc.exe and the service runs something.
func TestSwap_RcExeAlwaysExists(t *testing.T) {
	fastPoll(t)
	for _, scenario := range []string{"healthy", "rollback"} {
		for failAt := 1; ; failAt++ {
			dir := swapDir(t)
			write(t, filepath.Join(dir, OldExe), "older")
			write(t, filepath.Join(dir, FailedExe), "failed before")
			c := &fakeController{dir: dir, running: "old"}
			if scenario == "rollback" {
				c.healthy = func(r string) bool { return r != "new" }
			}
			fs := &faultFS{t: t, dir: dir, failAt: failAt}
			_ = Swap(c, fs, dir, sha("new"), 20*time.Millisecond)
			name := fmt.Sprintf("%s/fail op %d", scenario, failAt)
			if len(fs.missing) > 0 {
				t.Errorf("%s: rc.exe missing after %v", name, fs.missing)
			}
			if got := content(t, filepath.Join(dir, CurExe)); got != "old" && got != "new" {
				t.Errorf("%s: rc.exe = %q", name, got)
			}
			if c.runs() == "" {
				t.Errorf("%s: the service was left stopped (calls %s)", name, c.got())
			}
			if failAt > fs.n { // no call was failed: every point covered
				break
			}
		}
	}
}

// rc.exe still in use by a console rc cannot be replaced: it is moved
// aside to a trash name, and the next upload deletes it.
type busyFS struct {
	OSFS
	busy string // a path that cannot be replaced
}

func (f busyFS) Rename(o, n string) error {
	if n == f.busy {
		return errors.New("access denied: in use")
	}
	return f.OSFS.Rename(o, n)
}

func TestSwap_BusyRcExeMovedAside(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	cur := filepath.Join(dir, CurExe)
	c := &fakeController{dir: dir, running: "old"}
	fs := busyFS{busy: cur}
	// rc.exe can be renamed but not replaced.
	if err := Swap(c, &onceBusy{busyFS: fs}, dir, sha("new"), time.Second); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, dir, map[string]string{CurExe: "new", OldExe: "old"})
	ms, _ := filepath.Glob(filepath.Join(dir, trashPattern))
	if len(ms) != 1 || content(t, ms[0]) != "old" {
		t.Fatalf("trash = %v", ms)
	}
	// The next upload empties the trash.
	s := New(Options{Dir: dir, IsService: func() bool { return true }, SelfSHA: func() string { return "" },
		Launch: func(string, []string) error { return nil }})
	if _, err := stage(s, []byte("newer"), sha("newer")); err != nil {
		t.Fatal(err)
	}
	if ms, _ := filepath.Glob(filepath.Join(dir, trashPattern)); len(ms) != 0 {
		t.Errorf("trash left: %v", ms)
	}
}

// onceBusy refuses only the first replacement of the busy path.
type onceBusy struct {
	busyFS
	done bool
}

func (f *onceBusy) Rename(o, n string) error {
	if n == f.busy && !f.done {
		f.done = true
		return f.busyFS.Rename(o, n)
	}
	return f.OSFS.Rename(o, n)
}

func TestHoldLock_StaysFreshAndReleases(t *testing.T) {
	old := lockRefresh
	lockRefresh = 5 * time.Millisecond
	t.Cleanup(func() { lockRefresh = old })
	dir := t.TempDir()
	release, err := HoldLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, LockFile)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(p, past, past)
	time.Sleep(50 * time.Millisecond)
	if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) > time.Minute {
		t.Fatalf("lock not refreshed: %v %v", fi, err)
	}
	release()
	release()
	if _, err := os.Stat(p); err == nil {
		t.Error("lock left after release")
	}
}

// An older rc.old.exe still running (a console started it) cannot be
// deleted: it is moved aside and the update goes on.
type busyOld struct{ OSFS }

func (busyOld) Remove(n string) error {
	if filepath.Base(n) == OldExe {
		return errors.New("access denied: in use")
	}
	return os.Remove(n)
}

func TestSwap_BusyOlderBackupMovedAside(t *testing.T) {
	fastPoll(t)
	dir := swapDir(t)
	write(t, filepath.Join(dir, OldExe), "older")
	c := &fakeController{dir: dir, running: "old"}
	if err := Swap(c, busyOld{}, dir, sha("new"), time.Second); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, dir, map[string]string{CurExe: "new", OldExe: "old"})
	ms, _ := filepath.Glob(filepath.Join(dir, trashPattern))
	if len(ms) != 1 || content(t, ms[0]) != "older" {
		t.Fatalf("trash = %v", ms)
	}
}

func TestHoldLock_StopsRefreshingAfterLimit(t *testing.T) {
	or, of := lockRefresh, lockRefreshFor
	lockRefresh, lockRefreshFor = 5*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { lockRefresh, lockRefreshFor = or, of })
	dir := t.TempDir()
	release, err := HoldLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	time.Sleep(60 * time.Millisecond) // past the limit
	p := filepath.Join(dir, LockFile)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(p, past, past)
	time.Sleep(30 * time.Millisecond)
	if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) < time.Minute {
		t.Fatalf("a hung holder's lock is still refreshed: %v %v", fi, err)
	}
}
