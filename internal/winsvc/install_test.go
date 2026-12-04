package winsvc

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/config"
)

// calls is the ordered record of everything Install/Uninstall asked the
// (fake) system to do.
type calls []string

func (c *calls) add(s string) { *c = append(*c, s) }

type fakeManager struct {
	log      *calls
	exists   bool
	state    string
	startErr error
	created  struct {
		exe  string
		args []string
	}
}

func (m *fakeManager) Exists(name string) bool { return m.exists }
func (m *fakeManager) Stop(name string, timeout time.Duration) error {
	m.log.add("stop " + name + " " + timeout.String())
	m.state = "stopped"
	return nil
}
func (m *fakeManager) Create(name, exe string, args []string) error {
	m.log.add("create " + name)
	m.exists, m.state = true, "stopped"
	m.created.exe, m.created.args = exe, args
	return nil
}
func (m *fakeManager) UpdateBinary(name, exe string, args []string) error {
	m.log.add("update " + name)
	m.created.exe, m.created.args = exe, args
	return nil
}
func (m *fakeManager) Start(name string) error {
	m.log.add("start " + name)
	if m.startErr != nil {
		return m.startErr
	}
	m.state = "running"
	return nil
}
func (m *fakeManager) Delete(name string) error {
	m.log.add("delete " + name)
	m.exists, m.state = false, ""
	return nil
}
func (m *fakeManager) State(name string) (string, error) {
	if !m.exists {
		return "", errors.New("not installed")
	}
	return m.state, nil
}

type fakeEnv struct {
	log        *calls
	elevated   bool
	sid        string
	path       string // the system PATH
	pipeInUse  bool
	pipeErr    error // WaitPipe's result
	aclErr     error
	copyErr    error
	firewallOK bool
	version    string
	// configAtACL is config.json as SecureDataDir found it.
	configAtACL []byte
}

func (e *fakeEnv) IsElevated() bool       { return e.elevated }
func (e *fakeEnv) CurrentUserSID() string { return e.sid }
func (e *fakeEnv) CopyFile(src, dst string) error {
	e.log.add("copy " + src + " -> " + dst)
	return e.copyErr
}
func (e *fakeEnv) AddToSystemPath(dir string) error {
	e.log.add("path add " + dir)
	e.path = AddPathEntry(e.path, dir)
	return nil
}
func (e *fakeEnv) RemoveFromSystemPath(dir string) error {
	e.log.add("path remove " + dir)
	e.path = RemovePathEntry(e.path, dir)
	return nil
}
func (e *fakeEnv) PathHas(dir string) bool { return HasPathEntry(e.path, dir) }
func (e *fakeEnv) SecureDataDir(dir string) error {
	e.log.add("acl " + dir)
	e.configAtACL, _ = os.ReadFile(filepath.Join(dir, "config.json"))
	return e.aclErr
}
func (e *fakeEnv) EnsureFirewall(port, discoveryPort int) {
	e.log.add("firewall")
	e.firewallOK = true
}
func (e *fakeEnv) RemoveFirewall() error {
	e.log.add("firewall remove")
	e.firewallOK = false
	return nil
}
func (e *fakeEnv) FirewallOK() bool { return e.firewallOK }
func (e *fakeEnv) PipeInUse() bool  { return e.pipeInUse }
func (e *fakeEnv) WaitPipe(timeout time.Duration) error {
	e.log.add("wait pipe " + timeout.String())
	return e.pipeErr
}
func (e *fakeEnv) NodeVersion() (string, error) {
	if e.version == "" {
		return "", errors.New("no answer")
	}
	return e.version, nil
}
func (e *fakeEnv) RemoveAll(dir string) error {
	e.log.add("remove all " + dir)
	return os.RemoveAll(dir)
}

const testSID = "S-1-5-21-1-2-3-1001"

// setup points the install dir and the built-in data folder at temp dirs and
// returns a fresh fake system and a config whose DataDir is a temp dir.
func setup(t *testing.T) (*calls, *fakeManager, *fakeEnv, config.Config) {
	t.Helper()
	oldDir, oldData := installDir, builtinDataDir
	t.Cleanup(func() { installDir, builtinDataDir = oldDir, oldData })
	installDir = filepath.Join(t.TempDir(), "RigControl")
	builtinDataDir = func() string { return `C:\ProgramData\RigControl` }

	log := &calls{}
	m := &fakeManager{log: log}
	e := &fakeEnv{log: log, elevated: true, sid: testSID, path: `C:\Windows;C:\Windows\System32`}
	cfg := config.Default()
	cfg.DataDir = filepath.Join(t.TempDir(), "data")
	return log, m, e, cfg
}

func readConfig(t *testing.T, dir string) config.Config {
	t.Helper()
	c, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestInstall_NeedsAdmin(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.elevated = false
	if _, err := Install(m, e, cfg, `C:\Users\me\Downloads\rc.exe`); !errors.Is(err, ErrNeedAdmin) {
		t.Fatalf("err = %v, want ErrNeedAdmin", err)
	}
	if len(*log) != 0 {
		t.Fatalf("calls = %q", *log)
	}
	if _, err := os.Stat(cfg.DataDir); !os.IsNotExist(err) {
		t.Fatalf("data dir touched: %v", err)
	}
	if !strings.Contains(ErrNeedAdmin.Error(), "run this in an admin console") {
		t.Fatalf("message %q", ErrNeedAdmin)
	}
}

func TestInstall_ConsoleNodeRunning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exists bool
	}{{"no service", false}, {"service stopped", true}} {
		t.Run(tc.name, func(t *testing.T) {
			log, m, e, cfg := setup(t)
			m.exists, m.state = tc.exists, "stopped"
			e.pipeInUse = true
			_, err := Install(m, e, cfg, `C:\Users\me\Downloads\rc.exe`)
			if !errors.Is(err, ErrConsoleNodeRunning) {
				t.Fatalf("err = %v, want ErrConsoleNodeRunning", err)
			}
			if !strings.Contains(err.Error(), "close the `rc service run` window first, then run install again") {
				t.Fatalf("message %q", err)
			}
			if len(*log) != 0 {
				t.Fatalf("calls = %q", *log)
			}
			if _, err := os.Stat(cfg.DataDir); !os.IsNotExist(err) {
				t.Fatalf("data dir touched: %v", err)
			}
		})
	}
}

// The running service holds the pipe: that is not a console node.
func TestInstall_RunningServiceHoldingPipeIsFine(t *testing.T) {
	_, m, e, cfg := setup(t)
	m.exists, m.state = true, "running"
	e.pipeInUse = true
	if _, err := Install(m, e, cfg, `C:\Users\me\Downloads\rc.exe`); err != nil {
		t.Fatal(err)
	}
}

func TestInstall_FreshInstallSteps(t *testing.T) {
	log, m, e, cfg := setup(t)
	self := `C:\Users\me\Downloads\rc.exe`
	res, err := Install(m, e, cfg, self)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(installDir, "rc.exe")
	want := calls{
		"copy " + self + " -> " + exe,
		"acl " + cfg.DataDir,
		"firewall",
		"path add " + installDir,
		"create RigControl",
		"start RigControl",
		"wait pipe 30s",
	}
	if !slices.Equal(*log, want) {
		t.Fatalf("calls:\n got %q\nwant %q", *log, want)
	}
	// config.json was written before the folder was locked down.
	if !strings.Contains(string(e.configAtACL), testSID) {
		t.Fatalf("config.json at lockdown = %q", e.configAtACL)
	}
	if m.created.exe != exe {
		t.Fatalf("service exe %q", m.created.exe)
	}
	// A non-default data folder is passed to the service.
	if wantArgs := []string{"service", "run", "--data-dir", cfg.DataDir}; !slices.Equal(m.created.args, wantArgs) {
		t.Fatalf("service args %q, want %q", m.created.args, wantArgs)
	}
	if !HasPathEntry(e.path, installDir) {
		t.Fatalf("PATH = %q", e.path)
	}
	if len(res.Steps) < 6 || len(res.Warnings) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if res.Exe != exe || res.DataDir != cfg.DataDir {
		t.Fatalf("result = %+v", res)
	}
}

func TestInstall_DefaultDataDirNotPassed(t *testing.T) {
	_, m, e, cfg := setup(t)
	builtinDataDir = func() string { return strings.ToUpper(cfg.DataDir) + `\` }
	if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err != nil {
		t.Fatal(err)
	}
	if want := []string{"service", "run"}; !slices.Equal(m.created.args, want) {
		t.Fatalf("service args %q, want %q", m.created.args, want)
	}
}

func TestInstall_Idempotent(t *testing.T) {
	log, m, e, cfg := setup(t)
	self := `C:\Users\me\Downloads\rc.exe`
	if _, err := Install(m, e, cfg, self); err != nil {
		t.Fatal(err)
	}
	pathAfterFirst := e.path
	*log = nil

	// Upgrade: the service exists and runs.
	cfg2, err := config.Load(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Install(m, e, cfg2, self); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(installDir, "rc.exe")
	want := calls{
		"stop RigControl 30s",
		"copy " + self + " -> " + exe,
		"acl " + cfg.DataDir,
		"firewall",
		"path add " + installDir,
		"update RigControl",
		"start RigControl",
		"wait pipe 30s",
	}
	if !slices.Equal(*log, want) {
		t.Fatalf("calls:\n got %q\nwant %q", *log, want)
	}
	if got := readConfig(t, cfg.DataDir).AllowedSIDs; !slices.Equal(got, []string{testSID}) {
		t.Fatalf("allowed_sids = %q", got)
	}
	if e.path != pathAfterFirst || strings.Count(strings.ToLower(e.path), "rigcontrol") != 1 {
		t.Fatalf("PATH = %q", e.path)
	}
}

func TestInstall_RecordsInstallingUserSID(t *testing.T) {
	_, m, e, cfg := setup(t)
	cfg.AllowedSIDs = []string{"S-1-5-21-9-9-9-500"}
	if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err != nil {
		t.Fatal(err)
	}
	want := []string{"S-1-5-21-9-9-9-500", testSID}
	if got := readConfig(t, cfg.DataDir).AllowedSIDs; !slices.Equal(got, want) {
		t.Fatalf("allowed_sids = %q, want %q", got, want)
	}
	// Already listed (any case): not added again.
	cfg.AllowedSIDs = []string{strings.ToLower(testSID)}
	if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err != nil {
		t.Fatal(err)
	}
	if got := readConfig(t, cfg.DataDir).AllowedSIDs; len(got) != 1 {
		t.Fatalf("allowed_sids = %q", got)
	}
}

func TestInstall_KeepsDataDirAndGroup(t *testing.T) {
	_, m, e, cfg := setup(t)
	cfg.Name = "astro-rig"
	cfg.Port = 47900
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	trust := map[string]string{
		"identity.key":                  "PRIVATE KEY",
		"identity.crt":                  "CERT",
		"ca.crt":                        "CA",
		"peers.json":                    `{"rig2":{}}`,
		filepath.Join("jobs", "1.json"): "{}",
	}
	for name, body := range trust {
		p := filepath.Join(cfg.DataDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.exists, m.state = true, "running"
	if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err != nil {
		t.Fatal(err)
	}
	for name, body := range trust {
		got, err := os.ReadFile(filepath.Join(cfg.DataDir, name))
		if err != nil || string(got) != body {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
	c := readConfig(t, cfg.DataDir)
	if c.Name != "astro-rig" || c.Port != 47900 {
		t.Fatalf("config changed: %+v", c)
	}
}

func TestInstall_SameFileNotCopied(t *testing.T) {
	log, m, e, cfg := setup(t)
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(installDir, "rc.exe")
	if err := os.WriteFile(self, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(m, e, cfg, self); err != nil {
		t.Fatal(err)
	}
	for _, c := range *log {
		if strings.HasPrefix(c, "copy ") {
			t.Fatalf("copied onto itself: %q", *log)
		}
	}
}

func TestInstall_SecureDataDirFailureStopsBeforeService(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.aclErr = errors.New(`secure C:\ProgramData\RigControl: refusing a link (reparse point)`)
	_, err := Install(m, e, cfg, `C:\x\rc.exe`)
	if err == nil || !strings.Contains(err.Error(), "refusing a link") || !strings.Contains(err.Error(), "data folder") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range *log {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "start") {
			t.Fatalf("service touched after the lockdown failed: %q", *log)
		}
	}
}

func TestInstall_PipeNeverAnswers(t *testing.T) {
	_, m, e, cfg := setup(t)
	e.pipeErr = errors.New("timeout")
	_, err := Install(m, e, cfg, `C:\x\rc.exe`)
	if err == nil || !strings.Contains(err.Error(), "service.log") {
		t.Fatalf("err = %v", err)
	}
}

func TestInstall_FirewallMissingIsAWarning(t *testing.T) {
	_, m, e, cfg := setup(t)
	fw := &noFirewallEnv{e}
	res, err := Install(m, fw, cfg, `C:\x\rc.exe`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "Firewall") {
		t.Fatalf("warnings = %q", res.Warnings)
	}
}

// noFirewallEnv is a system whose firewall rules cannot be added.
type noFirewallEnv struct{ *fakeEnv }

func (e *noFirewallEnv) EnsureFirewall(int, int) { e.log.add("firewall") }

func TestUninstall_NeedsAdmin(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.elevated = false
	m.exists = true
	if err := Uninstall(m, e, cfg.DataDir, true); !errors.Is(err, ErrNeedAdmin) {
		t.Fatalf("err = %v", err)
	}
	if len(*log) != 0 {
		t.Fatalf("calls = %q", *log)
	}
}

func TestUninstall_KeepsDataUnlessPurge(t *testing.T) {
	for _, purge := range []bool{false, true} {
		log, m, e, cfg := setup(t)
		if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err != nil {
			t.Fatal(err)
		}
		*log = nil
		if err := Uninstall(m, e, cfg.DataDir, purge); err != nil {
			t.Fatal(err)
		}
		want := calls{
			"stop RigControl 30s",
			"delete RigControl",
			"path remove " + installDir,
			"firewall remove",
		}
		if purge {
			want = append(want, "remove all "+cfg.DataDir)
		}
		if !slices.Equal(*log, want) {
			t.Fatalf("purge=%v calls:\n got %q\nwant %q", purge, *log, want)
		}
		_, err := os.Stat(filepath.Join(cfg.DataDir, "config.json"))
		if purge != os.IsNotExist(err) {
			t.Fatalf("purge=%v: config.json stat err %v", purge, err)
		}
		if HasPathEntry(e.path, installDir) {
			t.Fatalf("PATH = %q", e.path)
		}
	}
}

func TestUninstall_NotInstalledStillCleansUp(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.path = AddPathEntry(e.path, installDir)
	if err := Uninstall(m, e, cfg.DataDir, false); err != nil {
		t.Fatal(err)
	}
	want := calls{"path remove " + installDir, "firewall remove"}
	if !slices.Equal(*log, want) {
		t.Fatalf("calls = %q", *log)
	}
}

func TestStatus(t *testing.T) {
	_, m, e, _ := setup(t)
	if s := Status(m, e); s != (ServiceStatus{State: "not_installed"}) {
		t.Fatalf("not installed: %+v", s)
	}
	m.exists, m.state = true, "running"
	e.version, e.firewallOK = "1.2.3", true
	e.path = AddPathEntry(e.path, installDir)
	want := ServiceStatus{Installed: true, State: "running", Version: "1.2.3", PipeOK: true, FirewallOK: true, PathOK: true}
	if s := Status(m, e); s != want {
		t.Fatalf("status = %+v, want %+v", s, want)
	}
}

// TestAdmin_InstallUninstallTestService installs the real service
// RigControlTest from a freshly built rc.exe into a temp install dir, waits for
// its control pipe, and removes it. It never touches the RigControl service,
// Program Files, the system PATH or the firewall. It runs only with
// RC_ADMIN_TESTS=1 in an elevated console.
func TestAdmin_InstallUninstallTestService(t *testing.T) {
	if os.Getenv("RC_ADMIN_TESTS") != "1" {
		t.Skip("set RC_ADMIN_TESTS=1 (elevated) to install a real test service")
	}
	adminInstallTest(t)
}

// A failed upgrade must not leave the PC without a running RigControl.
func TestInstall_FailedUpgradeRestartsOldService(t *testing.T) {
	log, m, e, cfg := setup(t)
	m.exists, m.state = true, "running"
	e.copyErr = errors.New("Access is denied")
	_, err := Install(m, e, cfg, `C:\x\rc.exe`)
	if err == nil || !strings.Contains(err.Error(), "Access is denied") || !strings.Contains(err.Error(), "the previous service was restarted") {
		t.Fatalf("err = %v", err)
	}
	if l := *log; l[len(l)-1] != "start RigControl" || m.state != "running" {
		t.Fatalf("calls %q, state %q", l, m.state)
	}

	// The restart can fail too: both are reported.
	_, m, e, cfg = setup(t)
	m.exists, m.state = true, "running"
	e.copyErr = errors.New("Access is denied")
	m.startErr = errors.New("error 1053")
	_, err = Install(m, e, cfg, `C:\x\rc.exe`)
	if err == nil || !strings.Contains(err.Error(), "could not be restarted: error 1053") {
		t.Fatalf("err = %v", err)
	}
}

func TestInstall_FailedUpgradeOfStoppedServiceStaysStopped(t *testing.T) {
	log, m, e, cfg := setup(t)
	m.exists, m.state = true, "stopped"
	e.aclErr = errors.New("refusing a link")
	if _, err := Install(m, e, cfg, `C:\x\rc.exe`); err == nil || strings.Contains(err.Error(), "restarted") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range *log {
		if strings.HasPrefix(c, "start") {
			t.Fatalf("calls %q", *log)
		}
	}
}

// LocalSystem starts in System32: a relative data folder would be another
// folder for the service.
func TestInstall_RelativeDataDirMadeAbsolute(t *testing.T) {
	log, m, e, cfg := setup(t)
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = "rcdata"
	res, err := Install(m, e, cfg, `C:\x\rc.exe`)
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(wd, "rcdata")
	if want := []string{"service", "run", "--data-dir", abs}; !slices.Equal(m.created.args, want) {
		t.Fatalf("args %q, want %q", m.created.args, want)
	}
	if res.DataDir != abs || !slices.Contains(*log, "acl "+abs) {
		t.Fatalf("result %+v calls %q", res, *log)
	}
	if got := readConfig(t, abs).DataDir; got != abs {
		t.Fatalf("saved data_dir %q", got)
	}
}

// The elevated config.json write must not go through a junction or symlink.
func TestInstall_RefusesLinkedDataDir(t *testing.T) {
	log, m, e, cfg := setup(t)
	m.exists, m.state = true, "running"
	target := t.TempDir()
	dirLink(t, target, cfg.DataDir)
	_, err := Install(m, e, cfg, `C:\x\rc.exe`)
	if err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("err = %v", err)
	}
	if len(*log) != 0 {
		t.Fatalf("calls %q", *log)
	}
	if _, err := os.Stat(filepath.Join(target, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("config.json written through the link: %v", err)
	}
}

func TestUninstall_PurgeRefusesForeignFolder(t *testing.T) {
	log, m, e, _ := setup(t)
	m.exists = true
	dir := t.TempDir()
	keep := filepath.Join(dir, "thesis.docx")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Uninstall(m, e, dir, true)
	if err == nil || !strings.Contains(err.Error(), "does not look like a RigControl data folder") {
		t.Fatalf("err = %v", err)
	}
	if len(*log) != 0 {
		t.Fatalf("calls %q", *log)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal(err)
	}
	// A folder with only the identity key is ours.
	if err := os.WriteFile(filepath.Join(dir, "identity.key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Uninstall(m, e, dir, true); err != nil {
		t.Fatal(err)
	}
}
