package audit_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/audit"
)

func ev(i int, at time.Time) audit.Event {
	return audit.Event{Time: at, Peer: "a", PeerFP: "fp", Action: fmt.Sprintf("GET /v1/x/%d", i), Result: "200"}
}

func TestRotate_KeepsFive(t *testing.T) {
	dir := t.TempDir()
	l, err := audit.Open(filepath.Join(dir, "audit.log"), 1024, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	now := time.Now()
	for i := 0; i < 50; i++ {
		l.Write(ev(i, now.Add(time.Duration(i)*time.Second)))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "audit*.log"))
	if len(files) != 5 {
		t.Fatalf("files = %v, want 5", files)
	}
	for _, f := range files {
		if fi, _ := os.Stat(f); fi.Size() > 1024 {
			t.Errorf("%s is %d bytes, over the limit", f, fi.Size())
		}
	}
	got, err := l.Read(time.Time{})
	if err != nil || len(got) == 0 {
		t.Fatalf("read: %v %d", err, len(got))
	}
	if last := got[len(got)-1]; last.Action != "GET /v1/x/49" {
		t.Errorf("newest = %q", last.Action)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Time.Before(got[i-1].Time) {
			t.Fatal("not oldest first")
		}
	}
}

func TestRead_Since(t *testing.T) {
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		l.Write(ev(i, base.Add(time.Duration(i)*time.Hour)))
	}
	got, err := l.Read(base.Add(2 * time.Hour))
	if err != nil || len(got) != 3 || got[0].Action != "GET /v1/x/2" {
		t.Fatalf("since: %v %+v", err, got)
	}
}

func TestRead_SkipsMalformed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.log")
	l, err := audit.Open(p, 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Write(ev(1, time.Now()))
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{not json\n\n")
	f.Close()
	l.Write(ev(2, time.Now()))
	got, err := l.Read(time.Time{})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v %d", err, len(got))
	}
}

func TestReopenContinuesSize(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.log")
	l, _ := audit.Open(p, 1<<20, 2)
	l.Write(ev(1, time.Now()))
	l.Close()
	l, _ = audit.Open(p, 1<<20, 2)
	defer l.Close()
	l.Write(ev(2, time.Now()))
	got, _ := l.Read(time.Time{})
	if len(got) != 2 {
		t.Fatalf("got %d", len(got))
	}
}

func TestConcurrentWrites(t *testing.T) {
	l, _ := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	defer l.Close()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				l.Write(audit.Event{Time: time.Now(), Action: strings.Repeat("x", 50), Result: "200"})
			}
		}(i)
	}
	wg.Wait()
	got, _ := l.Read(time.Time{})
	if len(got) != 400 {
		t.Fatalf("got %d, want 400", len(got))
	}
}

func TestNilLogIsSafe(t *testing.T) {
	var l *audit.Log
	l.Write(audit.Event{})
	if got, err := l.Read(time.Time{}); err != nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
}

func TestRead_CapsToNewest(t *testing.T) {
	l, _ := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<30, 2)
	defer l.Close()
	base := time.Now()
	n := audit.MaxRead + 50
	for i := 0; i < n; i++ {
		l.Write(ev(i, base.Add(time.Duration(i)*time.Millisecond)))
	}
	got, err := l.Read(time.Time{})
	if err != nil || len(got) != audit.MaxRead || got[len(got)-1].Action != fmt.Sprintf("GET /v1/x/%d", n-1) || got[0].Action != "GET /v1/x/50" {
		t.Fatalf("%v len=%d first=%s", err, len(got), got[0].Action)
	}
}
