package peerapi_test

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/session"
)

type fakeStarter struct {
	argv []string
	cwd  string
	pid  int
	err  error
}

func (f *fakeStarter) StartUser(session.UserSpec) (session.UserProcess, error) {
	return nil, errors.New("unused")
}
func (f *fakeStarter) StartAsUser(argv []string, cwd string) (int, error) {
	f.argv, f.cwd = argv, cwd
	return f.pid, f.err
}

func TestStart_UsesLauncher(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fl := &fakeStarter{pid: 4242}
	g[1].Server.Launcher = fl
	pid, err := g[0].Client(g[1]).Start(context.Background(), []string{"notepad.exe", "x.txt"}, `C:\work`)
	if err != nil || pid != 4242 {
		t.Fatalf("pid=%d err=%v", pid, err)
	}
	if len(fl.argv) != 2 || fl.argv[0] != "notepad.exe" || fl.cwd != `C:\work` {
		t.Errorf("got %v in %q", fl.argv, fl.cwd)
	}
}

func TestStart_NoUserSession409(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.Launcher = &fakeStarter{err: session.ErrNoUserSession}
	_, err := g[0].Client(g[1]).Start(context.Background(), []string{"notepad.exe"}, "")
	var pe *peerapi.Error
	if !errors.Is(err, session.ErrNoUserSession) || !errors.As(err, &pe) || pe.Status != http.StatusConflict || pe.Code != "no_user_session" {
		t.Fatalf("err = %v", err)
	}
}

func TestStart_EmptyArgv400(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.Launcher = &fakeStarter{}
	_, err := g[0].Client(g[1]).Start(context.Background(), nil, "")
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
}

func TestStart_ForegroundStartsDetached(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	argv := []string{"sh", "-c", "exit 0"}
	if runtime.GOOS == "windows" {
		argv = []string{"cmd", "/c", "exit 0"}
	}
	pid, err := g[0].Client(g[1]).Start(context.Background(), argv, "")
	if err != nil || pid <= 0 {
		t.Fatalf("pid=%d err=%v", pid, err)
	}
	_, err = g[0].Client(g[1]).Start(context.Background(), []string{"definitely-not-a-program-xyz"}, "")
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != http.StatusBadRequest || pe.Code != "bad_request" {
		t.Errorf("missing program: %v", err)
	}
}

func TestStart_Audited(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	lg, err := audit.Open(t.TempDir()+"/audit.log", 1<<20, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lg.Close()
	g[1].Server.Audit = lg
	g[1].Server.Launcher = &fakeStarter{pid: 1}
	if _, err := g[0].Client(g[1]).Start(context.Background(), []string{"x.exe"}, ""); err != nil {
		t.Fatal(err)
	}
	evs, err := lg.Read(time.Time{})
	if err != nil || len(evs) == 0 || evs[len(evs)-1].Action != "POST /v1/start" {
		t.Fatalf("audit: %v %+v", err, evs)
	}
}
