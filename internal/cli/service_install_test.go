package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rigcontrol/internal/cli"
	"rigcontrol/internal/config"
	"rigcontrol/internal/winsvc"
)

// fakeSCM and fakeSystem stand in for the service manager and the system:
// these tests never install a service or touch PATH, registry or firewall.
type fakeSCM struct {
	exists, running bool
	calls           []string
}

func (m *fakeSCM) Exists(string) bool { return m.exists }
func (m *fakeSCM) Stop(string, time.Duration) error {
	m.calls = append(m.calls, "stop")
	m.running = false
	return nil
}
func (m *fakeSCM) Create(string, string, []string) error {
	m.calls = append(m.calls, "create")
	m.exists = true
	return nil
}
func (m *fakeSCM) UpdateBinary(string, string, []string) error {
	m.calls = append(m.calls, "update")
	return nil
}
func (m *fakeSCM) Start(string) error {
	m.calls = append(m.calls, "start")
	m.running = true
	return nil
}
func (m *fakeSCM) Delete(string) error {
	m.calls = append(m.calls, "delete")
	m.exists = false
	return nil
}
func (m *fakeSCM) State(string) (string, error) {
	if !m.exists {
		return "", errors.New("not installed")
	}
	if m.running {
		return "running", nil
	}
	return "stopped", nil
}

type fakeSystem struct {
	elevated, pipeInUse, firewallOK, pathOK bool
	version                                 string
	calls                                   []string
	waitErr                                 error
	firewallMsg                             string    // what EnsureFirewall reports on errw
	errw                                    io.Writer // as given to the system
	sasExists                               bool
	sasValue                                uint32
	copies                                  []string // "src -> dst"
	appsEntry                               *winsvc.UninstallEntry
	pfWarning                               string
	onFirewall                              func() // called when the firewall step runs
}

func (e *fakeSystem) IsElevated() bool       { return e.elevated }
func (e *fakeSystem) CurrentUserSID() string { return "S-1-5-21-1-2-3-1001" }
func (e *fakeSystem) CopyFile(src, dst string) error {
	e.calls = append(e.calls, "copy")
	e.copies = append(e.copies, src+" -> "+dst)
	return nil
}
func (e *fakeSystem) WriteUninstallEntry(u winsvc.UninstallEntry) error {
	e.calls = append(e.calls, "apps entry")
	e.appsEntry = &u
	return nil
}
func (e *fakeSystem) RemoveUninstallEntry() error {
	e.calls = append(e.calls, "apps entry remove")
	e.appsEntry = nil
	return nil
}
func (e *fakeSystem) UninstallEntryExists() bool { return e.appsEntry != nil }
func (e *fakeSystem) SetUninstallDisplayVersion(v string) error {
	e.appsEntry.DisplayVersion = v
	return nil
}
func (e *fakeSystem) AddToSystemPath(string) error {
	e.calls = append(e.calls, "path add")
	e.pathOK = true
	return nil
}
func (e *fakeSystem) RemoveFromSystemPath(string) error {
	e.calls = append(e.calls, "path remove")
	e.pathOK = false
	return nil
}
func (e *fakeSystem) PathHas(string) bool        { return e.pathOK }
func (e *fakeSystem) SecureDataDir(string) error { e.calls = append(e.calls, "acl"); return nil }
func (e *fakeSystem) EnsureFirewall(int, int) {
	if e.onFirewall != nil {
		e.onFirewall()
	}
	if e.firewallMsg != "" {
		io.WriteString(e.errw, e.firewallMsg+"\n")
		return
	}
	e.firewallOK = true
}
func (e *fakeSystem) RemoveFirewall() error        { e.calls = append(e.calls, "firewall remove"); return nil }
func (e *fakeSystem) FirewallOK() bool             { return e.firewallOK }
func (e *fakeSystem) PipeInUse() bool              { return e.pipeInUse }
func (e *fakeSystem) WaitPipe(time.Duration) error { return e.waitErr }
func (e *fakeSystem) NodeVersion() (string, error) {
	if e.version == "" {
		return "", errors.New("no answer")
	}
	return e.version, nil
}
func (e *fakeSystem) RemoveAll(string) error           { e.calls = append(e.calls, "remove all"); return nil }
func (e *fakeSystem) SASPolicy() (uint32, bool, error) { return e.sasValue, e.sasExists, nil }
func (e *fakeSystem) SetSASPolicy(v uint32) error {
	e.sasValue, e.sasExists = v, true
	return nil
}
func (e *fakeSystem) CreateShortcut(string, string) error {
	e.calls = append(e.calls, "shortcut")
	return nil
}
func (e *fakeSystem) RemoveShortcut(string) error {
	e.calls = append(e.calls, "shortcut remove")
	return nil
}
func (e *fakeSystem) DeleteSASPolicy() error { e.sasValue, e.sasExists = 0, false; return nil }

func fakeServiceSystem(t *testing.T, m *fakeSCM, e *fakeSystem) {
	t.Cleanup(cli.FakeServiceSystem(func(_ config.Config, _, errw io.Writer) (winsvc.Manager, winsvc.Env, error) {
		e.errw = errw
		return m, e, nil
	}))
}

func TestServiceInstall_NotElevated(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	code := cli.Execute([]string{"--json", "--data-dir", t.TempDir(), "service", "install"}, &out, &errb)
	if code != cli.ExitError {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var doc struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(errb.Bytes(), &doc); err != nil || doc.Error.Code != "need_admin" ||
		!strings.Contains(doc.Error.Message, "run this in an admin console") {
		t.Fatalf("stderr %q", errb.String())
	}
	if out.Len() != 0 || len(m.calls)+len(e.calls) != 0 {
		t.Fatalf("out %q calls %q %q", out.String(), m.calls, e.calls)
	}
}

func TestServiceInstall_ConsoleNodeRunning(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true, pipeInUse: true}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	code := cli.Execute([]string{"--data-dir", t.TempDir(), "service", "install"}, &out, &errb)
	if code != cli.ExitError || !strings.Contains(errb.String(), "close the `rc service run` window first") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if len(m.calls)+len(e.calls) != 0 {
		t.Fatalf("calls %q %q", m.calls, e.calls)
	}
}

func TestServiceInstall_PrintsStepsAndWhatsNext(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--data-dir", dir, "service", "install"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{
		`copied rc.exe to C:\Program Files\RigControl\rc.exe`,
		"locked the data folder " + dir,
		"created the RigControl service",
		"started the RigControl service",
		"rc group create",
		"rc group pair",
		"rc group join",
	} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("output lacks %q:\n%s", s, out.String())
		}
	}
	// The installing user may now use rc from a normal console.
	cfg, err := config.Load(dir)
	if err != nil || len(cfg.AllowedSIDs) != 1 || cfg.AllowedSIDs[0] != "S-1-5-21-1-2-3-1001" {
		t.Fatalf("config %+v, %v", cfg, err)
	}
}

func TestServiceInstall_JSON(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--json", "--data-dir", dir, "service", "install"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var doc struct {
		Installed bool     `json:"installed"`
		Exe       string   `json:"exe"`
		DataDir   string   `json:"data_dir"`
		Steps     []string `json:"steps"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stdout %q: %v", out.String(), err)
	}
	if !doc.Installed || doc.DataDir != dir || len(doc.Steps) == 0 || filepath.Base(doc.Exe) != "rc.exe" {
		t.Fatalf("doc %+v", doc)
	}
}

func TestServiceUninstall_PurgeNeedsYes(t *testing.T) {
	m, e := &fakeSCM{exists: true, running: true}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	code := cli.Execute([]string{"--data-dir", t.TempDir(), "service", "uninstall", "--purge"}, &out, &errb)
	if code != cli.ExitUsage || !strings.Contains(errb.String(), "--yes") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if len(m.calls)+len(e.calls) != 0 {
		t.Fatalf("calls %q %q", m.calls, e.calls)
	}
}

func TestServiceUninstall_KeepsDataFolder(t *testing.T) {
	m, e := &fakeSCM{exists: true, running: true}, &fakeSystem{elevated: true, pathOK: true}
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--data-dir", dir, "service", "uninstall"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if strings.Join(m.calls, ",") != "stop,delete" || strings.Join(e.calls, ",") != "path remove,firewall remove,shortcut remove,apps entry remove" {
		t.Fatalf("calls %q %q", m.calls, e.calls)
	}
	if !strings.Contains(out.String(), "kept the data folder "+dir) {
		t.Fatalf("out %q", out.String())
	}

	if !strings.Contains(out.String(), "rc.exe and rc-viewer.exe") || !strings.Contains(out.String(), "removed the Start-menu shortcut") {
		t.Fatalf("no note about the viewer: %q", out.String())
	}
	if !strings.Contains(out.String(), `rmdir /s /q "C:\Program Files\RigControl"`) {
		t.Fatalf("no note about the program folder: %q", out.String())
	}
	// Not listed in Installed apps: nothing to say about it.
	if strings.Contains(out.String(), "Installed apps") {
		t.Fatalf("note about Installed apps without an entry: %q", out.String())
	}

	// --purge --yes deletes it (it is a RigControl data folder).
	if err := (config.Config{DataDir: dir}).Save(); err != nil {
		t.Fatal(err)
	}
	m.exists, e.calls = true, nil
	out.Reset()
	if code := cli.Execute([]string{"--data-dir", dir, "service", "uninstall", "--purge", "--yes"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(strings.Join(e.calls, ","), "remove all") || !strings.Contains(out.String(), "deleted the data folder") {
		t.Fatalf("calls %q out %q", e.calls, out.String())
	}
}

func TestServiceUninstall_NotElevated(t *testing.T) {
	m, e := &fakeSCM{exists: true}, &fakeSystem{}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	code := cli.Execute([]string{"--data-dir", t.TempDir(), "service", "uninstall"}, &out, &errb)
	if code != cli.ExitError || !strings.Contains(errb.String(), "run this in an admin console") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}

func TestServiceStatus(t *testing.T) {
	m := &fakeSCM{exists: true, running: true}
	e := &fakeSystem{version: "0.9.1", firewallOK: true, pathOK: true, sasExists: true, sasValue: 1} // not elevated: status still works
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--json", "--data-dir", dir, "service", "status"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var st map[string]any
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		t.Fatalf("stdout %q: %v", out.String(), err)
	}
	want := map[string]any{"installed": true, "state": "running", "version": "0.9.1", "pipe_ok": true, "firewall_ok": true, "path_ok": true, "sas_ok": true, "apps_entry_ok": false}
	for k, v := range want {
		if st[k] != v {
			t.Fatalf("status %v, want %v", st, want)
		}
	}

	m.exists, e.version, e.firewallOK, e.pathOK = false, "", false, false
	out.Reset()
	if code := cli.Execute([]string{"--data-dir", dir, "service", "status"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, s := range []string{"not installed", "rc service install", "installed apps:"} {
		if !strings.Contains(out.String(), s) {
			t.Fatalf("output lacks %q:\n%s", s, out.String())
		}
	}
}

func TestServiceInstall_JSONFailureListsStepsDone(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true, waitErr: errors.New("no answer")}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	code := cli.Execute([]string{"--json", "--data-dir", t.TempDir(), "service", "install"}, &out, &errb)
	if code != cli.ExitError || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
	var doc struct {
		Error struct{ Code, Message string }
		Steps []string
	}
	if err := json.Unmarshal(errb.Bytes(), &doc); err != nil {
		t.Fatalf("stderr %q: %v", errb.String(), err)
	}
	if doc.Error.Code != "error" || !strings.Contains(doc.Error.Message, "did not answer") || len(doc.Steps) < 4 {
		t.Fatalf("doc %+v", doc)
	}
}

// Under --json, the firewall's own messages become warnings, not plain text.
func TestServiceInstall_JSONFirewallMessagesAreWarnings(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true, firewallMsg: "firewall: cannot add rule RigControl TCP 47800: netsh exited 1: boom"}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--json", "--data-dir", t.TempDir(), "service", "install"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	for _, line := range strings.Split(strings.TrimSpace(errb.String()), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("stderr line is not JSON: %q", line)
		}
	}
	var doc struct{ Warnings []string }
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(doc.Warnings, "|"), "boom") {
		t.Fatalf("warnings %q", doc.Warnings)
	}
}

func TestServiceInstall_RelativeDataDir(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--json", "--data-dir", "rcdata", "service", "install"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	var doc struct {
		DataDir string `json:"data_dir"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.DataDir != filepath.Join(wd, "rcdata") {
		t.Fatalf("data_dir %q, %v", doc.DataDir, err)
	}
}

// RigControl Setup passes itself with the hidden --setup-exe: install copies it
// into the program folder as rc-setup.exe.
func TestServiceInstall_SetupExe(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	setupExe := filepath.Join(t.TempDir(), "RigControl-Setup-1.0.0.exe")
	if err := os.WriteFile(setupExe, []byte("setup"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--data-dir", t.TempDir(), "service", "install", "--setup-exe", setupExe}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	want := setupExe + ` -> C:\Program Files\RigControl\rc-setup.exe`
	if !strings.Contains(strings.Join(e.copies, "|"), want) {
		t.Fatalf("copies %q, want %q", e.copies, want)
	}

	// Hidden: not in the help.
	out.Reset()
	cli.Execute([]string{"service", "install", "--help"}, &out, &errb)
	if strings.Contains(out.String(), "setup-exe") {
		t.Fatalf("--setup-exe shown in help:\n%s", out.String())
	}
}

// Started by RigControl Setup (hidden --from-setup), uninstall leaves the
// program folder to the setup instead of printing the rmdir hint.
func TestServiceUninstall_FromSetup(t *testing.T) {
	m, e := &fakeSCM{exists: true, running: true}, &fakeSystem{elevated: true, pathOK: true}
	e.appsEntry = &winsvc.UninstallEntry{DisplayName: "RigControl"}
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--data-dir", dir, "service", "uninstall", "--from-setup"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if strings.Contains(out.String(), "rmdir") || strings.Contains(out.String(), "left the program folder") {
		t.Fatalf("rmdir hint under --from-setup: %q", out.String())
	}
	if !strings.Contains(out.String(), "kept the data folder "+dir) || !strings.Contains(out.String(), "removed RigControl from Windows Installed apps") {
		t.Fatalf("out %q", out.String())
	}
	out.Reset()
	cli.Execute([]string{"service", "uninstall", "--help"}, &out, &errb)
	if strings.Contains(out.String(), "from-setup") {
		t.Fatalf("--from-setup shown in help:\n%s", out.String())
	}
}

func (e *fakeSystem) ProgramFilesWarning() string { return e.pfWarning }

// `rc service status` shows whether Program Files is protected.
func TestServiceStatus_ProgramFiles(t *testing.T) {
	m := &fakeSCM{exists: true, running: true}
	e := &fakeSystem{pfWarning: `C:\Program Files on this PC is owned by PC\me, not by Windows (TrustedInstaller).`}
	fakeServiceSystem(t, m, e)
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := cli.Execute([]string{"--data-dir", dir, "service", "status"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(out.String(), "program files: warning: "+e.pfWarning) {
		t.Fatalf("output:\n%s", out.String())
	}
	out.Reset()
	if code := cli.Execute([]string{"--json", "--data-dir", dir, "service", "status"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var st map[string]any
	if err := json.Unmarshal(out.Bytes(), &st); err != nil || st["program_files_ok"] != false || st["program_files_warning"] != e.pfWarning {
		t.Fatalf("status %v, %v", st, err)
	}
	e.pfWarning = ""
	out.Reset()
	if code := cli.Execute([]string{"--data-dir", dir, "service", "status"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "program files: ok") {
		t.Fatalf("output:\n%s", out.String())
	}
}

// Steps are printed as they happen, not all at the end.
func TestServiceInstall_PrintsStepsAsTheyHappen(t *testing.T) {
	m, e := &fakeSCM{}, &fakeSystem{elevated: true}
	fakeServiceSystem(t, m, e)
	var out, errb bytes.Buffer
	var midway string
	e.onFirewall = func() { midway = out.String() }
	if code := cli.Execute([]string{"--data-dir", t.TempDir(), "service", "install"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if !strings.Contains(midway, "copied rc.exe") || strings.Contains(midway, "started the RigControl service") {
		t.Fatalf("output while the firewall step ran:\n%s", midway)
	}
	if strings.Count(out.String(), "copied rc.exe") != 1 {
		t.Fatalf("each step must be printed once:\n%s", out.String())
	}
}
