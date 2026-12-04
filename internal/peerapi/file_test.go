package peerapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
)

func writeRand(t *testing.T, n int) (string, []byte) {
	t.Helper()
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	p := filepath.Join(t.TempDir(), "frame.fits")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestFile_FullWithTrailerHash(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, data := writeRand(t, 1<<20+123)
	fi, _ := os.Stat(p)

	fs, err := c.OpenFile(context.Background(), p, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	if fs.Size != int64(len(data)) || !fs.Mtime.Equal(fi.ModTime()) {
		t.Fatalf("meta: %d %v want %v", fs.Size, fs.Mtime, fi.ModTime())
	}
	if sha, _ := fs.Trailer(); sha != "" {
		t.Error("trailer must be empty before EOF")
	}
	got, err := io.ReadAll(fs.Body)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("body: %v len=%d", err, len(got))
	}
	sha, changed := fs.Trailer()
	if sha != sum(data) || changed {
		t.Fatalf("trailer sha=%q changed=%v", sha, changed)
	}
}

func TestFile_OffsetResumesNoHash(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, data := writeRand(t, 100000)

	fs, err := c.OpenFile(context.Background(), p, 60000, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	got, _ := io.ReadAll(fs.Body)
	if !bytes.Equal(got, data[60000:]) {
		t.Fatalf("got %d bytes", len(got))
	}
	if sha, changed := fs.Trailer(); sha != "" || changed {
		t.Fatalf("trailer %q %v", sha, changed)
	}
	if fs.Size != 100000 {
		t.Errorf("size %d", fs.Size)
	}

	_, err = c.OpenFile(context.Background(), p, 100001, 0)
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 400 || pe.Code != peerapi.CodeBadRequest {
		t.Fatalf("offset past end: %v", err)
	}
	_, err = c.OpenFile(context.Background(), p+".nope", 0, 0)
	if !errors.As(err, &pe) || pe.Code != peerapi.CodeNotFound {
		t.Fatalf("missing: %v", err)
	}
}

func TestFile_ChangedDuringRead(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, _ := writeRand(t, 50000)
	restore := peerapi.SetAfterOpenHook(func(path string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		f.WriteString("more data")
	})
	defer restore()

	fs, err := c.OpenFile(context.Background(), p, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	io.Copy(io.Discard, fs.Body)
	if _, changed := fs.Trailer(); !changed {
		t.Fatal("changed trailer not set")
	}
}

func TestFile_Throttle(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, _ := writeRand(t, 2<<20)

	start := time.Now()
	fs, err := c.OpenFile(context.Background(), p, 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	n, err := io.Copy(io.Discard, fs.Body)
	if err != nil || n != 2<<20 {
		t.Fatalf("copy %d %v", n, err)
	}
	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Fatalf("too fast: %v", d)
	}
}

func TestFile_NodeLimitApplies(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.Transfer.SendLimitBps = 1 << 20
	c := g[0].Client(g[1])
	p, _ := writeRand(t, 1<<20+512<<10)

	start := time.Now()
	fs, err := c.OpenFile(context.Background(), p, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	io.Copy(io.Discard, fs.Body)
	if d := time.Since(start); d < 1000*time.Millisecond {
		t.Fatalf("node limit not applied: %v", d)
	}
}

func TestHash_MatchesSHA256(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, data := writeRand(t, 300000)
	fi, _ := os.Stat(p)
	sha, size, mt, err := c.Hash(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if sha != sum(data) || size != int64(len(data)) || !mt.Equal(fi.ModTime()) {
		t.Fatalf("%s %d %v", sha, size, mt)
	}
}

func fakeClient(t *testing.T, h http.HandlerFunc) *peerapi.Client {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &peerapi.Client{Base: srv.URL, HTTP: srv.Client()}
}

func fakeFile(w http.ResponseWriter, size int, body string, trailers map[string]string) {
	w.Header().Set("X-RC-Size", strconv.Itoa(size))
	w.Header().Set("X-RC-Mtime", time.Now().UTC().Format(time.RFC3339Nano))
	if len(trailers) > 0 {
		w.Header().Set("Trailer", "X-RC-SHA256, X-RC-Changed")
	}
	io.WriteString(w, body)
	for k, v := range trailers {
		w.Header().Set(k, v)
	}
}

func TestFile_MissingChangedTrailerIsNotUnchanged(t *testing.T) {
	c := fakeClient(t, func(w http.ResponseWriter, r *http.Request) { fakeFile(w, 5, "hello", nil) })
	fs, err := c.OpenFile(context.Background(), "/x", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	if _, err := io.ReadAll(fs.Body); err != nil {
		t.Fatal(err)
	}
	if _, changed := fs.Trailer(); !changed {
		t.Fatal("missing X-RC-Changed trailer treated as unchanged")
	}

	c = fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		fakeFile(w, 5, "hello", map[string]string{"X-RC-Changed": "0"})
	})
	fs, _ = c.OpenFile(context.Background(), "/x", 0, 0)
	defer fs.Body.Close()
	io.Copy(io.Discard, fs.Body)
	if _, changed := fs.Trailer(); changed {
		t.Fatal("explicit 0 must mean unchanged")
	}
}

func TestFile_ShortBodyIsUnexpectedEOF(t *testing.T) {
	c := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		fakeFile(w, 10, "12345", map[string]string{"X-RC-Changed": "0"})
	})
	fs, err := c.OpenFile(context.Background(), "/x", 4, 0) // wants 6 bytes, gets 5
	if err != nil {
		t.Fatal(err)
	}
	defer fs.Body.Close()
	if _, err := io.ReadAll(fs.Body); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("want ErrUnexpectedEOF, got %v", err)
	}
}

func TestFile_ShrinkDuringReadIsNeverClean(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	p, _ := writeRand(t, 100000)
	defer peerapi.SetAfterOpenHook(func(path string) {
		if err := os.Truncate(path, 1000); err != nil {
			t.Error(err)
		}
	})()
	for _, off := range []int64{0, 500} {
		fs, err := c.OpenFile(context.Background(), p, off, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, rerr := io.ReadAll(fs.Body)
		_, changed := fs.Trailer()
		fs.Body.Close()
		if rerr == nil && !changed {
			t.Fatalf("offset %d: shrunk file read as clean", off)
		}
		if rerr != nil && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			t.Fatalf("offset %d: %v", off, rerr)
		}
	}
}
