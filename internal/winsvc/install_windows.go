package winsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"rigcontrol/internal/acl"
	"rigcontrol/internal/config"
	"rigcontrol/internal/firewall"
	"rigcontrol/internal/localapi"
)

const serviceDescription = "Lets your other PCs on the local network control this PC (rc)."

// System returns the real service manager and system for cfg's node.
// Problems adding firewall rules are reported on errw, added rules on out.
func System(cfg config.Config, out, errw io.Writer) (Manager, Env, error) {
	return scm{}, &sysEnv{cfg: cfg, out: out, errw: errw}, nil
}

// scm is the Manager on the Windows service control manager. Exists and
// State open the SCM with query rights only, so they work non-elevated.
type scm struct{}

// withService opens service name with svcAccess and runs f on it.
func withService(name string, svcAccess uint32, f func(s *mgr.Service) error) error {
	h, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return err
	}
	defer windows.CloseServiceHandle(h)
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	sh, err := windows.OpenService(h, p, svcAccess)
	if err != nil {
		return err
	}
	s := &mgr.Service{Name: name, Handle: sh}
	defer s.Close()
	return f(s)
}

func (scm) Exists(name string) bool {
	err := withService(name, windows.SERVICE_QUERY_STATUS, func(*mgr.Service) error { return nil })
	return err == nil || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

func (scm) State(name string) (string, error) {
	var state string
	err := withService(name, windows.SERVICE_QUERY_STATUS, func(s *mgr.Service) error {
		st, err := s.Query()
		state = stateName(st.State)
		return err
	})
	return state, err
}

func stateName(s svc.State) string {
	switch s {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start_pending"
	case svc.StopPending:
		return "stop_pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue_pending"
	case svc.PausePending:
		return "pause_pending"
	case svc.Paused:
		return "paused"
	}
	return "unknown"
}

// Stop asks the service to stop and waits until it has stopped and its
// process has exited (so its exe can be replaced).
func (scm) Stop(name string, timeout time.Duration) error {
	return withService(name, windows.SERVICE_STOP|windows.SERVICE_QUERY_STATUS, func(s *mgr.Service) error {
		deadline := time.Now().Add(timeout)
		var proc windows.Handle
		defer func() {
			if proc != 0 {
				windows.CloseHandle(proc)
			}
		}()
		for {
			st, err := s.Query()
			if err != nil {
				return err
			}
			if proc == 0 && st.ProcessId != 0 {
				// Held from here on, so the PID cannot be reused under us.
				proc, _ = windows.OpenProcess(windows.SYNCHRONIZE, false, st.ProcessId)
			}
			switch st.State {
			case svc.Stopped:
				if proc != 0 {
					left := time.Until(deadline)
					if left < 0 {
						left = 0
					}
					if ev, _ := windows.WaitForSingleObject(proc, uint32(left.Milliseconds())); ev != windows.WAIT_OBJECT_0 {
						return fmt.Errorf("the service stopped but its process did not exit within %s", timeout)
					}
				}
				return nil
			case svc.Running, svc.Paused:
				if _, err := s.Control(svc.Stop); err != nil &&
					!errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) &&
					!errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
					return err
				}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("the service did not stop within %s", timeout)
			}
			time.Sleep(250 * time.Millisecond)
		}
	})
}

func serviceConfig(name string) mgr.Config {
	return mgr.Config{
		ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:        mgr.StartAutomatic,
		ErrorControl:     mgr.ErrorNormal,
		ServiceStartName: "LocalSystem",
		DisplayName:      name,
		Description:      serviceDescription,
	}
}

// setRecovery restarts the service 5 s after each of its first three
// failures in a day, including a non-zero exit code it reports itself.
func setRecovery(s *mgr.Service) error {
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 24*60*60); err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}
	return nil
}

func (scm) Create(name, exePath string, args []string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.CreateService(name, exePath, serviceConfig(name), args...)
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return errors.New("the old service is still being removed — close the Services window (services.msc) or restart Windows, then run install again")
	}
	if err != nil {
		return err
	}
	defer s.Close()
	if err := setRecovery(s); err != nil {
		_ = s.Delete()
		return err
	}
	return nil
}

func (scm) UpdateBinary(name, exePath string, args []string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return err
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return err
	}
	want := serviceConfig(name)
	c.BinaryPathName = commandLine(exePath, args)
	c.StartType, c.ErrorControl, c.DelayedAutoStart = want.StartType, want.ErrorControl, false
	c.ServiceStartName, c.DisplayName, c.Description = want.ServiceStartName, want.DisplayName, want.Description
	if err := s.UpdateConfig(c); err != nil {
		return err
	}
	return setRecovery(s)
}

// commandLine quotes exe and args as CreateService does.
func commandLine(exe string, args []string) string {
	s := windows.EscapeArg(exe)
	for _, a := range args {
		s += " " + windows.EscapeArg(a)
	}
	return s
}

func (scm) Start(name string) error {
	return withService(name, windows.SERVICE_START, func(s *mgr.Service) error {
		if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
			return err
		}
		return nil
	})
}

func (scm) Delete(name string) error {
	return withService(name, windows.DELETE, func(s *mgr.Service) error {
		if err := s.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return err
		}
		return nil
	})
}

// sysEnv is the real system around cfg's node.
type sysEnv struct {
	cfg       config.Config
	out, errw io.Writer
}

func (e *sysEnv) IsElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

func (e *sysEnv) CurrentUserSID() string {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	return u.User.Sid.String()
}

// CopyFile writes a temp file next to dst and renames it over dst, so a
// half-written copy never replaces a working rc.exe.
func (e *sysEnv) CopyFile(src, dst string) (err error) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(dir, "rc-*.exe.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = io.Copy(tmp, in); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), dst); err == nil {
		return nil
	}
	// Windows will not replace a running exe but does let it be renamed: move
	// it aside (it is deleted on a later copy), then put the new one in place.
	old := dst + ".old"
	_ = os.Remove(old)
	if rerr := os.Rename(dst, old); rerr != nil {
		return fmt.Errorf("%w (is %s still running? close it and try again)", err, dst)
	}
	if err = os.Rename(tmp.Name(), dst); err != nil {
		_ = os.Rename(old, dst)
		return fmt.Errorf("%w (is %s still running? close it and try again)", err, dst)
	}
	return nil
}

// CreateShortcut writes the .lnk with the WScript.Shell COM object, through a
// hidden PowerShell (no console window).
func (e *sysEnv) CreateShortcut(lnk, target string) error {
	if err := os.MkdirAll(filepath.Dir(lnk), 0o755); err != nil {
		return err
	}
	return runPowerShell(shortcutScript(lnk, target))
}

func (e *sysEnv) RemoveShortcut(lnk string) error {
	if err := os.Remove(lnk); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// shortcutScript is the PowerShell that creates lnk -> target, working in the
// target's folder.
func shortcutScript(lnk, target string) string {
	return "$s = (New-Object -ComObject WScript.Shell).CreateShortcut(" + psQuote(lnk) + "); " +
		"$s.TargetPath = " + psQuote(target) + "; " +
		"$s.WorkingDirectory = " + psQuote(filepath.Dir(target)) + "; " +
		"$s.Description = 'RigControl Viewer'; " +
		"$s.Save()"
}

// psQuote is s as a PowerShell single-quoted string.
func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// powerShellPath is Windows PowerShell's full path under %SystemRoot%
// (C:\Windows when unset), so no powershell.exe found earlier in PATH or in
// the working folder is run in its place.
func powerShellPath(getenv func(string) string) string {
	root := getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, `System32\WindowsPowerShell\v1.0\powershell.exe`)
}

func runPowerShell(script string) error {
	c := exec.Command(powerShellPath(os.Getenv), "-NoProfile", "-NonInteractive", "-Command", script)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("powershell: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// envKey holds the system environment; Path is usually REG_EXPAND_SZ.
const envKey = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`

func (e *sysEnv) AddToSystemPath(dir string) error {
	return editSystemPath(func(p string) string { return AddPathEntry(p, dir) })
}

func (e *sysEnv) RemoveFromSystemPath(dir string) error {
	return editSystemPath(func(p string) string { return RemovePathEntry(p, dir) })
}

func (e *sysEnv) PathHas(dir string) bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, envKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	p, _, err := k.GetStringValue("Path")
	return err == nil && HasPathEntry(p, dir)
}

// editSystemPath rewrites the system Path with edit, keeping its value type
// and its unexpanded %VARIABLES%, and tells running programs (Explorer, so
// new consoles) about the change.
func editSystemPath(edit func(string) string) error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, envKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	old, typ, err := k.GetStringValue("Path")
	if errors.Is(err, registry.ErrNotExist) {
		old, typ = "", registry.EXPAND_SZ
	} else if err != nil {
		return err
	}
	p := edit(old)
	if p == old {
		return nil
	}
	if typ == registry.SZ {
		err = k.SetStringValue("Path", p)
	} else {
		err = k.SetExpandStringValue("Path", p)
	}
	if err != nil {
		return err
	}
	broadcastEnvironmentChange()
	return nil
}

var procSendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

const (
	hwndBroadcast   = 0xffff
	wmSettingChange = 0x001A
	smtoAbortIfHung = 0x0002
)

// broadcastEnvironmentChange sends WM_SETTINGCHANGE "Environment", skipping
// hung windows and waiting at most 5 s per window.
func broadcastEnvironmentChange() {
	env, _ := windows.UTF16PtrFromString("Environment")
	var result uintptr
	procSendMessageTimeout.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(env)),
		smtoAbortIfHung, 5000, uintptr(unsafe.Pointer(&result)))
}

func (e *sysEnv) SecureDataDir(dir string) error { return acl.SecureDataDir(dir) }

func (e *sysEnv) EnsureFirewall(port, discoveryPort int) {
	firewall.Ensure(port, discoveryPort, e.out, e.errw)
}

func (e *sysEnv) RemoveFirewall() error { return firewall.Remove(e.cfg.Port, e.cfg.DiscoveryPort) }

func (e *sysEnv) FirewallOK() bool { return firewall.Present(e.cfg.Port, e.cfg.DiscoveryPort) }

var procWaitNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

// PipeInUse reports whether a pipe with the control pipe's name exists, by
// anyone (WaitNamedPipe neither connects nor checks access).
func (e *sysEnv) PipeInUse() bool {
	p, err := windows.UTF16PtrFromString(e.cfg.Pipe)
	if err != nil {
		return false
	}
	r, _, err := procWaitNamedPipe.Call(uintptr(unsafe.Pointer(p)), 1)
	return r != 0 || errors.Is(err, windows.ERROR_SEM_TIMEOUT) || errors.Is(err, windows.ERROR_PIPE_BUSY)
}

func (e *sysEnv) WaitPipe(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err := e.NodeVersion()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// NodeVersion asks the node on the control pipe (verified as SYSTEM's,
// Administrators' or this user's) for /local/self.
func (e *sysEnv) NodeVersion() (string, error) {
	hc := localapi.Dial(e.cfg)
	defer hc.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local/local/self", nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("control pipe: /local/self: %s", resp.Status)
	}
	var self struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&self); err != nil {
		return "", fmt.Errorf("control pipe: /local/self: %w", err)
	}
	return strings.TrimSpace(self.Version), nil
}

func (e *sysEnv) RemoveAll(dir string) error { return os.RemoveAll(dir) }

// sasKey holds SoftwareSASGeneration: Windows honours SendSAS from a service
// only when it is 1 (services) or 3 (services and applications).
const sasKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`

const sasValue = "SoftwareSASGeneration"

func (e *sysEnv) SASPolicy() (uint32, bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, sasKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue(sasValue)
	if errors.Is(err, registry.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return uint32(v), true, nil
}

func (e *sysEnv) SetSASPolicy(v uint32) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, sasKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetDWordValue(sasValue, v)
}

func (e *sysEnv) DeleteSASPolicy() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, sasKey, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(sasValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// uninstallKey is RigControl's entry in Installed apps (64-bit view: rc.exe
// is a 64-bit program).
const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\RigControl`

func (e *sysEnv) WriteUninstallEntry(u UninstallEntry) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	dword := func(b bool) uint32 {
		if b {
			return 1
		}
		return 0
	}
	for _, v := range []struct{ name, val string }{
		{"DisplayName", u.DisplayName},
		{"DisplayVersion", u.DisplayVersion},
		{"Publisher", u.Publisher},
		{"DisplayIcon", u.DisplayIcon},
		{"InstallLocation", u.InstallLocation},
		{"UninstallString", u.UninstallString},
		{"QuietUninstallString", u.QuietUninstallString},
	} {
		if err := k.SetStringValue(v.name, v.val); err != nil {
			return fmt.Errorf("%s: %w", v.name, err)
		}
	}
	for _, v := range []struct {
		name string
		val  uint32
	}{
		{"NoModify", dword(u.NoModify)},
		{"NoRepair", dword(u.NoRepair)},
		{"EstimatedSize", u.EstimatedSizeKB},
	} {
		if err := k.SetDWordValue(v.name, v.val); err != nil {
			return fmt.Errorf("%s: %w", v.name, err)
		}
	}
	return nil
}

func (e *sysEnv) RemoveUninstallEntry() error {
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, uninstallKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

func (e *sysEnv) SetUninstallDisplayVersion(v string) error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, uninstallKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if old, _, err := k.GetStringValue("DisplayVersion"); err == nil && old == v {
		return nil
	}
	return k.SetStringValue("DisplayVersion", v)
}

func (e *sysEnv) ProgramFilesWarning() string { return acl.ProgramFilesWarning() }

func (e *sysEnv) UninstallEntryExists() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, uninstallKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	k.Close()
	return true
}
