package winsvc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"rigcontrol/internal/peerapi"
)

// UninstallEntry is RigControl's entry in Windows' "Apps & Features /
// Installed apps" list (HKLM\...\CurrentVersion\Uninstall\RigControl).
type UninstallEntry struct {
	DisplayName          string
	DisplayVersion       string
	Publisher            string
	DisplayIcon          string // "<exe>,0"
	InstallLocation      string
	UninstallString      string
	QuietUninstallString string
	NoModify, NoRepair   bool
	EstimatedSizeKB      uint32
}

// installSetup copies RigControl Setup (setupExe, the program that started
// this install) into the install dir as rc-setup.exe, so Installed apps can
// uninstall with it. Every problem is a warning.
func installSetup(e Env, setupExe string, res *Result) {
	if setupExe == "" {
		return
	}
	dst := filepath.Join(installDir, setupExeName)
	if !isRegular(setupExe) {
		res.Warnings = append(res.Warnings, fmt.Sprintf("the setup program %s was not found; %s was not updated", setupExe, setupExeName))
		return
	}
	if sameFile(setupExe, dst) {
		res.step("%s is already in place", dst)
		return
	}
	if err := e.CopyFile(setupExe, dst); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("could not copy the setup program to %s (%v); run the setup again", dst, err))
		return
	}
	res.step("copied %s to %s", setupExeName, dst)
}

// registerApp writes the Installed-apps entry when rc-setup.exe (which does
// the uninstall) is in the install dir. Failure is a warning.
func registerApp(e Env, dataDir string, res *Result) {
	if !isRegular(filepath.Join(installDir, setupExeName)) {
		return
	}
	if err := e.WriteUninstallEntry(uninstallEntry(dataDir)); err != nil {
		res.Warnings = append(res.Warnings, "could not add RigControl to Windows Installed apps: "+err.Error())
		return
	}
	res.step("added RigControl to Windows Installed apps (Settings > Apps uninstalls it)")
}

// uninstallEntry is the entry for the files now in the install dir. A data
// folder other than the built-in one is passed to the uninstall.
func uninstallEntry(dataDir string) UninstallEntry {
	icon := filepath.Join(installDir, viewerExeName)
	if !isRegular(icon) {
		icon = filepath.Join(installDir, exeName)
	}
	cmd := quoteArg(filepath.Join(installDir, setupExeName)) + " --uninstall"
	if !samePathEntry(dataDir, filepath.Clean(builtinDataDir())) {
		cmd += " --data-dir " + quoteArg(dataDir)
	}
	var size int64
	for _, n := range []string{exeName, viewerExeName, setupExeName} {
		if fi, err := os.Stat(filepath.Join(installDir, n)); err == nil && fi.Mode().IsRegular() {
			size += fi.Size()
		}
	}
	return UninstallEntry{
		DisplayName:          "RigControl",
		DisplayVersion:       peerapi.Version,
		Publisher:            "RigControl",
		DisplayIcon:          icon + ",0",
		InstallLocation:      installDir,
		UninstallString:      cmd,
		QuietUninstallString: cmd + " --quiet",
		NoModify:             true,
		NoRepair:             true,
		EstimatedSizeKB:      uint32((size + 1023) / 1024),
	}
}

// RefreshAppsEntryVersion sets the Installed-apps entry's DisplayVersion to
// this program's version, if the entry exists: `rc update` replaces rc.exe
// without the setup, and the service calls this when it starts.
func RefreshAppsEntryVersion(e Env) error {
	if !e.UninstallEntryExists() {
		return nil
	}
	return e.SetUninstallDisplayVersion(peerapi.Version)
}

// quoteArg quotes a path for a Windows command line. A trailing backslash is
// doubled so it does not escape the closing quote.
func quoteArg(s string) string {
	if strings.HasSuffix(s, `\`) {
		s += `\`
	}
	return `"` + s + `"`
}
