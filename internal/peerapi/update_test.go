package peerapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/update"
)

func hexSHA(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// updateNode is a group a, b where b has a real Stager on a temp install dir
// that never launches anything.
type updateNode struct {
	a, b      *peertest.Node
	dir       string
	isService bool
	mu        sync.Mutex
	launched  [][]string
}

func newUpdateNode(t *testing.T, isService bool) *updateNode {
	t.Helper()
	g := peertest.NewGroup(t, "a", "b")
	u := &updateNode{a: g[0], b: g[1], dir: t.TempDir(), isService: isService}
	u.b.Server.Update = update.New(update.Options{
		Dir: u.dir, Service: "RigControlTest",
		IsService: func() bool { return u.isService },
		SelfSHA:   func() string { return hexSHA([]byte("running exe")) },
		Launch: func(exe string, args []string) error {
			u.mu.Lock()
			defer u.mu.Unlock()
			u.launched = append(u.launched, append([]string{exe}, args...))
			return nil
		},
	})
	return u
}

func (u *updateNode) launches() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.launched)
}

func (u *updateNode) staged() bool {
	_, err := os.Stat(filepath.Join(u.dir, update.NewExe))
	return err == nil
}

func (u *updateNode) push(body []byte, sha string) (bool, error) {
	return u.a.Client(u.b).Update(context.Background(), bytes.NewReader(body), int64(len(body)), sha, "v9")
}

func wantPeerError(t *testing.T, err error, status int, code string, sentinel error) {
	t.Helper()
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != status || pe.Code != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
	if sentinel != nil && !errors.Is(err, sentinel) {
		t.Errorf("err %v does not match %v", err, sentinel)
	}
}

func TestUpdateRoute_Staged202(t *testing.T) {
	u := newUpdateNode(t, true)
	body := []byte("a new rc.exe")
	upToDate, err := u.push(body, hexSHA(body))
	if err != nil || upToDate {
		t.Fatalf("Update = %v, %v", upToDate, err)
	}
	if !u.staged() || u.launches() != 1 {
		t.Fatalf("staged %v, launches %d", u.staged(), u.launches())
	}
	if got := u.launched[0][8]; got != "v9" { // exe service swap --service x --dir d --expect-version v9
		t.Errorf("helper args %q", u.launched[0])
	}
	// Until the helper is done, the node says an update is in progress.
	if v, err := u.a.Client(u.b).Version(context.Background()); err != nil || !v.Updating {
		t.Errorf("version while staged: %+v, %v", v, err)
	}
	os.Remove(filepath.Join(u.dir, update.NewExe))
	if v, err := u.a.Client(u.b).Version(context.Background()); err != nil || v.Updating {
		t.Errorf("version after: %+v, %v", v, err)
	}
}

func TestUpdateRoute_ShaMismatch400(t *testing.T) {
	u := newUpdateNode(t, true)
	_, err := u.push([]byte("tampered"), hexSHA([]byte("original")))
	wantPeerError(t, err, http.StatusBadRequest, peerapi.CodeShaMismatch, update.ErrShaMismatch)
	if u.staged() || u.launches() != 0 {
		t.Errorf("staged %v, launches %d", u.staged(), u.launches())
	}
}

// zeros is an endless body that is never meant to be read in full.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestUpdateRoute_TooLarge413(t *testing.T) {
	u := newUpdateNode(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := u.a.Client(u.b).Update(ctx, io.LimitReader(zeros{}, update.MaxSize+1), update.MaxSize+1, hexSHA(nil), "v9")
	wantPeerError(t, err, http.StatusRequestEntityTooLarge, peerapi.CodeTooLarge, update.ErrTooLarge)
	if u.staged() || u.launches() != 0 {
		t.Errorf("staged %v, launches %d", u.staged(), u.launches())
	}
}

func TestUpdateRoute_NotService409(t *testing.T) {
	u := newUpdateNode(t, false)
	body := []byte("a new rc.exe")
	_, err := u.push(body, hexSHA(body))
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeNotService, update.ErrNotService)
	if u.staged() || u.launches() != 0 {
		t.Errorf("staged %v, launches %d", u.staged(), u.launches())
	}
}

func TestUpdateRoute_UpToDate(t *testing.T) {
	u := newUpdateNode(t, true)
	body := []byte("running exe")
	upToDate, err := u.push(body, hexSHA(body))
	if err != nil || !upToDate {
		t.Fatalf("Update = %v, %v; want up to date", upToDate, err)
	}
	if u.staged() || u.launches() != 0 {
		t.Errorf("staged %v, launches %d", u.staged(), u.launches())
	}
}

func TestUpdateRoute_InProgress409(t *testing.T) {
	u := newUpdateNode(t, true)
	body := []byte("a new rc.exe")
	if _, err := u.push(body, hexSHA(body)); err != nil {
		t.Fatal(err)
	}
	_, err := u.push(body, hexSHA(body))
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeUpdateInProgress, update.ErrInProgress)
	if u.launches() != 1 {
		t.Errorf("launches %d, want 1", u.launches())
	}
}

func TestUpdateRoute_BadRequests(t *testing.T) {
	u := newUpdateNode(t, true)
	c := u.a.Client(u.b)
	body := []byte("x")
	for name, tc := range map[string]struct{ sha, version string }{
		"no sha":      {"", "v9"},
		"short sha":   {"abc", "v9"},
		"no version":  {hexSHA(body), ""},
		"bad version": {hexSHA(body), "v9 --dir C:\\"},
	} {
		_, err := c.Update(context.Background(), bytes.NewReader(body), 1, tc.sha, tc.version)
		var pe *peerapi.Error
		if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest {
			t.Errorf("%s: err = %v, want 400", name, err)
		}
	}
	if u.launches() != 0 {
		t.Errorf("launches %d", u.launches())
	}
}

func TestUpdateRoute_Unavailable503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	_, err := g[0].Client(g[1]).Update(context.Background(), bytes.NewReader([]byte("x")), 1, hexSHA([]byte("x")), "v9")
	wantPeerError(t, err, http.StatusServiceUnavailable, peerapi.CodeUnavailable, nil)
}

func TestUpdateRoute_AuditedWithoutBody(t *testing.T) {
	u := newUpdateNode(t, true)
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := audit.Open(path, 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	u.b.Server.Audit = l
	body := []byte("a new rc.exe")
	if _, err := u.push(body, hexSHA(body)); err != nil {
		t.Fatal(err)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) != 1 || evs[0].Action != "POST /v1/update" || evs[0].Result != "202" ||
		evs[0].Args["sha256"] != hexSHA(body) || evs[0].Args["version"] != "v9" || evs[0].Args["size"] != float64(len(body)) {
		t.Fatalf("events: %+v", evs)
	}
	if _, ok := evs[0].Args["body"]; ok {
		t.Errorf("body noted: %+v", evs[0].Args)
	}
}

func TestVersionRoute(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.ExeSHA = func() string { return "abc123" }
	v, err := g[0].Client(g[1]).Version(context.Background())
	if err != nil || v.Version != peerapi.Version || v.ExeSHA256 != "abc123" || v.Updating {
		t.Fatalf("Version = %+v, %v", v, err)
	}
	// Without an override it is this process's exe.
	g[1].Server.ExeSHA = nil
	v, err = g[0].Client(g[1]).Version(context.Background())
	if err != nil || v.ExeSHA256 != update.OwnSHA() || len(v.ExeSHA256) != 64 {
		t.Fatalf("Version = %+v, %v", v, err)
	}
}
