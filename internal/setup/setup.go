// Package setup is RigControl Setup (cmd/rcsetup): one program, with rc.exe
// and rc-viewer.exe inside, that installs or updates RigControl by running
// `rc service install`. The install keeps a copy as rc-setup.exe in the
// program folder; Windows' Installed apps runs it with --uninstall.
//
//	RigControl-Setup-x.y.z.exe [--quiet] [rc flags, e.g. --data-dir DIR]
//	rc-setup.exe --uninstall [--quiet] [rc flags]
//
// It lives outside cmd/rcsetup because that package links the
// requireAdministrator manifest: its test binary could not run unelevated.
package setup

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// InstallDir is where `rc service install` puts RigControl (winsvc.InstallDir;
// not imported, so the setup does not link the whole node).
const InstallDir = `C:\Program Files\RigControl`

const (
	rcExe     = "rc.exe"
	viewerExe = "rc-viewer.exe"
	setupExe  = "rc-setup.exe"
)

// removeTries and removeWait: how long the uninstall keeps trying to delete a
// program file, e.g. rc-setup.exe while the process that started this copy
// is still exiting.
const (
	removeTries = 20
	removeWait  = 250 * time.Millisecond
)

// ErrNoPayload: rc.exe or rc-viewer.exe is not embedded.
var ErrNoPayload = errors.New("this setup was built without its payload — run build.ps1")

// ErrWorkFolderChanged: a work folder the setup made is not the folder it
// holds open (replaced, or reached through a link).
var ErrWorkFolderChanged = errors.New("RigControl Setup's work folder was changed by another program — stopped")

// ErrAlreadyRunning: another RigControl Setup holds the setup lock.
var ErrAlreadyRunning = errors.New("RigControl Setup is already running")

// Temp folder name prefixes (under System.TempRoot).
const (
	installTempPrefix   = "rigcontrol-setup-"
	uninstallTempPrefix = "rigcontrol-uninstall-"
)

const usage = `Usage:
  RigControl-Setup.exe [--quiet] [--force] [--data-dir DIR]
      installs RigControl, or updates it (keys and group membership are kept)
  rc-setup.exe --uninstall [--quiet] [--data-dir DIR]
      removes RigControl (keeps this PC's keys and group membership)
--quiet: do not wait for Enter at the end. --force: install even an older
version than the installed one. Other flags go to rc service install/uninstall.
`

// System is everything the setup does to the PC; tests replace it.
type System struct {
	Version    string // printed in the header
	Payload    fs.FS  // holds rc.exe and rc-viewer.exe
	Self       string // this program
	InstallDir string
	DataDir    string // the built-in data folder, for the uninstall message
	// TempRoot is the admin-only folder the setup makes its temp folders in
	// (<Program Files>\RigControl.tmp); PrepareTempRoot creates or checks it.
	TempRoot string
	// PrepareTempRoot makes sure root exists and, if it can, that only
	// SYSTEM and Administrators can change it; what it could not fix comes
	// back as warnings.
	PrepareTempRoot func(root string) (warnings []string, err error)
	// Hold opens path (a folder if dir) so that nobody can rename, delete
	// or (a file) change it until release; it can still be read and run.
	Hold func(path string, dir bool) (release func(), err error)
	// ProgramFilesWarning is a warning when Program Files is not protected.
	ProgramFilesWarning func() string
	// MkdirTemp makes a new folder in root, readable and writable by
	// SYSTEM and Administrators only.
	MkdirTemp func(root, pattern string) (string, error)
	// Run runs exe on this console, waits and returns its exit code; err is
	// set only when it could not be run.
	Run func(exe string, args []string) (code int, err error)
	// Start starts exe on this console and does not wait for it.
	Start func(exe string, args []string) error
	// Console makes this console safe to click in (a click in a console with
	// QuickEdit on freezes the program until a key is pressed) and returns
	// what puts it back; nil = nothing to do.
	Console func() (restore func())
	// OpenViewer starts exe (rc-viewer.exe) with args for the user who is
	// logged in at this PC, not elevated like this setup, and does not wait.
	OpenViewer func(exe string, args []string) error
	CopyFile   func(src, dst string) error
	Remove     func(path string) error // a file or an empty folder
	RemoveAll  func(dir string) error
	Sleep      func(time.Duration)
	// DeleteAtReboot has Windows delete path (a file or an empty folder)
	// at the next restart.
	DeleteAtReboot func(path string) error
	// Lock takes the machine-wide setup lock (ErrAlreadyRunning if another
	// setup holds it); release gives it back.
	Lock func() (release func(), err error)
	// InstalledVersion is RigControl's version in Windows' Installed apps
	// ("" if it is not listed).
	InstalledVersion func() string
	Stdin            io.Reader
	Stdout           io.Writer
	Stderr           io.Writer
}

type options struct {
	quiet, uninstall, help, force bool
	fromTemp                      string   // --uninstall-from-temp: the install dir
	pass                          []string // for rc service install/uninstall
}

func parseArgs(args []string) (options, error) {
	var o options
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--quiet":
			o.quiet = true
		case a == "--uninstall":
			o.uninstall = true
		case a == "--force":
			o.force = true
		case a == "--help" || a == "-h" || a == "/?":
			o.help = true
		case a == "--uninstall-from-temp":
			if i+1 >= len(args) || args[i+1] == "" {
				return o, errors.New("--uninstall-from-temp needs the program folder")
			}
			i++
			o.fromTemp = args[i]
		case strings.HasPrefix(a, "--uninstall-from-temp="):
			o.fromTemp = strings.TrimPrefix(a, "--uninstall-from-temp=")
			if o.fromTemp == "" {
				return o, errors.New("--uninstall-from-temp needs the program folder")
			}
		default:
			o.pass = append(o.pass, a)
		}
	}
	return o, nil
}

// Run is the setup; it returns the exit code.
func Run(args []string, s *System) int {
	o, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(s.Stderr, "error:", err)
		fmt.Fprint(s.Stderr, usage)
		return 2
	}
	var code int
	// The console is left alone only where the program carries on in the
	// same console after this one exits (uninstall relaunches a copy).
	if s.Console != nil && !o.help && (o.fromTemp != "" || !o.uninstall) {
		defer s.Console()()
	}
	switch {
	case o.help:
		fmt.Fprint(s.Stdout, usage)
		return 0
	case o.fromTemp != "":
		code = uninstallFromTemp(o, s)
	case o.uninstall:
		if code = relaunchForUninstall(o, s); code == 0 {
			return 0 // the copy carries on in this console
		}
	default:
		code = install(o, s)
	}
	if !o.quiet {
		fmt.Fprint(s.Stdout, "\nPress Enter to close.")
		_, _ = bufio.NewReader(s.Stdin).ReadString('\n')
	}
	return code
}

func header(s *System, what string) {
	fmt.Fprintf(s.Stdout, "RigControl Setup %s\n\n%s\n\n", s.Version, what)
}

func errorf(s *System, format string, a ...any) {
	fmt.Fprintf(s.Stderr, "error: "+format+"\n", a...)
}

// install copies this program and extracts rc.exe and rc-viewer.exe into a
// protected temp folder, and runs `rc service install` from there, passing
// the copy so the install keeps it as the uninstaller.
func install(o options, s *System) int {
	header(s, "Installing RigControl (an update keeps this PC's keys and group membership).")
	// (rc service install reports an unprotected Program Files itself.)
	if !readyTempRoot(s) {
		return 1
	}
	dir, err := s.MkdirTemp(s.TempRoot, installTempPrefix+"*")
	if err != nil {
		errorf(s, "could not make a temporary folder: %v", err)
		return 1
	}
	defer removeTemp(s, dir)
	h := &holds{s: s}
	defer h.release() // before removeTemp
	if err := h.hold(dir, true); err != nil {
		errorf(s, "%v", err)
		return 1
	}
	// First, before anything else can swap the file this program was
	// started from: the copy is what install keeps as rc-setup.exe.
	setupCopy := filepath.Join(dir, setupExe)
	if err := s.CopyFile(s.Self, setupCopy); err != nil {
		errorf(s, "could not copy the setup to %s: %v", dir, err)
		return 1
	}
	if err := h.hold(setupCopy, false); err != nil {
		errorf(s, "%v", err)
		return 1
	}
	release, err := s.Lock()
	if err != nil {
		errorf(s, "%v", err)
		return 1
	}
	defer release()
	if installed := s.InstalledVersion(); !o.force && olderVersion(s.Version, installed) {
		errorf(s, "RigControl %s is installed, and this setup has the older version %s. Run a newer setup, or add --force to install %s anyway.",
			installed, s.Version, s.Version)
		return 1
	}
	if err := extract(s.Payload, dir, h.hold); err != nil {
		errorf(s, "%v", err)
		return 1
	}
	args := append([]string{"service", "install"}, o.pass...)
	args = append(args, "--setup-exe", setupCopy)
	code, err := s.Run(filepath.Join(dir, rcExe), args)
	h.release()
	if err != nil {
		errorf(s, "could not run rc.exe: %v", err)
		return 1
	}
	if code != 0 {
		fmt.Fprintf(s.Stdout, "\nSetup did not finish (see the messages above).\n")
		return code
	}
	if !o.quiet {
		openViewer(o, s)
	}
	fmt.Fprintf(s.Stdout, "\nTo update RigControl later, run a newer setup; to remove it, use Windows Settings > Apps > Installed apps.\n")
	return 0
}

// readyTempRoot runs s.PrepareTempRoot, printing its warnings; false
// (after printing the error) if the setup cannot go on.
func readyTempRoot(s *System) bool {
	warnings, err := s.PrepareTempRoot(s.TempRoot)
	for _, w := range warnings {
		fmt.Fprintf(s.Stderr, "warning: %s\n", w)
	}
	if err != nil {
		errorf(s, "%v", err)
		return false
	}
	return true
}

// holds are the open handles that keep the setup's folder and exes in
// place until the program in it has started (see System.Hold).
type holds struct {
	s   *System
	rel []func()
}

// release closes the handles (newest first); it may be called again.
func (h *holds) release() {
	for i := len(h.rel) - 1; i >= 0; i-- {
		h.rel[i]()
	}
	h.rel = nil
}

func (h *holds) hold(path string, dir bool) error {
	r, err := h.s.Hold(path, dir)
	if errors.Is(err, ErrWorkFolderChanged) {
		return ErrWorkFolderChanged
	}
	if err != nil {
		return fmt.Errorf("could not lock %s against changes: %w", path, err)
	}
	h.rel = append(h.rel, r)
	return nil
}

// removeTemp deletes the temp folder dir; what cannot be deleted now (an
// antivirus may still be reading a file) is deleted at the next restart.
func removeTemp(s *System, dir string) {
	if err := s.RemoveAll(dir); err == nil {
		return
	}
	fmt.Fprintf(s.Stderr, "warning: could not delete the temporary folder %s now; Windows deletes it at the next restart\n", dir)
	deleteAtReboot(s, dir)
}

// deleteAtReboot has Windows delete dir's files, then dir, at the next
// restart. dir is one of the setup's temp folders (it holds no subfolders).
func deleteAtReboot(s *System, dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = s.DeleteAtReboot(filepath.Join(dir, e.Name()))
	}
	if err := s.DeleteAtReboot(dir); err != nil {
		fmt.Fprintf(s.Stderr, "warning: could not have %s deleted at the next restart: %v\n", dir, err)
	}
}

// olderVersion reports whether version a is older than b. Versions are
// x.y.z with an optional -suffix (lower than the same x.y.z without one);
// anything else, such as "dev" or "", is never older nor newer.
func olderVersion(a, b string) bool {
	na, pa, oka := parseVersion(a)
	nb, pb, okb := parseVersion(b)
	if !oka || !okb {
		return false
	}
	for i := range na {
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	return pa != "" && pb == ""
}

func parseVersion(v string) (n [3]int, pre string, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "+")
	v, pre, _ = strings.Cut(v, "-")
	parts := strings.Split(v, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return n, "", false
	}
	for i, p := range parts {
		if p == "" {
			return n, "", false
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return n, "", false
			}
			n[i] = n[i]*10 + int(c-'0')
		}
	}
	return n, pre, true
}

// extract writes the embedded rc.exe and rc-viewer.exe into dir, calling
// hold on each right after it is written.
func extract(payload fs.FS, dir string, hold func(path string, dir bool) error) error {
	for _, name := range []string{rcExe, viewerExe} {
		b, err := fs.ReadFile(payload, name)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && len(b) == 0) {
			return ErrNoPayload
		}
		if err != nil {
			return fmt.Errorf("read %s from the setup: %w", name, err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o755); err != nil {
			return fmt.Errorf("extract %s: %w", name, err)
		}
		if err := hold(p, false); err != nil {
			return err
		}
	}
	return nil
}

// relaunchForUninstall copies this program to a temp folder and starts the
// copy with --uninstall-from-temp, so nothing runs from the program folder
// while it is deleted. The copy has itself deleted at the next restart.
func relaunchForUninstall(o options, s *System) int {
	fail := func(err error) int {
		header(s, "Removing RigControl.")
		errorf(s, "could not start the uninstall: %v", err)
		return 1
	}
	if !readyTempRoot(s) {
		return 1
	}
	dir, err := s.MkdirTemp(s.TempRoot, uninstallTempPrefix+"*")
	if err != nil {
		return fail(err)
	}
	h := &holds{s: s}
	cp := filepath.Join(dir, setupExe)
	if err = h.hold(dir, true); err == nil {
		if err = s.CopyFile(s.Self, cp); err == nil {
			if err = h.hold(cp, false); err == nil {
				args := append([]string{"--uninstall-from-temp", s.InstallDir}, o.pass...)
				if o.quiet {
					args = append(args, "--quiet")
				}
				err = s.Start(cp, args)
			}
		}
	}
	h.release() // the copy has started (or failed)
	if err != nil {
		code := fail(err)
		removeTemp(s, dir)
		return code
	}
	return 0
}

// uninstallFromTemp runs `rc service uninstall` from the program folder dir,
// then deletes RigControl's files and the folder. The data folder is kept
// unless --purge was passed on.
func uninstallFromTemp(o options, s *System) int {
	dir := o.fromTemp
	header(s, "Removing RigControl.")
	// This copy goes at the next restart, whatever happens below.
	defer cleanUpSelf(s)
	if w := s.ProgramFilesWarning(); w != "" {
		fmt.Fprintf(s.Stderr, "warning: %s\n", w)
	}
	// Only ever the program folder, and not through a link.
	if !strings.EqualFold(filepath.Clean(dir), filepath.Clean(s.InstallDir)) {
		errorf(s, "%s is not RigControl's program folder %s; nothing was removed", dir, s.InstallDir)
		return 1
	}
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		errorf(s, "%s is a link (junction or symlink); nothing was removed", dir)
		return 1
	}
	release, err := s.Lock()
	if err != nil {
		errorf(s, "%v", err)
		return 1
	}
	defer release()
	rc := filepath.Join(dir, rcExe)
	if fi, err := os.Stat(rc); err != nil || !fi.Mode().IsRegular() {
		errorf(s, "%s is missing, so RigControl cannot be removed cleanly. Run RigControl Setup (or %s) to repair it, then uninstall again.",
			rc, filepath.Join(dir, setupExe))
		return 1
	}
	code, err := s.Run(rc, append([]string{"service", "uninstall", "--from-setup"}, o.pass...))
	if err != nil {
		errorf(s, "could not run %s: %v", rc, err)
		return 1
	}
	if code != 0 {
		fmt.Fprintf(s.Stdout, "\nUninstall did not finish (see the messages above); RigControl's files were left in %s.\n", dir)
		return code
	}
	removeProgramFolder(dir, s)
	if !hasFlag(o.pass, "--purge") {
		fmt.Fprintf(s.Stdout, "\nYour group membership and keys in %s were kept.\n", dataDirArg(o.pass, s.DataDir))
	}
	fmt.Fprintln(s.Stdout, "RigControl was removed.")
	return 0
}

// cleanUpSelf has this program and its folder, then TempRoot if that is
// empty by then, deleted at the next restart when it is the temp copy
// --uninstall made (it cannot delete itself while running, and other cleanup
// cannot open the admin-only folders).
func cleanUpSelf(s *System) {
	dir := filepath.Dir(s.Self)
	if !strings.EqualFold(filepath.Dir(dir), filepath.Clean(s.TempRoot)) ||
		!strings.HasPrefix(strings.ToLower(filepath.Base(dir)), uninstallTempPrefix) {
		return
	}
	deleteAtReboot(s, dir)
	// Windows skips a folder that is not empty at the restart.
	_ = s.DeleteAtReboot(s.TempRoot)
}

// isProgramFile reports whether name is one of the files RigControl's
// install and updates leave in the program folder.
func isProgramFile(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case rcExe, viewerExe, setupExe, "rc.old.exe", "rc.failed.exe", "rc.new.exe", "rc.new.exe.part", "update.lock",
		"rc-viewer.new.exe", "rc-viewer.new.exe.part":
		return true
	}
	if strings.HasSuffix(n, ".old") {
		return true
	}
	for _, pat := range []string{"rc.trash.*.exe", "rc-*.exe.tmp"} {
		if ok, _ := filepath.Match(pat, n); ok {
			return true
		}
	}
	return false
}

// removeProgramFolder deletes RigControl's files from dir, then dir itself.
// Nothing here fails the uninstall: what cannot be deleted is a warning.
func removeProgramFolder(dir string, s *System) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(s.Stderr, "warning: could not list %s (%v); delete it yourself\n", dir, err)
		}
		return
	}
	var pending []string
	for _, e := range entries {
		if e.Type().IsRegular() && isProgramFile(e.Name()) {
			pending = append(pending, filepath.Join(dir, e.Name()))
		}
	}
	errs := map[string]error{}
	for try := 1; ; try++ {
		var left []string
		for _, p := range pending {
			if err := s.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				left = append(left, p)
				errs[p] = err
			}
		}
		pending = left
		if len(pending) == 0 || try == removeTries {
			break
		}
		s.Sleep(removeWait)
	}
	if len(pending) > 0 {
		var names []string
		viewer := false
		for _, p := range pending {
			fmt.Fprintf(s.Stderr, "warning: could not delete %s: %v\n", p, errs[p])
			names = append(names, filepath.Base(p))
			viewer = viewer || strings.EqualFold(filepath.Base(p), viewerExe)
		}
		verb, action := "is", "close the program using it"
		if len(names) > 1 {
			verb, action = "are", "close the programs using them"
		}
		if viewer {
			action = "close RigControl Viewer"
			if len(names) > 1 {
				action += " and any other program using them"
			}
		}
		fmt.Fprintf(s.Stderr, "warning: %s %s still in use: %s, then delete %s\n", strings.Join(names, ", "), verb, action, dir)
		return
	}
	if err := s.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(s.Stderr, "warning: removed RigControl's files but not the folder %s (%v)\n", dir, err)
		return
	}
	fmt.Fprintf(s.Stdout, "  removed %s\n", dir)
}

// hasFlag reports whether args hold the flag name (also as name=value).
func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}

// dataDirArg is the --data-dir passed on in args, or def.
func dataDirArg(args []string, def string) string {
	for i, a := range args {
		if a == "--data-dir" && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, "--data-dir="); ok {
			return v
		}
	}
	return def
}

// CopyFile copies src to dst.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// viewerArgs are the flags of o.pass that tell the viewer which node to talk
// to: the setup's --data-dir and --pipe, so a custom install is reached.
func viewerArgs(pass []string) []string {
	var out []string
	for i := 0; i < len(pass); i++ {
		a := pass[i]
		for _, f := range []string{"--data-dir", "--pipe"} {
			switch {
			case a == f && i+1 < len(pass):
				out = append(out, f, pass[i+1])
				i++
			case strings.HasPrefix(a, f+"="):
				out = append(out, f, strings.TrimPrefix(a, f+"="))
			}
		}
	}
	return out
}

// openViewer opens RigControl Viewer for the logged-in user, so the owner
// can add this PC to a group with clicks. A failure only costs a hint.
func openViewer(o options, s *System) {
	hint := func() {
		fmt.Fprintln(s.Stdout, "\nOpen RigControl Viewer from the Start menu to add this PC to your group.")
	}
	if s.OpenViewer == nil {
		hint()
		return
	}
	if err := s.OpenViewer(filepath.Join(s.InstallDir, viewerExe), viewerArgs(o.pass)); err != nil {
		fmt.Fprintf(s.Stderr, "warning: could not open RigControl Viewer: %v\n", err)
		hint()
		return
	}
	fmt.Fprintln(s.Stdout, "\nRigControl Viewer is open.")
}
