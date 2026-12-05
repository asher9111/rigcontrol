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

const usage = `Usage:
  RigControl-Setup.exe [--quiet] [--data-dir DIR]
      installs RigControl, or updates it (keys and group membership are kept)
  rc-setup.exe --uninstall [--quiet] [--data-dir DIR]
      removes RigControl (keeps this PC's keys and group membership)
--quiet: do not wait for Enter at the end. Other flags go to rc service install/uninstall.
`

// System is everything the setup does to the PC; tests replace it.
type System struct {
	Version    string // printed in the header
	Payload    fs.FS  // holds rc.exe and rc-viewer.exe
	Self       string // this program
	InstallDir string
	DataDir    string // the built-in data folder, for the uninstall message
	MkdirTemp  func(pattern string) (string, error)
	// Run runs exe on this console, waits and returns its exit code; err is
	// set only when it could not be run.
	Run func(exe string, args []string) (code int, err error)
	// Start starts exe on this console and does not wait for it.
	Start     func(exe string, args []string) error
	CopyFile  func(src, dst string) error
	Remove    func(path string) error // a file or an empty folder
	RemoveAll func(dir string) error
	Sleep     func(time.Duration)
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
}

type options struct {
	quiet, uninstall, help bool
	fromTemp               string   // --uninstall-from-temp: the install dir
	pass                   []string // for rc service install/uninstall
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

// install extracts rc.exe and rc-viewer.exe to a temp folder and runs
// `rc service install` from there, passing this program so the install keeps
// it as the uninstaller.
func install(o options, s *System) int {
	header(s, "Installing RigControl (an update keeps this PC's keys and group membership).")
	dir, err := s.MkdirTemp("rigcontrol-setup-*")
	if err != nil {
		errorf(s, "could not make a temporary folder: %v", err)
		return 1
	}
	defer s.RemoveAll(dir)
	if err := extract(s.Payload, dir); err != nil {
		errorf(s, "%v", err)
		return 1
	}
	args := append([]string{"service", "install"}, o.pass...)
	args = append(args, "--setup-exe", s.Self)
	code, err := s.Run(filepath.Join(dir, rcExe), args)
	if err != nil {
		errorf(s, "could not run rc.exe: %v", err)
		return 1
	}
	if code != 0 {
		fmt.Fprintf(s.Stdout, "\nSetup did not finish (see the messages above).\n")
		return code
	}
	fmt.Fprintf(s.Stdout, "\nTo update RigControl later, run a newer setup; to remove it, use Windows Settings > Apps > Installed apps.\n")
	return 0
}

// extract writes the embedded rc.exe and rc-viewer.exe into dir.
func extract(payload fs.FS, dir string) error {
	for _, name := range []string{rcExe, viewerExe} {
		b, err := fs.ReadFile(payload, name)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && len(b) == 0) {
			return ErrNoPayload
		}
		if err != nil {
			return fmt.Errorf("read %s from the setup: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o755); err != nil {
			return fmt.Errorf("extract %s: %w", name, err)
		}
	}
	return nil
}

// relaunchForUninstall copies this program to a temp folder and starts the
// copy with --uninstall-from-temp, so nothing runs from the program folder
// while it is deleted. The copy is left for Windows' temp cleanup.
func relaunchForUninstall(o options, s *System) int {
	dir, err := s.MkdirTemp("rigcontrol-uninstall-*")
	if err == nil {
		cp := filepath.Join(dir, setupExe)
		if err = s.CopyFile(s.Self, cp); err == nil {
			args := append([]string{"--uninstall-from-temp", s.InstallDir}, o.pass...)
			if o.quiet {
				args = append(args, "--quiet")
			}
			err = s.Start(cp, args)
		}
	}
	if err != nil {
		header(s, "Removing RigControl.")
		errorf(s, "could not start the uninstall: %v", err)
		return 1
	}
	return 0
}

// uninstallFromTemp runs `rc service uninstall` from the program folder dir,
// then deletes RigControl's files and the folder. The data folder is kept
// unless --purge was passed on.
func uninstallFromTemp(o options, s *System) int {
	dir := o.fromTemp
	header(s, "Removing RigControl.")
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

// isProgramFile reports whether name is one of the files RigControl's
// install and updates leave in the program folder.
func isProgramFile(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case rcExe, viewerExe, setupExe, "rc.old.exe", "rc.failed.exe", "rc.new.exe", "rc.new.exe.part", "update.lock":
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
		for _, p := range pending {
			fmt.Fprintf(s.Stderr, "warning: could not delete %s: %v\n", p, errs[p])
		}
		fmt.Fprintf(s.Stderr, "warning: close RigControl Viewer, then delete %s\n", dir)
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
