package cli_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"rigcontrol/internal/service"
	"rigcontrol/internal/testenv"
)

type fakePower struct {
	mu    sync.Mutex
	calls []string
	ch    chan string
}

func newFakePower() *fakePower { return &fakePower{ch: make(chan string, 8)} }

func (f *fakePower) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
	f.ch <- s
}
func (f *fakePower) Reboot(time.Duration, string) error   { f.rec("reboot"); return nil }
func (f *fakePower) Shutdown(time.Duration, string) error { f.rec("shutdown"); return nil }
func (f *fakePower) Logoff() error                        { f.rec("logoff"); return nil }

func (f *fakePower) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func TestCLI_PowerNeedsYes(t *testing.T) {
	fp := newFakePower()
	n := testenv.StartNode(t, "rig", service.WithPower(fp))
	for _, act := range []string{"reboot", "shutdown", "logoff"} {
		out, _, code := n.RC("power", "rig", act)
		if code != 2 || out != "" {
			t.Errorf("%s: code %d out %q, want 2", act, code, out)
		}
	}
	if _, _, code := n.RC("power", "rig", "hibernate", "--yes"); code != 2 {
		t.Errorf("unknown action: code %d, want 2", code)
	}
	time.Sleep(200 * time.Millisecond)
	if c := fp.got(); len(c) != 0 {
		t.Errorf("power was called: %v", c)
	}
}

func TestCLI_PowerRebootJSON(t *testing.T) {
	fp := newFakePower()
	n := testenv.StartNode(t, "rig", service.WithPower(fp))
	out, errOut, code := n.RC("--json", "power", "rig", "reboot", "--yes")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	var got struct {
		Machine string `json:"machine"`
		Action  string `json:"action"`
		DelayS  int    `json:"delay_s"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Machine != "rig" || got.Action != "reboot" || got.DelayS != 10 {
		t.Fatalf("%v %+v %q", err, got, out)
	}
	select {
	case a := <-fp.ch:
		if a != "reboot" {
			t.Errorf("called %s", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fake not called")
	}
	out, _, code = n.RC("power", "rig", "shutdown", "--yes")
	if code != 0 || !strings.Contains(out, "rig will shut down in 10 seconds") {
		t.Errorf("shutdown: %d %q", code, out)
	}
	<-fp.ch
}
