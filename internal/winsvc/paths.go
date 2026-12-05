package winsvc

import (
	"os"
	"path/filepath"
	"strings"
)

// InstallDir is where `rc service install` puts rc.exe; it is added to the
// system PATH.
const InstallDir = `C:\Program Files\RigControl`

// exeName is the installed program's file name.
const exeName = "rc.exe"

// viewerExeName is the viewer's file name, next to rc.exe in the install dir.
const viewerExeName = "rc-viewer.exe"

// setupExeName is RigControl Setup's file name in the install dir; Windows'
// Installed apps runs it to uninstall.
const setupExeName = "rc-setup.exe"

// shortcutLnk is the all-users Start-menu shortcut to the viewer (a seam for
// tests).
var shortcutLnk = filepath.Join(programData(), `Microsoft\Windows\Start Menu\Programs`, "RigControl Viewer.lnk")

func programData() string {
	if d := os.Getenv("ProgramData"); d != "" {
		return d
	}
	return `C:\ProgramData`
}

// samePathEntry compares two PATH entries the way Windows resolves them:
// case-insensitive, a trailing backslash or surrounding blanks don't matter.
func samePathEntry(a, b string) bool {
	norm := func(s string) string { return strings.TrimRight(strings.TrimSpace(s), `\`) }
	return strings.EqualFold(norm(a), norm(b))
}

// pathEntries splits a semicolon-separated PATH into its non-empty entries.
// Entries (including unexpanded %VARS%) are kept exactly as written.
func pathEntries(path string) []string {
	var out []string
	for _, e := range strings.Split(path, ";") {
		if strings.TrimSpace(e) != "" {
			out = append(out, e)
		}
	}
	return out
}

// HasPathEntry reports whether dir is one of path's entries.
func HasPathEntry(path, dir string) bool {
	for _, e := range pathEntries(path) {
		if samePathEntry(e, dir) {
			return true
		}
	}
	return false
}

// AddPathEntry returns path with dir appended unless it is already there
// (compared case-insensitively, ignoring a trailing backslash). Empty entries
// are dropped.
func AddPathEntry(path, dir string) string {
	entries := pathEntries(path)
	if !HasPathEntry(path, dir) {
		entries = append(entries, dir)
	}
	return strings.Join(entries, ";")
}

// RemovePathEntry returns path without any entry equal to dir (compared as in
// AddPathEntry). Empty entries are dropped.
func RemovePathEntry(path, dir string) string {
	var keep []string
	for _, e := range pathEntries(path) {
		if !samePathEntry(e, dir) {
			keep = append(keep, e)
		}
	}
	return strings.Join(keep, ";")
}
