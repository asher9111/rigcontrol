package peerapi_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peerapi/peertest"
	"rigcontrol/internal/session"
	"rigcontrol/internal/sysinfo"
)

type fakeSystem struct {
	info     sysinfo.Info
	procs    []sysinfo.Process
	gotName  string
	killErr  error
	killedID int
}

func (f *fakeSystem) Info(context.Context) (sysinfo.Info, error) { return f.info, nil }
func (f *fakeSystem) Processes(_ context.Context, n string) ([]sysinfo.Process, error) {
	f.gotName = n
	return f.procs, nil
}
func (f *fakeSystem) Kill(_ context.Context, pid int) error { f.killedID = pid; return f.killErr }

type fakeDesktop struct {
	mons     []desktop.Monitor
	shotMon  int
	inputErr error
	gotEv    desktop.InputEvent
}

func (f *fakeDesktop) Monitors(context.Context) ([]desktop.Monitor, error) { return f.mons, nil }
func (f *fakeDesktop) Screenshot(_ context.Context, m int) ([]byte, desktop.Rect, error) {
	f.shotMon = m
	return []byte("\x89PNG\r\n\x1a\nfake"), desktop.Rect{X: -1920, Y: 0, W: 3840, H: 1080}, nil
}
func (f *fakeDesktop) Thumbnail(context.Context, int, int) ([]byte, desktop.Rect, error) {
	return nil, desktop.Rect{}, desktop.ErrUnsupported
}
func (f *fakeDesktop) Input(_ context.Context, ev desktop.InputEvent) error {
	f.gotEv = ev
	return f.inputErr
}

func TestSysInfo_OverPeer(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	g[1].Server.System = &fakeSystem{info: sysinfo.Info{OS: "windows", Hostname: "rig", Uptime: 90 * time.Second, RAMTotal: 8}}
	g[1].Server.Desktop = &fakeDesktop{mons: []desktop.Monitor{{Index: 0, Primary: true, Rect: desktop.Rect{W: 1920, H: 1080}}}}
	info, err := g[0].Client(g[1]).SysInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.Hostname != "rig" || info.Uptime != 90*time.Second || len(info.Monitors) != 1 || info.RCVersion != peerapi.Version {
		t.Errorf("info: %+v", info)
	}

	// No desktop: monitors is an empty, non-nil list.
	g[1].Server.Desktop = nil
	info, err = g[0].Client(g[1]).SysInfo(context.Background())
	if err != nil || info.Monitors == nil || len(info.Monitors) != 0 {
		t.Errorf("no desktop: %v %+v", err, info.Monitors)
	}
}

func TestPs_FilterPassed(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fs := &fakeSystem{procs: []sysinfo.Process{{PID: 7, Name: "notepad.exe"}}}
	g[1].Server.System = fs
	ps, err := g[0].Client(g[1]).Processes(context.Background(), "note pad&")
	if err != nil || len(ps) != 1 || ps[0].PID != 7 || fs.gotName != "note pad&" {
		t.Fatalf("%v %+v %q", err, ps, fs.gotName)
	}
}

func TestKill_ErrorMapping(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fs := &fakeSystem{}
	g[1].Server.System = fs
	c := g[0].Client(g[1])
	ctx := context.Background()

	if err := c.Kill(ctx, 123); err != nil || fs.killedID != 123 {
		t.Fatalf("kill: %v %d", err, fs.killedID)
	}
	fs.killErr = sysinfo.ErrNotFound
	err := c.Kill(ctx, 5)
	var pe *peerapi.Error
	if !errors.Is(err, sysinfo.ErrNotFound) || !errors.As(err, &pe) || pe.Code != peerapi.CodeNotFound || pe.Status != 404 {
		t.Errorf("vanished: %v", err)
	}
	fs.killErr = sysinfo.ErrProtected
	err = c.Kill(ctx, 4)
	if !errors.Is(err, sysinfo.ErrProtected) || !errors.As(err, &pe) || pe.Code != peerapi.CodeForbidden || pe.Status != 403 {
		t.Errorf("protected: %v", err)
	}
}

func TestScreenshot_ReturnsPNGAndRect(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fd := &fakeDesktop{}
	g[1].Server.Desktop = fd
	c := g[0].Client(g[1])
	png, rect, err := c.Screenshot(context.Background(), -1)
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") || rect != (desktop.Rect{X: -1920, W: 3840, H: 1080}) || fd.shotMon != -1 {
		t.Fatalf("%v %q %+v %d", err, png, rect, fd.shotMon)
	}
	if _, _, err = c.Screenshot(context.Background(), 2); err != nil || fd.shotMon != 2 {
		t.Fatalf("monitor 2: %v %d", err, fd.shotMon)
	}
	err = c.Do(context.Background(), http.MethodGet, "/v1/screenshot?monitor=abc", nil, nil)
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 400 {
		t.Errorf("bad monitor: %v", err)
	}
}

func TestInput_NoDesktop409(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fd := &fakeDesktop{inputErr: desktop.ErrNoDesktop}
	g[1].Server.Desktop = fd
	c := g[0].Client(g[1])
	err := c.Input(context.Background(), desktop.InputEvent{Kind: "click", X: 1, Y: 2, Button: "left"})
	var pe *peerapi.Error
	if !errors.Is(err, desktop.ErrNoDesktop) || !errors.As(err, &pe) || pe.Status != 409 || pe.Code != "no_desktop" {
		t.Fatalf("err: %v", err)
	}
	fd.inputErr = nil
	if err := c.Input(context.Background(), desktop.InputEvent{Kind: "key", Keys: "ctrl+c"}); err != nil || fd.gotEv.Keys != "ctrl+c" {
		t.Fatalf("%v %+v", err, fd.gotEv)
	}
	fd.inputErr = desktop.ErrUnsupported
	err = c.Input(context.Background(), desktop.InputEvent{Kind: "move"})
	if !errors.As(err, &pe) || pe.Status != 503 || pe.Code != peerapi.CodeUnavailable {
		t.Errorf("unsupported: %v", err)
	}
}

func TestInput_CaseVariantTextNotInAudit(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	a, b := g[0], g[1]
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := audit.Open(path, 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b.Server.Audit = l
	b.Server.Desktop = &fakeDesktop{}
	body := map[string]any{"kind": "type", "Text": "secret"}
	if err := a.Client(b).Do(context.Background(), http.MethodPost, "/v1/input", body, nil); err != nil {
		t.Fatal(err)
	}
	evs, _ := l.Read(time.Time{})
	if len(evs) < 1 || evs[0].Args["text_len"] != float64(6) {
		t.Fatalf("events: %+v", evs)
	}
	for k := range evs[0].Args {
		if strings.EqualFold(k, "text") {
			t.Errorf("text key %q present: %+v", k, evs[0].Args)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "secret") {
		t.Errorf("typed text leaked into audit log: %s", raw)
	}
}

func TestInput_TypedTextNotInAudit(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	a, b := g[0], g[1]
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := audit.Open(path, 1<<20, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	b.Server.Audit = l
	b.Server.Desktop = &fakeDesktop{}
	if err := a.Client(b).Input(context.Background(), desktop.InputEvent{Kind: "type", Text: "hello world"}); err != nil {
		t.Fatal(err)
	}
	// Malformed bodies must not leak either.
	_ = a.Client(b).Do(context.Background(), http.MethodPost, "/v1/input", []any{"hello world"}, nil)
	evs, _ := l.Read(time.Time{})
	if len(evs) < 1 || evs[0].Action != "POST /v1/input" || evs[0].Args["kind"] != "type" || evs[0].Args["text_len"] != float64(11) {
		t.Fatalf("events: %+v", evs)
	}
	if _, ok := evs[0].Args["text"]; ok {
		t.Errorf("text present: %+v", evs[0].Args)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hello world") {
		t.Errorf("typed text leaked into audit log: %s", raw)
	}
}

func TestNilSystem503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	c := g[0].Client(g[1])
	ctx := context.Background()
	var pe *peerapi.Error
	for name, err := range map[string]error{
		"sysinfo": func() error { _, e := c.SysInfo(ctx); return e }(),
		"ps":      func() error { _, e := c.Processes(ctx, ""); return e }(),
		"kill":    c.Kill(ctx, 9),
		"shot":    func() error { _, _, e := c.Screenshot(ctx, -1); return e }(),
		"input":   c.Input(ctx, desktop.InputEvent{Kind: "move"}),
	} {
		if !errors.As(err, &pe) || pe.Status != 503 || pe.Code != peerapi.CodeUnavailable || !strings.Contains(pe.Message, "not available on this machine") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type powerCall struct {
	kind   string
	delay  time.Duration
	reason string
}

type fakePower struct {
	calls chan powerCall
	err   error
}

func newFakePower() *fakePower { return &fakePower{calls: make(chan powerCall, 4)} }

func (f *fakePower) Reboot(d time.Duration, r string) error {
	f.calls <- powerCall{"reboot", d, r}
	return f.err
}
func (f *fakePower) Shutdown(d time.Duration, r string) error {
	f.calls <- powerCall{"shutdown", d, r}
	return f.err
}
func (f *fakePower) Logoff() error { f.calls <- powerCall{kind: "logoff"}; return f.err }

func (f *fakePower) next(t *testing.T) powerCall {
	t.Helper()
	select {
	case c := <-f.calls:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("power was not called")
		return powerCall{}
	}
}

func (f *fakePower) none(t *testing.T) {
	t.Helper()
	select {
	case c := <-f.calls:
		t.Fatalf("unexpected power call: %+v", c)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestPowerRoute_CallsFakeWithDelay(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fp := newFakePower()
	g[1].Server.Power = fp
	g[1].Server.LogoffDelay = time.Millisecond
	g[1].Server.HasUserSession = func() bool { return true }
	c := g[0].Client(g[1])
	ctx := context.Background()

	for _, act := range []string{"reboot", "shutdown"} {
		if err := c.Power(ctx, act); err != nil {
			t.Fatalf("%s: %v", act, err)
		}
		got := fp.next(t)
		if got.kind != act || got.delay != 10*time.Second || got.reason != "RigControl: "+act+" requested by a" {
			t.Errorf("%s: %+v", act, got)
		}
	}
	if err := c.Power(ctx, "logoff"); err != nil {
		t.Fatal(err)
	}
	if got := fp.next(t); got.kind != "logoff" {
		t.Errorf("logoff: %+v", got)
	}

	// The answer is 202 with the action and delay.
	var resp struct {
		Action string `json:"action"`
		DelayS int    `json:"delay_s"`
	}
	if err := c.Do(ctx, http.MethodPost, "/v1/power", map[string]string{"action": "reboot"}, &resp); err != nil || resp.Action != "reboot" || resp.DelayS != 10 {
		t.Errorf("response: %v %+v", err, resp)
	}
	fp.next(t)
}

func TestPowerRoute_LogoffWaitsBeforeActing(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fp := newFakePower()
	g[1].Server.Power = fp
	g[1].Server.LogoffDelay = time.Hour
	g[1].Server.HasUserSession = func() bool { return true }
	if err := g[0].Client(g[1]).Power(context.Background(), "logoff"); err != nil {
		t.Fatal(err)
	}
	fp.none(t)
}

func TestPowerRoute_UnknownAction400(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fp := newFakePower()
	g[1].Server.Power = fp
	err := g[0].Client(g[1]).Power(context.Background(), "hibernate")
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 400 || pe.Code != peerapi.CodeBadRequest {
		t.Fatalf("err: %v", err)
	}
	fp.none(t)
}

func TestPowerRoute_NoPower503(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	err := g[0].Client(g[1]).Power(context.Background(), "reboot")
	var pe *peerapi.Error
	if !errors.As(err, &pe) || pe.Status != 503 || pe.Code != peerapi.CodeUnavailable {
		t.Fatalf("err: %v", err)
	}
}

func TestPowerRoute_LogoffNobodyLoggedIn409(t *testing.T) {
	g := peertest.NewGroup(t, "a", "b")
	fp := newFakePower()
	g[1].Server.Power = fp
	g[1].Server.LogoffDelay = time.Millisecond
	g[1].Server.HasUserSession = func() bool { return false }
	err := g[0].Client(g[1]).Power(context.Background(), "logoff")
	var pe *peerapi.Error
	if !errors.Is(err, session.ErrNoUserSession) || !errors.As(err, &pe) || pe.Status != 409 || pe.Code != peerapi.CodeNoUserSession {
		t.Fatalf("err: %v", err)
	}
	fp.none(t)
}
