//go:build windows

package winsvc

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/config"
)

// adminEnv is the real system except for the system PATH (kept in a string),
// the firewall and the Ctrl+Alt+Del policy (left alone; kept in memory).
type adminEnv struct {
	Env
	path      string
	sasExists bool
	sasValue  uint32
}

func (e *adminEnv) SASPolicy() (uint32, bool, error) { return e.sasValue, e.sasExists, nil }
func (e *adminEnv) SetSASPolicy(v uint32) error      { e.sasValue, e.sasExists = v, true; return nil }
func (e *adminEnv) DeleteSASPolicy() error           { e.sasValue, e.sasExists = 0, false; return nil }

func (e *adminEnv) AddToSystemPath(dir string) error {
	e.path = AddPathEntry(e.path, dir)
	return nil
}
func (e *adminEnv) RemoveFromSystemPath(dir string) error {
	e.path = RemovePathEntry(e.path, dir)
	return nil
}
func (e *adminEnv) PathHas(dir string) bool { return HasPathEntry(e.path, dir) }

// The real Installed-apps entry is left alone: it may be the owner's
// RigControl.
func (e *adminEnv) WriteUninstallEntry(UninstallEntry) error { return nil }
func (e *adminEnv) RemoveUninstallEntry() error              { return nil }
func (e *adminEnv) UninstallEntryExists() bool               { return false }
func (e *adminEnv) SetUninstallDisplayVersion(string) error  { return nil }
func (e *adminEnv) ProgramFilesWarning() string              { return "" }

func (e *adminEnv) EnsureFirewall(int, int) {}
func (e *adminEnv) RemoveFirewall() error   { return nil }
func (e *adminEnv) FirewallOK() bool        { return true }

func adminInstallTest(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("RC_ADMIN_TESTS=1 needs an elevated console")
	}
	oldName, oldDir := serviceName, installDir
	t.Cleanup(func() { serviceName, installDir = oldName, oldDir })
	serviceName = "RigControlTest"
	tmp := t.TempDir()
	installDir = filepath.Join(tmp, "install")

	m, _, err := System(config.Config{}, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if m.Exists(serviceName) {
		t.Fatalf("service %s already exists; remove it first (sc.exe delete %s)", serviceName, serviceName)
	}
	t.Cleanup(func() {
		if m.Exists(serviceName) {
			_ = m.Stop(serviceName, 30*time.Second)
			_ = m.Delete(serviceName)
		}
	})

	// A fresh rc.exe to install.
	src := filepath.Join(tmp, "src", "rc.exe")
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go.exe")
	build := exec.Command(goBin, "build", "-o", src, "rigcontrol/cmd/rc")
	build.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	// Loopback only, no discovery, its own pipe: nothing reaches the network
	// or collides with a real RigControl node.
	cfg := config.Default()
	cfg.DataDir = filepath.Join(tmp, "data")
	cfg.Pipe = fmt.Sprintf(`\\.\pipe\rigcontrol-admintest-%d-%d`, os.Getpid(), time.Now().UnixNano())
	cfg.Port, cfg.ListenHost, cfg.DiscoveryPort = 0, "127.0.0.1", 0

	_, real, err := System(cfg, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	e := &adminEnv{Env: real, path: `C:\Windows`}
	res, err := Install(m, e, cfg, src)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	t.Logf("install steps: %q warnings: %q", res.Steps, res.Warnings)
	if _, err := os.Stat(filepath.Join(installDir, "rc.exe")); err != nil {
		t.Fatal(err)
	}
	st := Status(m, e)
	if !st.Installed || st.State != "running" || !st.PipeOK || st.Version == "" || !st.PathOK {
		t.Fatalf("status after install = %+v", st)
	}

	// Again: an upgrade over the running service.
	if _, err := Install(m, e, cfg, src); err != nil {
		t.Fatalf("second install: %v", err)
	}

	if _, err := Uninstall(m, e, cfg.DataDir, false); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for m.Exists(serviceName) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if m.Exists(serviceName) {
		t.Fatal("service still exists after uninstall")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "config.json")); err != nil {
		t.Fatalf("data folder not kept: %v", err)
	}
}
