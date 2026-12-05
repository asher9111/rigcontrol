package winsvc

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rigcontrol/internal/config"
)

// ServiceName is the SCM name (and display name) of the RigControl service.
const ServiceName = "RigControl"

const (
	stopTimeout = 30 * time.Second // for the old service to stop
	pipeTimeout = 30 * time.Second // for the new service's control pipe
)

// Seams for the RC_ADMIN_TESTS test, which installs RigControlTest into a temp
// dir, and for the unit tests.
var (
	serviceName    = ServiceName
	installDir     = InstallDir
	builtinDataDir = config.BuiltinDataDir
)

var (
	// ErrNeedAdmin: install and uninstall change the system.
	ErrNeedAdmin = errors.New("run this in an admin console")
	// ErrConsoleNodeRunning: a console `rc service run` holds the control
	// pipe; the SCM cannot stop it and the service could not start.
	ErrConsoleNodeRunning = errors.New("RigControl is already running in a console — close the `rc service run` window first, then run install again")
)

// Manager is the Windows service control manager.
type Manager interface {
	Exists(name string) bool
	// Stop stops the service and waits up to timeout for it to stop; a
	// stopped service is not an error.
	Stop(name string, timeout time.Duration) error
	// Create registers the service: LocalSystem, automatic start, restart
	// on failure (5 s, three times), display name and description.
	Create(name, exePath string, args []string) error
	// UpdateBinary points an existing service at exePath args (and reapplies
	// the settings Create makes).
	UpdateBinary(name, exePath string, args []string) error
	Start(name string) error
	Delete(name string) error
	// State is "running", "stopped", "start_pending", "stop_pending", ...
	State(name string) (string, error)
}

// Env is the rest of the system install and uninstall change.
type Env interface {
	IsElevated() bool
	CurrentUserSID() string
	// CopyFile replaces dst with a copy of src, never leaving a half-written
	// dst.
	CopyFile(src, dst string) error
	AddToSystemPath(dir string) error
	RemoveFromSystemPath(dir string) error
	PathHas(dir string) bool
	SecureDataDir(dir string) error
	// EnsureFirewall adds the missing rules (it reports problems itself).
	EnsureFirewall(port, discoveryPort int)
	RemoveFirewall() error
	FirewallOK() bool
	// PipeInUse reports whether something holds the control pipe's name.
	PipeInUse() bool
	// WaitPipe waits until the node answers on the control pipe.
	WaitPipe(timeout time.Duration) error
	// NodeVersion asks the node on the control pipe for its version.
	NodeVersion() (string, error)
	RemoveAll(dir string) error
	// SASPolicy reads the SoftwareSASGeneration policy (whether Windows
	// accepts SendSAS from a service); exists is false when it is not set.
	SASPolicy() (v uint32, exists bool, err error)
	SetSASPolicy(v uint32) error
	DeleteSASPolicy() error
	// CreateShortcut makes (or replaces) the .lnk file lnk pointing at target.
	CreateShortcut(lnk, target string) error
	// RemoveShortcut deletes the .lnk file; a missing one is not an error.
	RemoveShortcut(lnk string) error
	// WriteUninstallEntry creates or replaces RigControl's Installed-apps
	// entry.
	WriteUninstallEntry(u UninstallEntry) error
	// RemoveUninstallEntry deletes it; a missing one is not an error.
	RemoveUninstallEntry() error
	UninstallEntryExists() bool
	// SetUninstallDisplayVersion changes the entry's DisplayVersion.
	SetUninstallDisplayVersion(v string) error
	// ProgramFilesWarning is a warning when Program Files lets someone other
	// than Windows and Administrators change it ("" when it is protected).
	ProgramFilesWarning() string
}

// Result is what Install did, for the CLI to print.
type Result struct {
	Steps    []string `json:"steps"`
	Warnings []string `json:"warnings"`
	Exe      string   `json:"exe"`
	DataDir  string   `json:"data_dir"`

	progress func(step string) // told each step as soon as it is done
}

func (r *Result) step(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	r.Steps = append(r.Steps, s)
	if r.progress != nil {
		r.progress(s)
	}
}

// Install installs (or upgrades) the service from self, the running rc.exe.
// It needs an elevated process. Nothing in the data folder except config.json
// (the installing user's SID) changes: keys and group membership stay.
func Install(m Manager, e Env, cfg config.Config, self string) (Result, error) {
	return InstallFromSetup(m, e, cfg, self, "")
}

// InstallFromSetup is Install started by RigControl Setup (setupExe, "" if
// none): the setup is copied into the install dir as rc-setup.exe. Whenever
// rc-setup.exe is there, RigControl is listed in Windows' Installed apps.
func InstallFromSetup(m Manager, e Env, cfg config.Config, self, setupExe string) (Result, error) {
	return InstallWithProgress(m, e, cfg, self, setupExe, nil)
}

// InstallWithProgress is InstallFromSetup that calls progress (if not nil)
// with each step as soon as it is done, instead of leaving them to be read
// from the Result at the end.
func InstallWithProgress(m Manager, e Env, cfg config.Config, self, setupExe string, progress func(step string)) (Result, error) {
	res := Result{progress: progress, Exe: filepath.Join(installDir, exeName), DataDir: cfg.DataDir, Steps: []string{}, Warnings: []string{}}
	if !e.IsElevated() {
		return res, ErrNeedAdmin
	}
	if w := e.ProgramFilesWarning(); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	// LocalSystem starts in System32: the service needs an absolute folder.
	dir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return res, fmt.Errorf("data folder %s: %w", cfg.DataDir, err)
	}
	cfg.DataDir, res.DataDir = dir, dir
	// The elevated config.json write must not go through a link.
	for _, p := range []string{dir, filepath.Join(dir, "config.json")} {
		if err := refuseLink(p); err != nil {
			return res, err
		}
	}
	name := serviceName
	exists := m.Exists(name)
	running := false
	if exists {
		st, err := m.State(name)
		running = err == nil && st != "stopped"
	}
	if !running && e.PipeInUse() {
		return res, ErrConsoleNodeRunning
	}

	// fail puts a service that was running back up when the upgrade fails
	// after stopping it, so the PC stays reachable. (The service locks the
	// data folder down itself on every start.)
	fail := func(err error) (Result, error) {
		if !running {
			return res, err
		}
		if serr := m.Start(name); serr != nil {
			return res, fmt.Errorf("%w; the previous service could not be restarted: %v", err, serr)
		}
		return res, fmt.Errorf("%w; the previous service was restarted", err)
	}

	if exists {
		if err := m.Stop(name, stopTimeout); err != nil {
			return fail(fmt.Errorf("stop the %s service: %w", name, err))
		}
		res.step("stopped the %s service", name)
	}
	if sameFile(self, res.Exe) {
		res.step("%s is already in place", res.Exe)
	} else {
		if err := e.CopyFile(self, res.Exe); err != nil {
			return fail(fmt.Errorf("copy %s to %s: %w", self, res.Exe, err))
		}
		res.step("copied rc.exe to %s", res.Exe)
	}

	installViewer(e, self, &res)
	installSetup(e, setupExe, &res)
	// Listed as soon as the files are in place, so an install that fails
	// further on can still be uninstalled from Settings.
	registerApp(e, dir, &res)

	// config.json first, so the lockdown below gives it its Users-readable
	// DACL.
	if sid := e.CurrentUserSID(); sid == "" {
		res.Warnings = append(res.Warnings, "could not read your account's SID; only an admin console can use rc on this PC")
	} else if !slices.ContainsFunc(cfg.AllowedSIDs, func(s string) bool { return strings.EqualFold(s, sid) }) {
		cfg.AllowedSIDs = append(slices.Clone(cfg.AllowedSIDs), sid)
	}
	// The SAS policy's previous value is recorded in config.json before the
	// policy changes, so a crash in between can always be undone. It is
	// recorded once: a reinstall must not take our own value for the
	// previous one.
	sasWant, sasToSet, sasWarn := planSASPolicy(e)
	if sasWarn != "" {
		res.Warnings = append(res.Warnings, sasWarn)
	}
	if sasToSet && cfg.SASPolicyPrev == nil {
		prev := sasWant.prev
		cfg.SASPolicyPrev = &prev
	}
	if err := cfg.Save(); err != nil {
		return fail(fmt.Errorf("save the configuration: %w", err))
	}
	res.step("saved %s (your account may use rc from a normal console)", filepath.Join(dir, "config.json"))
	if err := e.SecureDataDir(dir); err != nil {
		return fail(fmt.Errorf("could not lock down the data folder: %w", err))
	}
	res.step("locked the data folder %s to SYSTEM and Administrators", dir)

	if sasToSet {
		if err := e.SetSASPolicy(sasWant.v); err != nil {
			res.Warnings = append(res.Warnings, "could not allow Ctrl+Alt+Del from the service ("+err.Error()+"); rc key <pc> ctrl+alt+del will not work")
		} else {
			res.step("Windows lets the service send Ctrl+Alt+Del (SoftwareSASGeneration = %d)", sasWant.v)
		}
	}

	if cfg.Port != 0 {
		e.EnsureFirewall(cfg.Port, cfg.DiscoveryPort)
		ports := fmt.Sprintf("TCP %d", cfg.Port)
		if cfg.DiscoveryPort != 0 {
			ports += fmt.Sprintf(" and UDP %d", cfg.DiscoveryPort)
		}
		if e.FirewallOK() {
			res.step("Windows Firewall allows %s from the local subnet", ports)
		} else {
			res.Warnings = append(res.Warnings, "the Windows Firewall rules for "+ports+" could not be added; other PCs may not reach this one")
		}
	}
	if err := e.AddToSystemPath(installDir); err != nil {
		return fail(fmt.Errorf("add %s to the system PATH: %w", installDir, err))
	}
	res.step("%s is on the system PATH", installDir)

	args := []string{"service", "run"}
	if !samePathEntry(dir, filepath.Clean(builtinDataDir())) {
		args = append(args, "--data-dir", dir)
	}
	if exists {
		if err := m.UpdateBinary(name, res.Exe, args); err != nil {
			return fail(fmt.Errorf("update the %s service: %w", name, err))
		}
		res.step("updated the %s service", name)
	} else {
		if err := m.Create(name, res.Exe, args); err != nil {
			return res, fmt.Errorf("create the %s service: %w", name, err)
		}
		res.step("created the %s service (starts with Windows, restarts on failure)", name)
	}
	logPath := filepath.Join(dir, "service.log")
	if err := m.Start(name); err != nil {
		return res, fmt.Errorf("start the %s service: %w (see %s)", name, err, logPath)
	}
	if err := e.WaitPipe(pipeTimeout); err != nil {
		return res, fmt.Errorf("the %s service started but did not answer within %s (see %s): %w", name, pipeTimeout, logPath, err)
	}
	res.step("started the %s service", name)
	return res, nil
}

// installViewer copies rc-viewer.exe from next to self into the install dir
// and makes the Start-menu shortcut. Every problem is a warning: the viewer is
// optional, and a running one cannot be replaced.
func installViewer(e Env, self string, res *Result) {
	src := filepath.Join(filepath.Dir(self), viewerExeName)
	dst := filepath.Join(installDir, viewerExeName)
	if fi, err := os.Stat(src); err != nil || !fi.Mode().IsRegular() {
		res.Warnings = append(res.Warnings, "viewer not found next to rc.exe — copy "+viewerExeName+" there and run install again")
		return
	}
	if sameFile(src, dst) {
		res.step("%s is already in place", dst)
	} else if err := e.CopyFile(src, dst); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("could not copy %s to %s (%v); close the RigControl viewer and run install again to update it", viewerExeName, dst, err))
		// An older viewer already installed keeps its shortcut below.
		if fi, serr := os.Stat(dst); serr != nil || !fi.Mode().IsRegular() {
			return
		}
	} else {
		res.step("copied %s to %s", viewerExeName, dst)
	}
	if err := e.CreateShortcut(shortcutLnk, dst); err != nil {
		res.Warnings = append(res.Warnings, "could not create the Start-menu shortcut "+shortcutLnk+": "+err.Error())
		return
	}
	res.step("added the Start menu shortcut \"RigControl Viewer\"")
}

// sasPlan is a planned policy change: the value to set and the value to
// restore (-1: delete).
type sasPlan struct {
	v    uint32
	prev int
}

// planSASPolicy decides how install must change the SoftwareSASGeneration
// policy so that a service may call SendSAS: missing or 0 becomes 1, 2
// becomes 3, 1 and 3 stay. A policy that cannot be read is a warning.
func planSASPolicy(e Env) (c sasPlan, change bool, warn string) {
	v, exists, err := e.SASPolicy()
	if err != nil {
		return c, false, "could not read the Ctrl+Alt+Del policy (" + err.Error() + "); rc key <pc> ctrl+alt+del may not work"
	}
	switch {
	case !exists:
		return sasPlan{1, -1}, true, ""
	case v == 0:
		return sasPlan{1, 0}, true, ""
	case v == 2:
		return sasPlan{3, 2}, true, ""
	}
	return c, false, ""
}

// refuseLink fails if path is a symlink, a junction or another reparse
// point. A missing path is fine.
func refuseLink(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		return fmt.Errorf("%s is a link (junction or symlink); RigControl only uses a real folder for its data", path)
	}
	return nil
}

// looksLikeDataDir reports whether dir holds RigControl's config.json or
// identity key, so --purge never deletes some other folder.
func looksLikeDataDir(dir string) bool {
	for _, f := range []string{"config.json", "identity.key"} {
		if fi, err := os.Lstat(filepath.Join(dir, f)); err == nil && fi.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// sameFile reports whether a and b are the same existing file.
func sameFile(a, b string) bool {
	sa, err := os.Stat(a)
	if err != nil {
		return false
	}
	sb, err := os.Stat(b)
	return err == nil && os.SameFile(sa, sb)
}

// Uninstall stops and removes the service, takes the install dir off the
// system PATH, deletes RigControl's firewall rules and puts the Ctrl+Alt+Del
// policy back as install found it. The data folder (keys, group membership)
// is kept unless purge. A policy that cannot be restored is a warning in the
// result, not a failure.
func Uninstall(m Manager, e Env, dataDir string, purge bool) (Result, error) {
	res := Result{DataDir: dataDir, Steps: []string{}, Warnings: []string{}}
	if !e.IsElevated() {
		return res, ErrNeedAdmin
	}
	if purge {
		// Checked before anything changes.
		if dataDir == "" {
			return res, errors.New("no data folder to delete")
		}
		if err := refuseLink(dataDir); err != nil {
			return res, err
		}
		if !looksLikeDataDir(dataDir) {
			return res, fmt.Errorf("%s does not look like a RigControl data folder (no config.json or identity.key); not deleting it", dataDir)
		}
	}
	name := serviceName
	if m.Exists(name) {
		if err := m.Stop(name, stopTimeout); err != nil {
			return res, fmt.Errorf("stop the %s service: %w", name, err)
		}
		if err := m.Delete(name); err != nil {
			return res, fmt.Errorf("delete the %s service: %w", name, err)
		}
	}
	if err := e.RemoveFromSystemPath(installDir); err != nil {
		return res, fmt.Errorf("remove %s from the system PATH: %w", installDir, err)
	}
	if err := e.RemoveFirewall(); err != nil {
		return res, err
	}
	if err := e.RemoveShortcut(shortcutLnk); err != nil {
		res.Warnings = append(res.Warnings, "could not remove the Start-menu shortcut "+shortcutLnk+": "+err.Error())
	}
	if err := e.RemoveUninstallEntry(); err != nil {
		res.Warnings = append(res.Warnings, "could not remove RigControl from Windows Installed apps: "+err.Error())
	}
	restoreSASPolicy(e, dataDir, purge, &res)
	if purge {
		if err := e.RemoveAll(dataDir); err != nil {
			return res, fmt.Errorf("delete the data folder %s: %w", dataDir, err)
		}
	}
	return res, nil
}

// restoreSASPolicy puts the SoftwareSASGeneration policy back as install
// found it, then clears the record (unless the data folder is about to be
// deleted). Failures are warnings; the record stays so a later uninstall can
// retry.
func restoreSASPolicy(e Env, dataDir string, purge bool, res *Result) {
	cfg, err := config.Load(dataDir)
	if err != nil {
		res.Warnings = append(res.Warnings, "could not read config.json to restore the Ctrl+Alt+Del policy: "+err.Error())
		return
	}
	if cfg.SASPolicyPrev == nil {
		return
	}
	if prev := *cfg.SASPolicyPrev; prev < 0 {
		err = e.DeleteSASPolicy()
	} else {
		err = e.SetSASPolicy(uint32(prev))
	}
	if err != nil {
		res.Warnings = append(res.Warnings, "could not restore the Windows Ctrl+Alt+Del policy (SoftwareSASGeneration): "+err.Error())
		return
	}
	if !purge {
		cfg.SASPolicyPrev = nil
		if err := cfg.Save(); err != nil {
			res.Warnings = append(res.Warnings, "restored the Ctrl+Alt+Del policy but could not update config.json: "+err.Error())
			return
		}
	}
	res.step("restored the Windows Ctrl+Alt+Del policy")
}

// ServiceStatus is what `rc service status` reports.
type ServiceStatus struct {
	Installed  bool   `json:"installed"`
	State      string `json:"state"` // "not_installed", "running", "stopped", ...
	Version    string `json:"version"`
	PipeOK     bool   `json:"pipe_ok"`
	FirewallOK bool   `json:"firewall_ok"`
	PathOK     bool   `json:"path_ok"`
	// SASOK: Windows accepts Ctrl+Alt+Del from the service.
	SASOK bool `json:"sas_ok"`
	// ViewerOK: rc-viewer.exe is installed and has its Start-menu shortcut.
	ViewerOK bool `json:"viewer_ok"`
	// AppsEntryOK: RigControl is in Windows' Installed apps and its
	// uninstaller rc-setup.exe is in place.
	AppsEntryOK bool `json:"apps_entry_ok"`
	// ProgramFilesOK: only Windows and Administrators may change Program
	// Files (where rc.exe lives); otherwise ProgramFilesWarning says why.
	ProgramFilesOK      bool   `json:"program_files_ok"`
	ProgramFilesWarning string `json:"program_files_warning,omitempty"`
}

// Status reports the service and what install set up. It needs no admin
// rights.
func Status(m Manager, e Env) ServiceStatus {
	s := ServiceStatus{State: "not_installed"}
	if m.Exists(serviceName) {
		s.Installed = true
		st, err := m.State(serviceName)
		if err != nil {
			st = "unknown"
		}
		s.State = st
	}
	if v, err := e.NodeVersion(); err == nil {
		s.PipeOK, s.Version = true, v
	}
	s.FirewallOK = e.FirewallOK()
	s.PathOK = e.PathHas(installDir)
	if v, exists, err := e.SASPolicy(); err == nil && exists && (v == 1 || v == 3) {
		s.SASOK = true
	}
	s.ViewerOK = isRegular(filepath.Join(installDir, viewerExeName)) && isRegular(shortcutLnk)
	s.AppsEntryOK = e.UninstallEntryExists() && isRegular(filepath.Join(installDir, setupExeName))
	s.ProgramFilesWarning = e.ProgramFilesWarning()
	s.ProgramFilesOK = s.ProgramFilesWarning == ""
	return s
}

func isRegular(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}
