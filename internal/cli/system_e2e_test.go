package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/service"
	"rigcontrol/internal/sysinfo"
	"rigcontrol/internal/testenv"
)

type fakeSys struct {
	mu      sync.Mutex
	procs   []sysinfo.Process
	gotName string
	killed  []int
	killErr map[int]error
}

func (f *fakeSys) Info(context.Context) (sysinfo.Info, error) {
	return sysinfo.Info{OS: "windows", Version: "11", Hostname: "rigpc", Uptime: 90 * time.Second, RAMTotal: 16e9, RAMUsed: 4e9, LoggedInUser: "obs"}, nil
}

func (f *fakeSys) Processes(_ context.Context, name string) ([]sysinfo.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotName = name
	var out []sysinfo.Process
	for _, p := range f.procs {
		if strings.Contains(strings.ToLower(p.Name), strings.ToLower(name)) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *fakeSys) Kill(_ context.Context, pid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, pid)
	return f.killErr[pid]
}

func (f *fakeSys) killedPIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.killed...)
}

type fakeDesk struct {
	mu      sync.Mutex
	events  []desktop.InputEvent
	monitor int
	err     error
}

func (f *fakeDesk) Monitors(context.Context) ([]desktop.Monitor, error) {
	return []desktop.Monitor{{Index: 0, Primary: true, Rect: desktop.Rect{W: 1920, H: 1080}}}, nil
}

func (f *fakeDesk) Screenshot(_ context.Context, m int) ([]byte, desktop.Rect, error) {
	f.mu.Lock()
	f.monitor = m
	f.mu.Unlock()
	if f.err != nil {
		return nil, desktop.Rect{}, f.err
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, desktop.Rect{}, err
	}
	return b.Bytes(), desktop.Rect{X: -1920, Y: 0, W: 3840, H: 1080}, nil
}

func (f *fakeDesk) Thumbnail(context.Context, int, int) ([]byte, desktop.Rect, error) {
	return nil, desktop.Rect{}, desktop.ErrUnsupported
}

func (f *fakeDesk) Input(_ context.Context, ev desktop.InputEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeDesk) got() []desktop.InputEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]desktop.InputEvent(nil), f.events...)
}

func (f *fakeSys) lastName() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gotName
}

func (f *fakeDesk) lastMonitor() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.monitor
}

func absPath(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func sysNode(t *testing.T) (*testenv.Node, *fakeSys, *fakeDesk) {
	t.Helper()
	fs := &fakeSys{procs: []sysinfo.Process{
		{PID: 10, Name: "notepad.exe", User: "obs", CPUSeconds: 1.5, MemBytes: 5e6},
		{PID: 11, Name: "Notepad.exe", User: "obs"},
		{PID: 12, Name: "nina.exe", User: "obs"},
	}, killErr: map[int]error{}}
	fd := &fakeDesk{}
	n := testenv.StartNode(t, "rig", service.WithSystem(fs), service.WithDesktop(fd))
	return n, fs, fd
}

func TestCLI_InfoJSON(t *testing.T) {
	n, _, _ := sysNode(t)
	out, errOut, code := n.RC("--json", "info", "rig")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	var info sysinfo.Info
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if info.Hostname != "rigpc" || info.Uptime != 90*time.Second || info.LoggedInUser != "obs" || len(info.Monitors) != 1 {
		t.Errorf("info: %+v", info)
	}
	out, _, code = n.RC("info", "rig")
	if code != 0 || !strings.Contains(out, "rigpc") || !strings.Contains(out, "(primary)") {
		t.Errorf("table: %d %q", code, out)
	}
}

func TestCLI_PsNameFilter(t *testing.T) {
	n, fs, _ := sysNode(t)
	out, errOut, code := n.RC("--json", "ps", "rig", "--name", "nina")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	var ps []sysinfo.Process
	if err := json.Unmarshal([]byte(out), &ps); err != nil || len(ps) != 1 || ps[0].PID != 12 || fs.lastName() != "nina" {
		t.Fatalf("%v %+v %q", err, ps, fs.lastName())
	}
	out, _, code = n.RC("--json", "ps", "rig", "--name", "zzz")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Errorf("empty: %d %q", code, out)
	}
	out, _, _ = n.RC("ps", "rig")
	if !strings.Contains(out, "PID") || !strings.Contains(out, "notepad.exe") {
		t.Errorf("table: %q", out)
	}
}

func TestCLI_KillNeedsYes(t *testing.T) {
	n, fs, _ := sysNode(t)
	for _, args := range [][]string{{"kill", "rig", "10"}, {"kill", "rig", "--name", "notepad"}} {
		_, _, code := n.RC(args...)
		if code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	if len(fs.killedPIDs()) != 0 || fs.lastName() != "" {
		t.Errorf("something was sent: %v %q", fs.killedPIDs(), fs.lastName())
	}
	if out, errOut, code := n.RC("kill", "rig", "10", "--yes"); code != 0 || !strings.Contains(out, "killed 10") {
		t.Errorf("kill: %d %q %q", code, out, errOut)
	}
}

func TestCLI_KillMessages(t *testing.T) {
	n, fs, _ := sysNode(t)
	fs.killErr[4] = sysinfo.ErrProtected
	fs.killErr[99] = sysinfo.ErrNotFound
	_, errOut, code := n.RC("kill", "rig", "4", "--yes")
	if code != 1 || !strings.Contains(errOut, "refusing to kill 4: protected system process") {
		t.Errorf("protected: %d %q", code, errOut)
	}
	_, errOut, code = n.RC("kill", "rig", "99", "--yes")
	if code != 1 || !strings.Contains(errOut, "no process 99") {
		t.Errorf("not found: %d %q", code, errOut)
	}
}

func TestCLI_KillByName(t *testing.T) {
	n, fs, _ := sysNode(t)
	out, errOut, code := n.RC("kill", "rig", "--name", "notepad", "--yes")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	if got := fs.killedPIDs(); len(got) != 2 || got[0] != 10 || got[1] != 11 {
		t.Errorf("killed %v", got)
	}
	if !strings.Contains(out, "killed 10 (notepad.exe)") || !strings.Contains(out, "killed 11 (Notepad.exe)") {
		t.Errorf("out: %q", out)
	}
	_, errOut, code = n.RC("kill", "rig", "--name", "nothing-here", "--yes")
	if code != 1 || !strings.Contains(errOut, "no process named nothing-here") {
		t.Errorf("zero matches: %d %q", code, errOut)
	}
}

func TestCLI_KillByNameIsExact(t *testing.T) {
	n, fs, _ := sysNode(t)
	_, errOut, code := n.RC("kill", "rig", "--name", "note", "--yes")
	if code != 1 || !strings.Contains(errOut, "no process named note") || len(fs.killedPIDs()) != 0 {
		t.Fatalf("substring must not kill: %d %q %v", code, errOut, fs.killedPIDs())
	}
	for _, nm := range []string{"notepad", "Notepad.exe", "NOTEPAD.EXE"} {
		fs.mu.Lock()
		fs.killed = nil
		fs.mu.Unlock()
		if _, errOut, code := n.RC("kill", "rig", "--name", nm, "--yes"); code != 0 {
			t.Fatalf("%s: %d %q", nm, code, errOut)
		}
		if got := fs.killedPIDs(); len(got) != 2 || got[0] != 10 || got[1] != 11 {
			t.Errorf("%s killed %v", nm, got)
		}
	}
}

func TestCLI_ScreenshotWritesFile(t *testing.T) {
	n, _, fd := sysNode(t)
	dst := filepath.Join(t.TempDir(), "shot.png")
	out, errOut, code := n.RC("--json", "screenshot", "rig", "--monitor", "1", "-o", dst)
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	var res struct {
		Path string       `json:"path"`
		Rect desktop.Rect `json:"rect"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if res.Path != absPath(t, dst) || res.Rect != (desktop.Rect{X: -1920, W: 3840, H: 1080}) || fd.lastMonitor() != 1 {
		t.Errorf("res %+v monitor %d", res, fd.lastMonitor())
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil || img.Bounds().Dx() != 4 {
		t.Errorf("decode: %v", err)
	}
}

func TestCLI_ScreenshotDefaultName(t *testing.T) {
	n, _, _ := sysNode(t)
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	_, errOut, code := n.RC("screenshot", "rig")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	m, _ := filepath.Glob(filepath.Join(dir, "rig-????????-??????.png"))
	if len(m) != 1 {
		t.Errorf("files: %v", m)
	}
}

func TestCLI_NoDesktopPassesPeerMessage(t *testing.T) {
	n, _, fd := sysNode(t)
	fd.mu.Lock()
	fd.err = fmt.Errorf("the desktop helper isn't running yet: %w", desktop.ErrNoDesktop)
	fd.mu.Unlock()
	_, errOut, code := n.RC("click", "rig", "1", "2")
	if code != 1 || !strings.Contains(errOut, "the desktop helper isn't running yet") || strings.Contains(errOut, "screen is locked") {
		t.Errorf("click: %d %q", code, errOut)
	}
}

func TestCLI_NoDesktop(t *testing.T) {
	n, _, fd := sysNode(t)
	fd.mu.Lock()
	fd.err = desktop.ErrNoDesktop
	fd.mu.Unlock()
	_, errOut, code := n.RC("click", "rig", "1", "2")
	if code != 1 || !strings.Contains(errOut, "no interactive desktop") {
		t.Errorf("click: %d %q", code, errOut)
	}
	_, errOut, code = n.RC("screenshot", "rig", "-o", filepath.Join(t.TempDir(), "x.png"))
	if code != 1 || !strings.Contains(errOut, "no interactive desktop") {
		t.Errorf("screenshot: %d %q", code, errOut)
	}
}

func TestCLI_ClickPassesCoordinates(t *testing.T) {
	n, _, fd := sysNode(t)
	for _, args := range [][]string{
		{"click", "rig", "640", "360"},
		{"click", "rig", "5", "6", "--right", "--double"},
		{"click", "rig", "--", "-200", "100"},
		{"move", "rig", "7", "8"},
		{"scroll", "rig", "9", "10", "--", "-3"},
		{"click", "rig", "-1920", "500"},
		{"click", "rig", "-200", "100", "--right", "--double"},
		{"click", "rig", "--right", "-200", "100"},
		{"scroll", "rig", "100", "100", "-3", "--json"},
		{"move", "rig", "--", "-5", "-5"},
	} {
		if _, errOut, code := n.RC(args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
	}
	want := []desktop.InputEvent{
		{Kind: "click", X: 640, Y: 360, Button: "left"},
		{Kind: "click", X: 5, Y: 6, Button: "right", Double: true},
		{Kind: "click", X: -200, Y: 100, Button: "left"},
		{Kind: "move", X: 7, Y: 8},
		{Kind: "scroll", X: 9, Y: 10, Delta: -3},
		{Kind: "click", X: -1920, Y: 500, Button: "left"},
		{Kind: "click", X: -200, Y: 100, Button: "right", Double: true},
		{Kind: "click", X: -200, Y: 100, Button: "right"},
		{Kind: "scroll", X: 100, Y: 100, Delta: -3},
		{Kind: "move", X: -5, Y: -5},
	}
	got := fd.got()
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, args := range [][]string{{"click", "rig", "x", "1"}, {"click", "rig", "1", "2", "--right", "--middle"}} {
		if _, _, code := n.RC(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	if len(fd.got()) != len(want) {
		t.Error("invalid click was sent")
	}
}

func TestCLI_KeyUnknownIsUsage(t *testing.T) {
	n, _, fd := sysNode(t)
	_, errOut, code := n.RC("key", "rig", "ctrl+bogus")
	if code != 2 || !strings.Contains(errOut, "bogus") {
		t.Errorf("code %d %q", code, errOut)
	}
	if len(fd.got()) != 0 {
		t.Error("an invalid key was sent")
	}
	if _, errOut, code := n.RC("key", "rig", "ctrl+s"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if g := fd.got(); len(g) != 1 || g[0].Kind != "key" || g[0].Keys != "ctrl+s" {
		t.Errorf("got %+v", g)
	}
}

func TestCLI_TypeJSONHasNoText(t *testing.T) {
	n, _, fd := sysNode(t)
	const secret = "hunter2 pass"
	for _, args := range [][]string{{"--json", "type", "rig", secret}, {"type", "rig", secret}} {
		out, errOut, code := n.RC(args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, errOut)
		}
		if strings.Contains(out, "hunter2") || strings.Contains(errOut, "hunter2") {
			t.Errorf("text echoed: %q %q", out, errOut)
		}
		if args[0] == "--json" {
			var res struct {
				OK    bool `json:"ok"`
				Chars int  `json:"chars"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil || !res.OK || res.Chars != len([]rune(secret)) {
				t.Errorf("json: %v %q", err, out)
			}
		}
	}
	if g := fd.got(); len(g) != 2 || g[0].Text != secret {
		t.Errorf("got %+v", g)
	}
}

func TestCLI_KeyCtrlAltDelUsesSAS(t *testing.T) {
	fd := &fakeDesk{}
	sasCalls := 0
	n := testenv.StartNode(t, "rig", service.WithDesktop(fd), service.WithSAS(func() error { sasCalls++; return nil }))
	for _, keys := range []string{"ctrl+alt+del", "Delete+ALT+Ctrl", "alt+ctrl+delete"} {
		out, errOut, code := n.RC("--json", "key", "rig", keys)
		if code != 0 {
			t.Fatalf("%s: %d %s", keys, code, errOut)
		}
		var res struct{ OK, SAS bool }
		if err := json.Unmarshal([]byte(out), &res); err != nil || !res.OK || !res.SAS {
			t.Fatalf("%s: stdout %q (%v)", keys, out, err)
		}
	}
	if sasCalls != 3 {
		t.Errorf("SAS called %d times, want 3", sasCalls)
	}
	if len(fd.got()) != 0 {
		t.Errorf("Ctrl+Alt+Del went through /v1/input: %+v", fd.got())
	}
	// Other chords still go to the input route.
	if _, errOut, code := n.RC("key", "rig", "ctrl+alt+x"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if g := fd.got(); len(g) != 1 || g[0].Keys != "ctrl+alt+x" || sasCalls != 3 {
		t.Errorf("got %+v, sas %d", g, sasCalls)
	}
}

func TestCLI_KeyCtrlAltDelNeedsService(t *testing.T) {
	n, _, fd := sysNode(t)
	_, errOut, code := n.RC("key", "rig", "ctrl+alt+del")
	if code != 1 || !strings.Contains(errOut, "Ctrl+Alt+Del needs the installed RigControl service on rig") {
		t.Errorf("code %d %q", code, errOut)
	}
	if len(fd.got()) != 0 {
		t.Error("input was sent")
	}
}
