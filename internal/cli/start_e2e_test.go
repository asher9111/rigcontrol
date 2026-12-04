package cli_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"rigcontrol/internal/service"
	"rigcontrol/internal/session"
	"rigcontrol/internal/testenv"
)

type fakeLauncher struct {
	mu   sync.Mutex
	err  error
	argv []string
	cwd  string
}

func (f *fakeLauncher) StartUser(session.UserSpec) (session.UserProcess, error) {
	return nil, f.err
}

func (f *fakeLauncher) StartAsUser(argv []string, cwd string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.argv, f.cwd = argv, cwd
	return 777, f.err
}

func TestCLI_ExecNoUserSessionHint(t *testing.T) {
	n := testenv.StartNode(t, "rig", service.WithLauncher(&fakeLauncher{err: session.ErrNoUserSession}))
	out, errOut, code := n.RC("exec", "rig", "--", "cmd", "/c", "echo", "hi")
	if code != 1 || !strings.Contains(errOut, "--as system") || !strings.Contains(errOut, "nobody is logged in on rig") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestCLI_StartPrintsPID(t *testing.T) {
	fl := &fakeLauncher{}
	n := testenv.StartNode(t, "rig", service.WithLauncher(fl))
	out, errOut, code := n.RC("start", "rig", "--cwd", `D:\NINA`, "--", "NINA.exe", "-x")
	if code != 0 || strings.TrimSpace(out) != "started NINA.exe on rig (pid 777)" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if strings.Join(fl.argv, " ") != "NINA.exe -x" || fl.cwd != `D:\NINA` {
		t.Errorf("launcher got %v in %q", fl.argv, fl.cwd)
	}
	out, _, code = n.RC("--json", "start", "rig", "--", "NINA.exe")
	var v struct{ PID int }
	if code != 0 || json.Unmarshal([]byte(out), &v) != nil || v.PID != 777 {
		t.Errorf("json: code=%d out=%q", code, out)
	}
}

func TestCLI_StartNoUserSession(t *testing.T) {
	n := testenv.StartNode(t, "rig", service.WithLauncher(&fakeLauncher{err: session.ErrNoUserSession}))
	_, errOut, code := n.RC("start", "rig", "--", "notepad.exe")
	if code != 1 || !strings.Contains(errOut, "log in first") || !strings.Contains(errOut, "rc exec --as system") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestCLI_StartNeedsDash(t *testing.T) {
	n := testenv.StartNode(t, "rig")
	if _, _, code := n.RC("start", "rig", "notepad.exe"); code != 2 {
		t.Errorf("code=%d, want 2", code)
	}
}
