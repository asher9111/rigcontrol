package peerapi_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/update"
)

func (u *updateNode) pushViewer(body []byte, sha string) (update.ViewerResult, error) {
	return u.a.Client(u.b).UpdateViewer(context.Background(), bytes.NewReader(body), int64(len(body)), sha)
}

func TestUpdateViewerRoute_ReplacesAndThenUpToDate(t *testing.T) {
	u := newUpdateNode(t, true)
	body := []byte("a new rc-viewer.exe")
	res, err := u.pushViewer(body, hexSHA(body))
	if err != nil || res != (update.ViewerResult{}) {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if b, err := os.ReadFile(filepath.Join(u.dir, update.ViewerExe)); err != nil || !bytes.Equal(b, body) {
		t.Fatalf("installed viewer = %q, %v", b, err)
	}
	if res, err := u.pushViewer(body, hexSHA(body)); err != nil || !res.UpToDate {
		t.Fatalf("again: res = %+v, err = %v", res, err)
	}
	if u.launches() != 0 {
		t.Fatalf("a viewer update launched %d helpers", u.launches())
	}
}

func TestUpdateViewerRoute_Errors(t *testing.T) {
	u := newUpdateNode(t, true)
	_, err := u.pushViewer([]byte("damaged"), hexSHA([]byte("good")))
	wantPeerError(t, err, http.StatusBadRequest, peerapi.CodeShaMismatch, update.ErrShaMismatch)

	_, err = u.a.Client(u.b).UpdateViewer(context.Background(), bytes.NewReader([]byte("x")), 1, "not-a-sha")
	wantPeerError(t, err, http.StatusBadRequest, peerapi.CodeBadRequest, nil)

	u.isService = false
	_, err = u.pushViewer([]byte("v"), hexSHA([]byte("v")))
	wantPeerError(t, err, http.StatusConflict, peerapi.CodeNotService, update.ErrNotService)
}

func TestUpdateViewerRoute_Unavailable503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	_, err := g[0].Client(g[1]).UpdateViewer(context.Background(), bytes.NewReader([]byte("x")), 1, hexSHA([]byte("x")))
	wantPeerError(t, err, http.StatusServiceUnavailable, peerapi.CodeUnavailable, nil)
}

// A node from before the viewer route answers 404: the client reports
// ErrViewerUnsupported so `rc update` can say why.
func TestUpdateViewerRoute_OldNode(t *testing.T) {
	g := peertest.NewGroupWith(t, func(name string, h http.Handler) http.Handler {
		if name != "b" {
			return h
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/update/viewer" {
				http.NotFound(w, r) // what a node's mux without the route answers
				return
			}
			h.ServeHTTP(w, r)
		})
	}, "a", "b")
	_, err := g[0].Client(g[1]).UpdateViewer(context.Background(), bytes.NewReader([]byte("x")), 1, hexSHA([]byte("x")))
	if !errors.Is(err, peerapi.ErrViewerUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateViewerRoute_AuditedWithoutBody(t *testing.T) {
	u := newUpdateNode(t, true)
	l, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"), 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	u.b.Server.Audit = l
	body := []byte("a new rc-viewer.exe")
	if _, err := u.pushViewer(body, hexSHA(body)); err != nil {
		t.Fatal(err)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) != 1 || evs[0].Action != "POST /v1/update/viewer" || evs[0].Result != "200" ||
		evs[0].Args["sha256"] != hexSHA(body) || evs[0].Args["size"] != float64(len(body)) {
		t.Fatalf("events: %+v", evs)
	}
	if _, ok := evs[0].Args["body"]; ok {
		t.Errorf("body noted: %+v", evs[0].Args)
	}
}
