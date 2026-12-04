package service

import (
	"testing"

	"rigcontrol/internal/desktop"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/runners"
	"rigcontrol/internal/session"
	"rigcontrol/internal/sysinfo"
)

type fakeSystem struct{ sysinfo.System }

type fakeDesktop struct{ desktop.Desktop }

type fakeLauncher struct{ session.Launcher }

func TestStartOptions_DefaultsAndOverrides(t *testing.T) {
	d := newDeps(nil)
	if d.system == nil || d.desktop == nil {
		t.Fatalf("defaults missing: %+v", d)
	}
	if _, ok := d.system.(fakeSystem); ok {
		t.Fatal("default system is a fake")
	}
	if d.launcher != nil {
		t.Fatalf("default launcher = %v, want nil", d.launcher)
	}
	if r := buildRunners(d, "rig", nil)[jobs.KindExec].(runners.ExecRunner); r.Launcher != nil || r.Machine != "rig" {
		t.Fatalf("default ExecRunner = %+v", r)
	}

	fs, fd, fl := fakeSystem{}, fakeDesktop{}, &fakeLauncher{}
	d = newDeps([]Option{WithSystem(fs), WithDesktop(fd), WithLauncher(fl)})
	if d.system != (sysinfo.System)(fs) || d.desktop != (desktop.Desktop)(fd) || d.launcher != session.Launcher(fl) {
		t.Fatalf("overrides not applied: %+v", d)
	}
	r := buildRunners(d, "rig", nil)[jobs.KindExec].(runners.ExecRunner)
	if r.Launcher != session.Launcher(fl) {
		t.Fatalf("Launcher did not reach ExecRunner: %+v", r)
	}
}
