package winsvc

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"rigcontrol/internal/peerapi"
)

// stageSetup writes a fake RigControl-Setup.exe of n bytes and returns its
// path.
func stageSetup(t *testing.T, n int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "RigControl-Setup-1.2.3.exe")
	if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// stageSized makes a folder holding rc.exe and rc-viewer.exe of the given
// sizes and returns the path of rc.exe.
func stageSized(t *testing.T, rc, viewer int) string {
	t.Helper()
	dir := t.TempDir()
	self := filepath.Join(dir, exeName)
	if err := os.WriteFile(self, make([]byte, rc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, viewerExeName), make([]byte, viewer), 0o644); err != nil {
		t.Fatal(err)
	}
	return self
}

func hasStep(res Result, sub string) bool {
	return slices.ContainsFunc(res.Steps, func(s string) bool { return strings.Contains(s, sub) })
}

func hasWarning(res Result, sub string) bool {
	return slices.ContainsFunc(res.Warnings, func(s string) bool { return strings.Contains(s, sub) })
}

func TestInstallFromSetup_CopiesSetupAndWritesAppsEntry(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	self := stageSized(t, 3000, 2000)
	setupExe := stageSetup(t, 1500)
	res, err := InstallFromSetup(m, e, cfg, self, setupExe)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(installDir, "rc-setup.exe")
	if !slices.Contains(*log, "copy "+setupExe+" -> "+dst) {
		t.Fatalf("setup not copied: %q", *log)
	}
	if !isRegular(dst) {
		t.Fatalf("%s missing", dst)
	}
	// The entry is written once the files are in place, before the service
	// is touched (a failed start still leaves an uninstallable app).
	iEntry, iCreate := slices.Index(*log, "apps entry"), slices.Index(*log, "create RigControl")
	if iEntry < 0 || iEntry > iCreate {
		t.Fatalf("calls %q", *log)
	}
	setupPath := filepath.Join(installDir, "rc-setup.exe")
	uninstall := `"` + setupPath + `" --uninstall --data-dir "` + cfg.DataDir + `"`
	want := UninstallEntry{
		DisplayName:          "RigControl",
		DisplayVersion:       peerapi.Version,
		Publisher:            "RigControl",
		DisplayIcon:          filepath.Join(installDir, "rc-viewer.exe") + ",0",
		InstallLocation:      installDir,
		UninstallString:      uninstall,
		QuietUninstallString: uninstall + " --quiet",
		NoModify:             true,
		NoRepair:             true,
		EstimatedSizeKB:      7, // 3000+2000+1500 bytes, rounded up
	}
	if e.entry == nil || *e.entry != want {
		t.Fatalf("entry\n got %+v\nwant %+v", e.entry, want)
	}
	if !hasStep(res, "copied rc-setup.exe to "+dst) || !hasStep(res, "Installed apps") {
		t.Fatalf("steps %q", res.Steps)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings %q", res.Warnings)
	}
}

// With the built-in data folder the uninstall command needs no --data-dir.
func TestInstallFromSetup_DefaultDataDirNotInUninstallString(t *testing.T) {
	_, m, e, cfg := setup(t)
	e.realCopy = true
	builtinDataDir = func() string { return cfg.DataDir }
	if _, err := InstallFromSetup(m, e, cfg, stageSized(t, 10, 10), stageSetup(t, 10)); err != nil {
		t.Fatal(err)
	}
	want := `"` + filepath.Join(installDir, "rc-setup.exe") + `" --uninstall`
	if e.entry == nil || e.entry.UninstallString != want || e.entry.QuietUninstallString != want+" --quiet" {
		t.Fatalf("entry %+v", e.entry)
	}
}

// Without the viewer the icon is rc.exe's.
func TestInstallFromSetup_IconFallsBackToRC(t *testing.T) {
	_, m, e, cfg := setup(t)
	e.realCopy = true
	if _, err := InstallFromSetup(m, e, cfg, stageSelf(t, false), stageSetup(t, 10)); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(installDir, "rc.exe") + ",0"; e.entry == nil || e.entry.DisplayIcon != want {
		t.Fatalf("entry %+v, want icon %q", e.entry, want)
	}
}

// `rc service install` run directly: no rc-setup.exe, no Installed-apps entry.
func TestInstall_WithoutSetupNoAppsEntry(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	if _, err := Install(m, e, cfg, stageSelf(t, true)); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(*log, "apps entry") || e.entry != nil {
		t.Fatalf("calls %q", *log)
	}
}

// A setup installed earlier stays the uninstaller: a direct reinstall keeps
// its entry up to date.
func TestInstall_SetupAlreadyInstalledKeepsAppsEntry(t *testing.T) {
	_, m, e, cfg := setup(t)
	e.realCopy = true
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "rc-setup.exe"), []byte("setup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(m, e, cfg, stageSelf(t, true)); err != nil {
		t.Fatal(err)
	}
	if e.entry == nil || e.entry.DisplayName != "RigControl" {
		t.Fatalf("entry %+v", e.entry)
	}
}

func TestInstallFromSetup_AppsEntryFailureIsAWarning(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	e.entryErr = errors.New("access denied")
	res, err := InstallFromSetup(m, e, cfg, stageSelf(t, true), stageSetup(t, 10))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(res, "Installed apps") || !hasWarning(res, "access denied") {
		t.Fatalf("warnings %q", res.Warnings)
	}
	if !slices.Contains(*log, "start RigControl") {
		t.Fatalf("service not started: %q", *log)
	}
}

func TestInstallFromSetup_SetupCopyFailureIsAWarning(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	e.setupCopyErr = errors.New("disk full")
	res, err := InstallFromSetup(m, e, cfg, stageSelf(t, true), stageSetup(t, 10))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(res, "rc-setup.exe") || !hasWarning(res, "disk full") {
		t.Fatalf("warnings %q", res.Warnings)
	}
	// No setup in the install dir: no entry that could not uninstall.
	if slices.Contains(*log, "apps entry") {
		t.Fatalf("calls %q", *log)
	}
	if !slices.Contains(*log, "start RigControl") {
		t.Fatalf("service not started: %q", *log)
	}
}

func TestInstallFromSetup_MissingSetupIsAWarning(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	res, err := InstallFromSetup(m, e, cfg, stageSelf(t, true), filepath.Join(t.TempDir(), "gone.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(res, "gone.exe") || slices.Contains(*log, "apps entry") {
		t.Fatalf("warnings %q calls %q", res.Warnings, *log)
	}
}

// Running the installed rc-setup.exe again: it is already in place.
func TestInstallFromSetup_SetupAlreadyInPlace(t *testing.T) {
	log, m, e, cfg := setup(t)
	e.realCopy = true
	dst := filepath.Join(installDir, "rc-setup.exe")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("setup"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := InstallFromSetup(m, e, cfg, stageSelf(t, true), dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range *log {
		if strings.HasPrefix(c, "copy ") && strings.HasSuffix(c, "rc-setup.exe") {
			t.Fatalf("copied onto itself: %q", *log)
		}
	}
	if !hasStep(res, dst+" is already in place") || e.entry == nil {
		t.Fatalf("steps %q entry %+v", res.Steps, e.entry)
	}
}

func TestUninstall_RemovesAppsEntry(t *testing.T) {
	_, m, e, cfg := setup(t)
	e.realCopy = true
	if _, err := InstallFromSetup(m, e, cfg, stageSelf(t, true), stageSetup(t, 10)); err != nil {
		t.Fatal(err)
	}
	if e.entry == nil {
		t.Fatal("no entry after install")
	}
	res, err := Uninstall(m, e, cfg.DataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if e.entry != nil || len(res.Warnings) != 0 {
		t.Fatalf("entry %+v warnings %q", e.entry, res.Warnings)
	}
}

func TestUninstall_AppsEntryFailureIsAWarning(t *testing.T) {
	log, m, e, cfg := setup(t)
	m.exists = true
	e.removeEntryErr = errors.New("access denied")
	res, err := Uninstall(m, e, cfg.DataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(res, "Installed apps") || !hasWarning(res, "access denied") {
		t.Fatalf("warnings %q", res.Warnings)
	}
	if !slices.Contains(*log, "delete RigControl") {
		t.Fatalf("calls %q", *log)
	}
}

func TestStatus_AppsEntryOK(t *testing.T) {
	_, m, e, _ := setup(t)
	if Status(m, e).AppsEntryOK {
		t.Fatal("apps_entry_ok with nothing installed")
	}
	e.entry = &UninstallEntry{DisplayName: "RigControl"}
	if Status(m, e).AppsEntryOK {
		t.Fatal("apps_entry_ok without rc-setup.exe")
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "rc-setup.exe"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !Status(m, e).AppsEntryOK {
		t.Fatal("apps_entry_ok = false with entry and rc-setup.exe")
	}
	e.entry = nil
	if Status(m, e).AppsEntryOK {
		t.Fatal("apps_entry_ok without the entry")
	}
}

func TestQuoteArg(t *testing.T) {
	for in, want := range map[string]string{
		`D:\rc data`: `"D:\rc data"`,
		`D:\`:        `"D:\\"`,
	} {
		if got := quoteArg(in); got != want {
			t.Errorf("quoteArg(%q) = %s, want %s", in, got, want)
		}
	}
}

// `rc update` replaces rc.exe without the setup: the service brings the
// entry's version up to date when it starts.
func TestRefreshAppsEntryVersion(t *testing.T) {
	log, _, e, _ := setup(t)
	if err := RefreshAppsEntryVersion(e); err != nil || len(*log) != 0 {
		t.Fatalf("no entry: err %v calls %q", err, *log)
	}
	e.entry = &UninstallEntry{DisplayName: "RigControl", DisplayVersion: "0.0.1"}
	if err := RefreshAppsEntryVersion(e); err != nil || e.entry.DisplayVersion != peerapi.Version {
		t.Fatalf("err %v entry %+v", err, e.entry)
	}
	e.entryErr = errors.New("access denied")
	if err := RefreshAppsEntryVersion(e); err == nil {
		t.Fatal("failure not reported")
	}
}
