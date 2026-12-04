package transfer_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"rigcontrol/internal/fsops"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/transfer"
)

// faults injects failures into node "src"'s peer API. Hooks receive the
// 1-based number of the /v1/fs/file request.
type faults struct {
	mu      sync.Mutex
	offsets []int64 // offset of every /v1/fs/file request, in order
	paths   []string

	cutAt   func(n int) int64        // body bytes to send before resetting the stream; <0 = none
	stallAt func(n int) int64        // body bytes to send before stalling until the client leaves; <0 = none
	flip    func(n int) bool         // corrupt the first body byte
	onWrite func(n int, path string) // runs before the first body write
	locked  func(path string) bool   // answer 423 locked instead of streaming
	afterLs func(dir string)         // runs after a /v1/fs/list response for dir is built, before it is sent
}

func (f *faults) fileRequests() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.offsets) }

func (f *faults) offsetsCopy() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.offsets...)
}

func (f *faults) wrap(name string, h http.Handler) http.Handler {
	if name != "src" {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/fs/list":
			if f.afterLs == nil {
				h.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			f.afterLs(r.URL.Query().Get("path"))
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
			return
		case "/v1/fs/file":
		default:
			h.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		off, _ := strconv.ParseInt(q.Get("offset"), 10, 64)
		path := q.Get("path")
		f.mu.Lock()
		f.offsets = append(f.offsets, off)
		f.paths = append(f.paths, path)
		n := len(f.offsets)
		f.mu.Unlock()
		if f.locked != nil && f.locked(path) {
			peerapi.WriteError(w, http.StatusLocked, peerapi.CodeLocked, "locked: "+path)
			return
		}
		fw := &faultWriter{ResponseWriter: w, r: r, cut: -1, stall: -1}
		if f.cutAt != nil {
			fw.cut = f.cutAt(n)
		}
		if f.stallAt != nil {
			fw.stall = f.stallAt(n)
		}
		if f.flip != nil {
			fw.flip = f.flip(n)
		}
		if f.onWrite != nil {
			fw.onWrite = func() { f.onWrite(n, path) }
		}
		h.ServeHTTP(fw, r)
	})
}

type faultWriter struct {
	http.ResponseWriter
	r       *http.Request
	written int64
	cut     int64
	stall   int64
	flip    bool
	onWrite func()
}

func (w *faultWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	if w.flip && len(p) > 0 {
		p = append([]byte(nil), p...)
		p[0] ^= 0xff
		w.flip = false
	}
	for _, limit := range []int64{w.cut, w.stall} {
		if limit >= 0 && w.written+int64(len(p)) > limit {
			m, _ := w.ResponseWriter.Write(p[:limit-w.written])
			w.written += int64(m)
			http.NewResponseController(w.ResponseWriter).Flush()
			if limit == w.stall {
				<-w.r.Context().Done()
			}
			return m, errors.New("injected fault")
		}
	}
	n, err := w.ResponseWriter.Write(p)
	w.written += int64(n)
	return n, err
}

type env struct {
	f      *faults
	src    *peertest.Node
	client *peerapi.Client
	srcDir string
	dstDir string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	f := &faults{}
	g := peertest.NewGroupWith(t, f.wrap, "src", "dst")
	return &env{f: f, src: g[0], client: g[1].Client(g[0]), srcDir: t.TempDir(), dstDir: t.TempDir()}
}

func (e *env) puller() *transfer.Puller {
	return &transfer.Puller{
		Src:         e.client,
		RetryWindow: 10 * time.Second,
		Backoff:     func(int) time.Duration { return 10 * time.Millisecond },
	}
}

// writeFile writes n random bytes at rel under dir (long-path safe).
func writeFile(t *testing.T, dir, rel string, n int, seed int64) []byte {
	t.Helper()
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(fsops.LongPath(filepath.Dir(p)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fsops.LongPath(p), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return b
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func readFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(fsops.LongPath(p))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(fsops.LongPath(p)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should not exist (err=%v)", p, err)
		}
	}
}

func TestPullFile_Verified(t *testing.T) {
	e := newEnv(t)
	data := writeFile(t, e.srcDir, "frame.fits", 300_000, 1)
	dst := filepath.Join(e.dstDir, "sub", "frame.fits")

	res, err := e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "copied" || res.Bytes != int64(len(data)) {
		t.Fatalf("result %+v", res)
	}
	if !bytes.Equal(readFile(t, dst), data) {
		t.Fatal("content differs")
	}
	assertAbsent(t, dst+".rcpart", dst+".rcpart.json")

	// A second pull finds it identical.
	res, err = e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst)
	if err != nil || res.Status != "skipped" {
		t.Fatalf("second pull %+v %v", res, err)
	}
	if n := e.f.fileRequests(); n != 1 {
		t.Fatalf("file requests %d, want 1", n)
	}
}

func TestPullFile_ResumeAfterCut(t *testing.T) {
	e := newEnv(t)
	const size = 1 << 20
	data := writeFile(t, e.srcDir, "frame.fits", size, 2)
	cut := int64(size * 40 / 100)
	e.f.cutAt = func(n int) int64 {
		if n == 1 {
			return cut
		}
		return -1
	}
	dst := filepath.Join(e.dstDir, "frame.fits")
	if _, err := e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst); err != nil {
		t.Fatal(err)
	}
	if got := e.f.offsetsCopy(); len(got) != 2 || got[0] != 0 || got[1] != cut {
		t.Fatalf("request offsets %v, want [0 %d]", got, cut)
	}
	if !bytes.Equal(readFile(t, dst), data) {
		t.Fatal("content differs")
	}
	assertAbsent(t, dst+".rcpart", dst+".rcpart.json")
}

func TestPullFile_CorruptByteRetriedThenOK(t *testing.T) {
	e := newEnv(t)
	data := writeFile(t, e.srcDir, "frame.fits", 200_000, 3)
	e.f.flip = func(n int) bool { return n == 1 }
	dst := filepath.Join(e.dstDir, "frame.fits")
	if _, err := e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(readFile(t, dst), data) {
		t.Fatal("content differs")
	}
	if n := e.f.fileRequests(); n != 2 {
		t.Fatalf("file requests %d, want 2", n)
	}
}

func TestPullFile_AlwaysCorruptFailsAfter3(t *testing.T) {
	e := newEnv(t)
	writeFile(t, e.srcDir, "frame.fits", 200_000, 4)
	e.f.flip = func(int) bool { return true }
	dst := filepath.Join(e.dstDir, "frame.fits")
	_, err := e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst)
	var fe transfer.FileError
	if !errors.As(err, &fe) || !strings.Contains(fe.Err, "verif") {
		t.Fatalf("err = %v, want a verification FileError", err)
	}
	if n := e.f.fileRequests(); n != 3 {
		t.Fatalf("file requests %d, want 3", n)
	}
	assertAbsent(t, dst, dst+".rcpart", dst+".rcpart.json")
}

func TestPullFile_SourceChangedDuringRead(t *testing.T) {
	e := newEnv(t)
	writeFile(t, e.srcDir, "frame.fits", 200_000, 5)
	src := filepath.Join(e.srcDir, "frame.fits")
	base := time.Now().Add(-time.Hour)
	e.f.onWrite = func(n int, _ string) {
		// The camera software is still writing: the mtime moves every time.
		mt := base.Add(time.Duration(n) * time.Minute)
		if err := os.Chtimes(src, mt, mt); err != nil {
			t.Error(err)
		}
	}
	var mu sync.Mutex
	var kinds []string
	p := e.puller()
	p.Events = func(ev transfer.Event) { mu.Lock(); kinds = append(kinds, ev.Kind); mu.Unlock() }
	dst := filepath.Join(e.dstDir, "frame.fits")
	_, err := p.PullFile(context.Background(), src, dst)
	if !errors.Is(err, transfer.ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
	if n := e.f.fileRequests(); n != 2 {
		t.Fatalf("file requests %d, want 2 (one retry)", n)
	}
	assertAbsent(t, dst, dst+".rcpart", dst+".rcpart.json")
	mu.Lock()
	defer mu.Unlock()
	if !contains(kinds, "file_locked") {
		t.Fatalf("events %v lack file_locked", kinds)
	}
}

func TestPullFile_CancelKeepsPartAndResumes(t *testing.T) {
	e := newEnv(t)
	const size = 600_000
	data := writeFile(t, e.srcDir, "frame.fits", size, 6)
	const stall = 250_000
	e.f.stallAt = func(n int) int64 {
		if n == 1 {
			return stall
		}
		return -1
	}
	dst := filepath.Join(e.dstDir, "frame.fits")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := e.puller().PullFile(ctx, filepath.Join(e.srcDir, "frame.fits"), dst)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(fsops.LongPath(dst + ".rcpart")); err == nil && fi.Size() == stall {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("part never reached the stall point")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PullFile did not stop promptly on cancel")
	}
	if fi, err := os.Stat(fsops.LongPath(dst + ".rcpart")); err != nil || fi.Size() != stall {
		t.Fatalf("part after cancel: %v %v", fi, err)
	}
	assertAbsent(t, dst)

	if _, err := e.puller().PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst); err != nil {
		t.Fatal(err)
	}
	if got := e.f.offsetsCopy(); len(got) != 2 || got[1] != stall {
		t.Fatalf("offsets %v, want resume at %d", got, stall)
	}
	if !bytes.Equal(readFile(t, dst), data) {
		t.Fatal("content differs")
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// makeTree writes count files under srcDir and returns their contents by
// relative path.
func makeTree(t *testing.T, dir string, count int) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for i := 0; i < count; i++ {
		rel := filepath.Join("night"+strconv.Itoa(i%3), "light_"+strconv.Itoa(i)+".fits")
		files[rel] = writeFile(t, dir, rel, 40_000+i*7_000, int64(100+i))
	}
	return files
}

func checkTree(t *testing.T, dstDir string, files map[string][]byte) {
	t.Helper()
	for rel, want := range files {
		p := filepath.Join(dstDir, rel)
		if got := readFile(t, p); sum(got) != sum(want) {
			t.Errorf("%s: hash mismatch", rel)
		}
		assertAbsent(t, p+".rcpart", p+".rcpart.json")
	}
}

func TestPullTree_ConnectionDrops(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 20)
	e.f.cutAt = func(n int) int64 {
		if n%3 == 0 {
			return 20_000
		}
		return -1
	}
	var inCallback atomic.Bool
	var mu sync.Mutex
	var evs []transfer.Event
	p := e.puller()
	p.Events = func(ev transfer.Event) {
		if !inCallback.CompareAndSwap(false, true) {
			t.Error("Events called concurrently")
		}
		mu.Lock()
		evs = append(evs, ev)
		mu.Unlock()
		inCallback.Store(false)
	}
	sum0, err := p.PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum0.Copied != 20 || sum0.Skipped != 0 || len(sum0.Failed) != 0 || len(sum0.Locked) != 0 {
		t.Fatalf("summary %+v", sum0)
	}
	var total int64
	for _, b := range files {
		total += int64(len(b))
	}
	if sum0.Bytes != total {
		t.Fatalf("summary bytes %d want %d", sum0.Bytes, total)
	}
	checkTree(t, e.dstDir, files)
	if e.f.fileRequests() <= 20 {
		t.Fatalf("only %d file requests; cuts were not exercised", e.f.fileRequests())
	}
	resumed := false
	for _, o := range e.f.offsetsCopy() {
		resumed = resumed || o > 0
	}
	if !resumed {
		t.Fatal("no request resumed from an offset")
	}

	mu.Lock()
	defer mu.Unlock()
	last := evs[len(evs)-1]
	if last.Kind != "progress" || last.FilesDone != 20 || last.FilesTotal != 20 || last.BytesDone != total || last.BytesTotal != total {
		t.Fatalf("final event %+v", last)
	}
	var done int
	for _, ev := range evs {
		if ev.Kind == "file_done" {
			done++
		}
	}
	if done != 20 {
		t.Fatalf("%d file_done events", done)
	}
}

func TestPullTree_SkipsIdentical(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 20)
	o := fsops.ListOptions{Recursive: true}
	if s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, o); err != nil || s.Copied != 20 {
		t.Fatalf("first run %+v %v", s, err)
	}
	before := e.f.fileRequests()
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, o)
	if err != nil {
		t.Fatal(err)
	}
	if s.Copied != 0 || s.Skipped != 20 {
		t.Fatalf("second run %+v", s)
	}
	if n := e.f.fileRequests() - before; n != 0 {
		t.Fatalf("second run made %d file requests", n)
	}

	// Checksum mode compares content; a same-size, same-mtime local edit is
	// replaced.
	victim := filepath.Join(e.dstDir, "night0", "light_0.fits")
	fi, _ := os.Stat(victim)
	bad := append([]byte(nil), files[filepath.Join("night0", "light_0.fits")]...)
	bad[10] ^= 1
	os.WriteFile(victim, bad, 0o644)
	os.Chtimes(victim, fi.ModTime(), fi.ModTime())
	p := e.puller()
	p.Checksum = true
	s, err = p.PullTree(context.Background(), e.srcDir, e.dstDir, o)
	if err != nil || s.Copied != 1 || s.Skipped != 19 {
		t.Fatalf("checksum run %+v %v", s, err)
	}
	checkTree(t, e.dstDir, files)
}

func TestPullTree_UnicodeAndLongPaths(t *testing.T) {
	e := newEnv(t)
	files := map[string][]byte{}
	uni := filepath.Join("M42 Ориона", "свет 001.fits")
	files[uni] = writeFile(t, e.srcDir, uni, 50_000, 7)
	long := filepath.Join(strings.Repeat("a", 60), strings.Repeat("b", 60), strings.Repeat("c", 60),
		strings.Repeat("d", 60), strings.Repeat("e", 55)+".fits")
	if len(long) < 300 {
		t.Fatalf("long path only %d chars", len(long))
	}
	files[long] = writeFile(t, e.srcDir, long, 30_000, 8)
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if err != nil || s.Copied != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	checkTree(t, e.dstDir, files)
}

func TestPullTree_PreservesMtime(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 4)
	want := map[string]time.Time{}
	i := 0
	for rel := range files {
		mt := time.Date(2026, 11, 30, 22, 15, i, 123456700, time.UTC)
		if err := os.Chtimes(filepath.Join(e.srcDir, rel), mt, mt); err != nil {
			t.Fatal(err)
		}
		want[rel] = mt
		i++
	}
	if _, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true}); err != nil {
		t.Fatal(err)
	}
	for rel, mt := range want {
		fi, err := os.Stat(filepath.Join(e.dstDir, rel))
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(mt) {
			t.Errorf("%s mtime %v want %v", rel, fi.ModTime().UTC(), mt)
		}
	}
}

func TestPullTree_UnreachableGivesUp(t *testing.T) {
	e := newEnv(t)
	makeTree(t, e.srcDir, 2)
	e.src.Close()
	p := e.puller()
	p.RetryWindow = 2 * time.Second
	start := time.Now()
	_, err := p.PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	el := time.Since(start)
	if !peerapi.IsUnreachable(err) {
		t.Fatalf("err = %v, want unreachable", err)
	}
	if el < 2*time.Second || el > 10*time.Second {
		t.Fatalf("gave up after %v, want about 2s", el)
	}
}

func TestPullTree_LockedFileRetriedAtEnd(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 3)
	lockedRel := filepath.Join("night1", "light_1.fits")
	lockedSrc := filepath.Join(e.srcDir, lockedRel)
	e.f.locked = func(p string) bool { return p == lockedSrc }
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if !errors.Is(err, transfer.ErrPartial) {
		t.Fatalf("err = %v, want ErrPartial", err)
	}
	if s.Copied != 2 || len(s.Locked) != 1 || s.Locked[0] != lockedSrc || len(s.Failed) != 0 {
		t.Fatalf("summary %+v", s)
	}
	var tries int
	e.f.mu.Lock()
	for _, p := range e.f.paths {
		if p == lockedSrc {
			tries++
		}
	}
	e.f.mu.Unlock()
	if tries != 2 {
		t.Fatalf("locked file requested %d times, want 2", tries)
	}
	delete(files, lockedRel)
	checkTree(t, e.dstDir, files)
	assertAbsent(t, filepath.Join(e.dstDir, lockedRel))
}

func TestPullTree_VanishedFileIsFileError(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 3)
	goneRel := filepath.Join("night2", "light_2.fits")
	gone := filepath.Join(e.srcDir, goneRel)
	e.f.afterLs = func(dir string) {
		if dir == filepath.Dir(gone) {
			os.Remove(gone)
		}
	}
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if !errors.Is(err, transfer.ErrPartial) {
		t.Fatalf("err = %v, want ErrPartial", err)
	}
	if s.Copied != 2 || len(s.Failed) != 1 || s.Failed[0].Path != gone {
		t.Fatalf("summary %+v", s)
	}
	delete(files, goneRel)
	checkTree(t, e.dstDir, files)
}

func TestPullTree_ReplacesDifferingDestination(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 1)
	rel := filepath.Join("night0", "light_0.fits")
	writeFile(t, e.dstDir, rel, 1234, 99) // stale local copy
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if err != nil || s.Copied != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	checkTree(t, e.dstDir, files)
}

func TestIsDiskFull(t *testing.T) {
	full := syscall.ENOSPC
	if runtime.GOOS == "windows" {
		full = syscall.Errno(112) // ERROR_DISK_FULL
	}
	if !transfer.IsDiskFull(&os.PathError{Op: "write", Path: "x", Err: full}) {
		t.Error("disk-full errno not recognised")
	}
	if transfer.IsDiskFull(&os.PathError{Op: "write", Path: "x", Err: fs.ErrPermission}) {
		t.Error("permission error taken for disk full")
	}
}

func TestRelPath(t *testing.T) {
	ok := []struct{ root, p, want string }{
		{"/a/b", "/a/b/x", "x"},
		{"/a/b/", "/a/b/c/x.fits", filepath.Join("c", "x.fits")},
		{"D:/a", `D:\a\x`, "x"},
		{`D:\a\`, `D:\a\x`, "x"},
		{`D:\a`, `D:\a\s/y.fits`, filepath.Join("s", "y.fits")},
		{"/volume1/astro", "/volume1/astro/M42 Ориона/свет 001.fits", filepath.Join("M42 Ориона", "свет 001.fits")},
		{"/", "/x", "x"},
		{`D:\`, `D:\x`, "x"},
	}
	for _, c := range ok {
		if rel, err := transfer.RelPath(c.root, c.p); err != nil || rel != c.want {
			t.Errorf("RelPath(%q, %q) = %q, %v; want %q", c.root, c.p, rel, err, c.want)
		}
	}
	bad := []struct{ root, p string }{
		{"/a/b", "/a/bc/x"},
		{"/a/b", "/a/b"},
		{"/a/b", "/a/b/../../evil"},
		{"/a/b", "/elsewhere/b.fits"},
		{`D:\a`, `D:\ab\x`},
	}
	for _, c := range bad {
		if rel, err := transfer.RelPath(c.root, c.p); err == nil {
			t.Errorf("RelPath(%q, %q) = %q, want error", c.root, c.p, rel)
		}
	}
}

func TestPullFile_UnreachableGivesUp(t *testing.T) {
	e := newEnv(t)
	writeFile(t, e.srcDir, "frame.fits", 1000, 20)
	e.src.Close()
	p := e.puller()
	p.RetryWindow = 2 * time.Second
	start := time.Now()
	res, err := p.PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), filepath.Join(e.dstDir, "frame.fits"))
	if !peerapi.IsUnreachable(err) {
		t.Fatalf("result %+v err = %v, want unreachable", res, err)
	}
	if el := time.Since(start); el < 2*time.Second || el > 10*time.Second {
		t.Fatalf("gave up after %v, want about 2s", el)
	}
}

func TestPullFile_UnreachableMidTransfer(t *testing.T) {
	e := newEnv(t)
	writeFile(t, e.srcDir, "frame.fits", 600_000, 21)
	const stall = 250_000
	e.f.stallAt = func(int) int64 { return stall }
	dst := filepath.Join(e.dstDir, "frame.fits")
	p := e.puller()
	p.RetryWindow = 2 * time.Second
	done := make(chan error, 1)
	go func() {
		_, err := p.PullFile(context.Background(), filepath.Join(e.srcDir, "frame.fits"), dst)
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(fsops.LongPath(dst + ".rcpart")); err == nil && fi.Size() == stall {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("part never reached the stall point")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.src.Close()
	select {
	case err := <-done:
		if !peerapi.IsUnreachable(err) {
			t.Fatalf("err = %v, want unreachable", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("PullFile did not give up")
	}
	if fi, err := os.Stat(fsops.LongPath(dst + ".rcpart")); err != nil || fi.Size() != stall {
		t.Fatalf("part not kept for resume: %v %v", fi, err)
	}
	assertAbsent(t, dst)
}

// extraSource adds entries to the listing of the wrapped source.
type extraSource struct {
	transfer.Source
	extra []fsops.Entry
}

func (s extraSource) List(ctx context.Context, path string, o fsops.ListOptions) ([]fsops.Entry, error) {
	es, err := s.Source.List(ctx, path, o)
	if err != nil {
		return nil, err
	}
	es = append(es, s.extra...)
	sort.Slice(es, func(i, j int) bool { return es[i].Path < es[j].Path })
	return es, nil
}

func TestPullTree_NameCollision(t *testing.T) {
	e := newEnv(t)
	data := writeFile(t, e.srcDir, filepath.Join("sub", "X.fits"), 50_000, 22)
	fi, err := os.Stat(filepath.Join(e.srcDir, "sub", "X.fits"))
	if err != nil {
		t.Fatal(err)
	}
	entry := func(p string) fsops.Entry {
		return fsops.Entry{Name: filepath.Base(p), Path: p, Size: fi.Size(), Mtime: fi.ModTime().UTC()}
	}
	// A Linux source can hold names that land on one local file: `sub\X.fits`
	// vs sub/X.fits, and (on a case-insensitive destination) X.fits vs x.fits.
	extra := []fsops.Entry{entry(e.srcDir + `\sub/X.fits`)}
	if runtime.GOOS == "windows" {
		extra = append(extra, entry(filepath.Join(e.srcDir, "sub", "x.fits")))
	}
	p := e.puller()
	p.Src = extraSource{Source: e.client, extra: extra}
	s, err := p.PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true, Glob: "*.fits"})
	if !errors.Is(err, transfer.ErrPartial) {
		t.Fatalf("err = %v, want ErrPartial", err)
	}
	if s.Copied != 1 || len(s.Failed) != len(extra) {
		t.Fatalf("summary %+v", s)
	}
	for _, fe := range s.Failed {
		if !strings.Contains(fe.Err, "collides") {
			t.Errorf("failure %+v is not a collision", fe)
		}
	}
	if n := e.f.fileRequests(); n != 1 {
		t.Fatalf("%d file requests, want 1", n)
	}
	if !bytes.Equal(readFile(t, filepath.Join(e.dstDir, "sub", "X.fits")), data) {
		t.Fatal("content differs")
	}
}

func TestPullTree_CreatesEmptyDirs(t *testing.T) {
	e := newEnv(t)
	files := makeTree(t, e.srcDir, 2)
	empties := []string{"empty", filepath.Join("nested", "deeper")}
	for _, d := range empties {
		if err := os.MkdirAll(filepath.Join(e.srcDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := e.puller().PullTree(context.Background(), e.srcDir, e.dstDir, fsops.ListOptions{Recursive: true})
	if err != nil || s.Copied != 2 {
		t.Fatalf("%+v %v", s, err)
	}
	checkTree(t, e.dstDir, files)
	for _, d := range empties {
		if fi, err := os.Stat(filepath.Join(e.dstDir, d)); err != nil || !fi.IsDir() {
			t.Errorf("empty folder %s not recreated: %v", d, err)
		}
	}

	// A filtered pull creates only the folders of the files it copies.
	dst2 := t.TempDir()
	if _, err := e.puller().PullTree(context.Background(), e.srcDir, dst2, fsops.ListOptions{Recursive: true, Glob: "*.fits"}); err != nil {
		t.Fatal(err)
	}
	assertAbsent(t, filepath.Join(dst2, "empty"), filepath.Join(dst2, "nested"))
}
