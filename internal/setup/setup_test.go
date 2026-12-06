package setup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"rigcontrol/internal/winsvc"
)

// fake records what the setup asked the system to do. Nothing here runs a
// program, elevates or touches Program Files: the install dir is a temp dir.
type fake struct {
	runs        [][]string // exe, then args
	starts      [][]string
	code        int   // exit code of every run
	runErr      error // error of every run
	onRun       func(exe string, args []string)
	temps       []string       // dirs MkdirTemp made
	roots       []string       // the root each was made in
	reboot      []string       // DeleteAtReboot paths, in order
	busy        bool           // another setup holds the lock
	locks       int            // Lock calls that succeeded, minus releases
	locked      bool           // the lock was held during a Run
	version     string         // InstalledVersion
	prepared    []string       // PrepareTempRoot calls
	prepareErr  error          // PrepareTempRoot's result
	prepareWarn []string       // PrepareTempRoot's warnings
	pfWarning   string         // ProgramFilesWarning
	events      []string       // "hold <base>", "release <base>", "run", "start", "removeall"
	fail        map[string]int // file name -> failures left (-1: always)
	sleeps      int
	out         bytes.Buffer
	stdinRd     bool // stdin was read
	// Console and OpenViewer fakes: whether the console was made quiet and
	// put back, and the viewers started (exe, then args).
	consoleOff, consoleBack int
	consoleDuring           bool // a Run happened while the console was quiet
	viewers                 [][]string
	viewerErr               error
}

type stdin struct {
	f *fake
	r *strings.Reader
}

func (s *stdin) Read(p []byte) (int, error) { s.f.stdinRd = true; return s.r.Read(p) }

func newFake(t *testing.T) (*fake, *System) {
	t.Helper()
	f := &fake{fail: map[string]int{}}
	base := t.TempDir()
	self := filepath.Join(t.TempDir(), "RigControl-Setup-1.2.3.exe")
	if err := os.WriteFile(self, []byte("SETUP"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &System{
		Version: "dev",
		Payload: fstest.MapFS{
			"README.txt":    {Data: []byte("placeholder")},
			"rc.exe":        {Data: []byte("RC")},
			"rc-viewer.exe": {Data: []byte("VIEWER")},
		},
		Self:       self,
		InstallDir: filepath.Join(t.TempDir(), "RigControl"),
		DataDir:    `C:\ProgramData\RigControl`,
		TempRoot:   base,
		PrepareTempRoot: func(root string) ([]string, error) {
			f.prepared = append(f.prepared, root)
			return f.prepareWarn, f.prepareErr
		},
		Hold: func(p string, dir bool) (func(), error) {
			n := filepath.Base(p)
			if dir {
				n = "dir"
			}
			f.events = append(f.events, "hold "+n)
			return func() { f.events = append(f.events, "release "+n) }, nil
		},
		ProgramFilesWarning: func() string { return f.pfWarning },
		MkdirTemp: func(root, pattern string) (string, error) {
			d, err := os.MkdirTemp(root, pattern)
			f.temps = append(f.temps, d)
			f.roots = append(f.roots, root)
			return d, err
		},
		Run: func(exe string, args []string) (int, error) {
			f.runs = append(f.runs, append([]string{exe}, args...))
			f.locked = f.locks > 0
			f.consoleDuring = f.consoleOff > f.consoleBack
			f.events = append(f.events, "run")
			if f.onRun != nil {
				f.onRun(exe, args)
			}
			return f.code, f.runErr
		},
		Start: func(exe string, args []string) error {
			f.starts = append(f.starts, append([]string{exe}, args...))
			f.events = append(f.events, "start")
			return nil
		},
		CopyFile: CopyFile,
		Remove: func(p string) error {
			if n, ok := f.fail[filepath.Base(p)]; ok && n != 0 {
				f.fail[filepath.Base(p)] = n - 1
				return errors.New("Access is denied.")
			}
			return os.Remove(p)
		},
		RemoveAll: func(d string) error {
			f.events = append(f.events, "removeall")
			return os.RemoveAll(d)
		},
		DeleteAtReboot: func(p string) error {
			f.reboot = append(f.reboot, p)
			return nil
		},
		Lock: func() (func(), error) {
			if f.busy {
				return nil, ErrAlreadyRunning
			}
			f.locks++
			return func() { f.locks-- }, nil
		},
		Console: func() func() {
			f.consoleOff++
			return func() { f.consoleBack++ }
		},
		OpenViewer: func(exe string, args []string) error {
			f.viewers = append(f.viewers, append([]string{exe}, args...))
			f.events = append(f.events, "viewer")
			return f.viewerErr
		},
		InstalledVersion: func() string { return f.version },
		Sleep:            func(time.Duration) { f.sleeps++ },
		Stdin:            &stdin{f: f, r: strings.NewReader("\n")},
		Stdout:           &f.out,
		Stderr:           &f.out,
	}
	return f, s
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestInstall_RunsRCServiceInstall(t *testing.T) {
	f, s := newFake(t)
	s.Version = "1.2.3"
	var extracted map[string]string
	f.onRun = func(exe string, _ []string) {
		extracted = map[string]string{}
		for _, n := range []string{"rc.exe", "rc-viewer.exe", "rc-setup.exe"} {
			b, _ := os.ReadFile(filepath.Join(filepath.Dir(exe), n))
			extracted[n] = string(b)
		}
	}
	code := Run([]string{"--data-dir", `D:\rc data`}, s)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	if len(f.runs) != 1 || len(f.temps) != 1 {
		t.Fatalf("runs %q temps %q", f.runs, f.temps)
	}
	// The setup passes its copy in the protected temp folder, not the file
	// it was started from.
	want := []string{filepath.Join(f.temps[0], "rc.exe"), "service", "install", "--data-dir", `D:\rc data`, "--setup-exe", filepath.Join(f.temps[0], "rc-setup.exe")}
	if !slices.Equal(f.runs[0], want) {
		t.Fatalf("run\n got %q\nwant %q", f.runs[0], want)
	}
	if extracted["rc.exe"] != "RC" || extracted["rc-viewer.exe"] != "VIEWER" || extracted["rc-setup.exe"] != "SETUP" {
		t.Fatalf("extracted %q", extracted)
	}
	if f.roots[0] != s.TempRoot || !f.locked || f.locks != 0 {
		t.Fatalf("temp root %q (want %q), locked during run %v, locks left %d", f.roots[0], s.TempRoot, f.locked, f.locks)
	}
	if exists(f.temps[0]) {
		t.Fatal("temp folder left behind")
	}
	out := f.out.String()
	if !strings.HasPrefix(out, "RigControl Setup 1.2.3\n") || !strings.HasSuffix(out, "Press Enter to close.") || !f.stdinRd {
		t.Fatalf("output %q (stdin read %v)", out, f.stdinRd)
	}
}

func TestInstall_ExitCodePassedThrough(t *testing.T) {
	f, s := newFake(t)
	f.code = 3
	if code := Run(nil, s); code != 3 {
		t.Fatalf("exit %d", code)
	}
	if exists(f.temps[0]) || !strings.Contains(f.out.String(), "Press Enter to close") {
		t.Fatalf("temp kept or no pause: %q", f.out.String())
	}
	if !strings.Contains(f.out.String(), "did not finish") {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestInstall_Quiet(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if slices.Contains(f.runs[0], "--quiet") {
		t.Fatalf("--quiet passed to rc.exe: %q", f.runs[0])
	}
	if f.stdinRd || strings.Contains(f.out.String(), "Press Enter") {
		t.Fatalf("waited for Enter under --quiet: %q", f.out.String())
	}
}

func TestInstall_NoPayload(t *testing.T) {
	f, s := newFake(t)
	s.Payload = fstest.MapFS{"README.txt": {Data: []byte("placeholder")}}
	if code := Run(nil, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(f.out.String(), "this setup was built without its payload — run build.ps1") {
		t.Fatalf("output %q", f.out.String())
	}
	if len(f.runs) != 0 || exists(f.temps[0]) {
		t.Fatalf("runs %q, temp %q kept %v", f.runs, f.temps[0], exists(f.temps[0]))
	}
}

func TestInstall_RunFailure(t *testing.T) {
	f, s := newFake(t)
	f.runErr = errors.New("exec: blocked")
	if code := Run(nil, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(f.out.String(), "exec: blocked") || exists(f.temps[0]) {
		t.Fatalf("output %q", f.out.String())
	}
}

// --uninstall (from Installed apps) re-runs a temp copy, so the program folder
// is not locked by the running rc-setup.exe, and returns at once.
func TestUninstall_RelaunchesFromTemp(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--uninstall", "--data-dir", `D:\rc`, "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	if len(f.runs) != 0 || len(f.starts) != 1 || len(f.temps) != 1 {
		t.Fatalf("runs %q starts %q temps %q", f.runs, f.starts, f.temps)
	}
	cp := filepath.Join(f.temps[0], "rc-setup.exe")
	if f.roots[0] != s.TempRoot {
		t.Fatalf("temp root %q", f.roots[0])
	}
	want := []string{cp, "--uninstall-from-temp", s.InstallDir, "--data-dir", `D:\rc`, "--quiet"}
	if !slices.Equal(f.starts[0], want) {
		t.Fatalf("start\n got %q\nwant %q", f.starts[0], want)
	}
	if b, err := os.ReadFile(cp); err != nil || string(b) != "SETUP" {
		t.Fatalf("copy %q, %v", b, err)
	}
	if f.stdinRd {
		t.Fatal("the first process waited for Enter")
	}
}

// stageInstall fills the install dir with what install and updates leave
// there.
func stageInstall(t *testing.T, s *System, names ...string) {
	t.Helper()
	if err := os.MkdirAll(s.InstallDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(s.InstallDir, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

var allProgramFiles = []string{
	"rc.exe", "rc-viewer.exe", "rc-setup.exe",
	"rc.exe.old", "rc-viewer.exe.old", "rc.old.exe", "rc.failed.exe", "rc.trash.1733400000.exe",
	"rc-123456.exe.tmp", "rc.new.exe", "rc.new.exe.part", "update.lock",
	"rc-viewer.new.exe", "rc-viewer.new.exe.part", // a viewer update cut short
}

func TestUninstallFromTemp_RemovesProgramFolder(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, allProgramFiles...)
	code := Run([]string{"--uninstall-from-temp", s.InstallDir}, s)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
	want := []string{filepath.Join(s.InstallDir, "rc.exe"), "service", "uninstall", "--from-setup"}
	if len(f.runs) != 1 || !slices.Equal(f.runs[0], want) {
		t.Fatalf("runs %q", f.runs)
	}
	if exists(s.InstallDir) {
		left, _ := os.ReadDir(s.InstallDir)
		t.Fatalf("program folder left: %v", left)
	}
	out := f.out.String()
	for _, w := range []string{
		"RigControl Setup",
		`Your group membership and keys in C:\ProgramData\RigControl were kept`,
		"removed " + s.InstallDir,
		"Press Enter to close.",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "warning") {
		t.Fatalf("warnings:\n%s", out)
	}
}

// The running setup that started this copy may still be exiting.
func TestUninstallFromTemp_RetriesWhileSetupExits(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe", "rc-setup.exe")
	f.fail["rc-setup.exe"] = 3
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if exists(s.InstallDir) || f.sleeps != 3 || strings.Contains(f.out.String(), "warning") {
		t.Fatalf("dir kept %v, sleeps %d\n%s", exists(s.InstallDir), f.sleeps, f.out.String())
	}
}

// An open viewer cannot be deleted: a warning, never a failed uninstall.
func TestUninstallFromTemp_LockedFileIsAWarning(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe", "rc-viewer.exe", "rc-setup.exe")
	f.fail["rc-viewer.exe"] = -1
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := f.out.String()
	if !strings.Contains(out, "rc-viewer.exe is still in use: close RigControl Viewer, then delete "+s.InstallDir) {
		t.Fatalf("output %q", out)
	}
	if exists(filepath.Join(s.InstallDir, "rc.exe")) || !exists(filepath.Join(s.InstallDir, "rc-viewer.exe")) {
		t.Fatal("wrong files removed")
	}
	if f.sleeps == 0 || f.sleeps > 40 {
		t.Fatalf("sleeps %d", f.sleeps)
	}
	if !strings.Contains(out, "were kept") || !strings.Contains(out, "Press Enter to close.") {
		t.Fatalf("output %q", out)
	}
}

// Only RigControl's own files are deleted.
func TestUninstallFromTemp_ForeignFilesKept(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe", "notes.txt")
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !exists(filepath.Join(s.InstallDir, "notes.txt")) || exists(filepath.Join(s.InstallDir, "rc.exe")) {
		t.Fatal("wrong files removed")
	}
	if !strings.Contains(f.out.String(), s.InstallDir) || !strings.Contains(f.out.String(), "warning") {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestUninstallFromTemp_UninstallFailsKeepsFiles(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe", "rc-setup.exe")
	f.code = 1
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir}, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !exists(filepath.Join(s.InstallDir, "rc.exe")) || !exists(filepath.Join(s.InstallDir, "rc-setup.exe")) {
		t.Fatal("files removed after a failed uninstall")
	}
	if !strings.Contains(f.out.String(), "did not finish") || strings.Contains(f.out.String(), "were kept") {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestUninstallFromTemp_MissingRC(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc-setup.exe")
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir}, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if len(f.runs) != 0 || !exists(filepath.Join(s.InstallDir, "rc-setup.exe")) {
		t.Fatalf("runs %q", f.runs)
	}
	if !strings.Contains(f.out.String(), "repair") {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestUninstallFromTemp_DataDirAndPurge(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe")
	if code := Run([]string{"--uninstall-from-temp=" + s.InstallDir, "--data-dir=D:\\rc", "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if want := []string{filepath.Join(s.InstallDir, "rc.exe"), "service", "uninstall", "--from-setup", `--data-dir=D:\rc`}; !slices.Equal(f.runs[0], want) {
		t.Fatalf("run %q", f.runs[0])
	}
	if !strings.Contains(f.out.String(), `keys in D:\rc were kept`) {
		t.Fatalf("output %q", f.out.String())
	}

	f, s = newFake(t)
	stageInstall(t, s, "rc.exe")
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--purge", "--yes", "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(f.out.String(), "were kept") {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestUsage(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--uninstall-from-temp"}, s); code != 2 || len(f.runs)+len(f.starts) != 0 {
		t.Fatalf("exit %d runs %q", code, f.runs)
	}
	f, s = newFake(t)
	if code := Run([]string{"--help"}, s); code != 0 || !strings.Contains(f.out.String(), "--uninstall") || f.stdinRd {
		t.Fatalf("exit %d output %q", code, f.out.String())
	}
}

func TestInstallDirIsWinsvcs(t *testing.T) {
	if InstallDir != winsvc.InstallDir {
		t.Fatalf("%q != %q", InstallDir, winsvc.InstallDir)
	}
}

// A temp folder that cannot be deleted now is deleted at the next restart.
func TestInstall_TempFolderDeletedAtReboot(t *testing.T) {
	f, s := newFake(t)
	s.RemoveAll = func(string) error { return errors.New("in use") }
	if code := Run([]string{"--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	dir := f.temps[0]
	if len(f.reboot) != 4 || f.reboot[3] != dir {
		t.Fatalf("delete at reboot %q", f.reboot)
	}
	for _, p := range f.reboot[:3] {
		if filepath.Dir(p) != dir {
			t.Fatalf("delete at reboot %q", f.reboot)
		}
	}
	if !strings.Contains(f.out.String(), "warning: could not delete the temporary folder "+dir) {
		t.Fatalf("output %q", f.out.String())
	}
}

// One setup at a time.
func TestAlreadyRunning(t *testing.T) {
	f, s := newFake(t)
	f.busy = true
	if code := Run([]string{"--quiet"}, s); code != 1 || len(f.runs) != 0 {
		t.Fatalf("install: exit %d runs %q", code, f.runs)
	}
	if !strings.Contains(f.out.String(), "RigControl Setup is already running") || exists(f.temps[0]) {
		t.Fatalf("output %q", f.out.String())
	}

	f, s = newFake(t)
	f.busy = true
	stageInstall(t, s, "rc.exe")
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 1 || len(f.runs) != 0 {
		t.Fatalf("uninstall: exit %d runs %q", code, f.runs)
	}
	if !strings.Contains(f.out.String(), "RigControl Setup is already running") || !exists(filepath.Join(s.InstallDir, "rc.exe")) {
		t.Fatalf("output %q", f.out.String())
	}
}

func TestOlderVersion(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"0.3.0", "0.3.1", true},
		{"0.3.1", "0.3.1", false},
		{"0.4.0", "0.3.9", false},
		{"0.10.0", "0.9.0", false},
		{"1.0", "1.0.1", true},
		{"v0.3.0", "0.3.1", true},
		{"0.3.1-dev", "0.3.1", true},
		{"0.3.1", "0.3.1-dev", false},
		{"0.3.1-dev", "0.3.1-rc1", false},
		{"dev", "0.3.1", false},
		{"0.3.1", "dev", false},
		{"0.3.1", "", false},
		{"0.3.x", "0.4.0", false},
	} {
		if got := olderVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("olderVersion(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// The installed rc-setup.exe (or an old setup) must not downgrade by accident.
func TestInstall_RefusesOlderVersion(t *testing.T) {
	f, s := newFake(t)
	s.Version, f.version = "0.3.0", "0.3.2"
	if code := Run([]string{"--quiet"}, s); code != 1 || len(f.runs) != 0 {
		t.Fatalf("exit %d runs %q", code, f.runs)
	}
	if !strings.Contains(f.out.String(), "RigControl 0.3.2 is installed") || !strings.Contains(f.out.String(), "--force") {
		t.Fatalf("output %q", f.out.String())
	}

	// --force installs it (and is not passed to rc.exe).
	f, s = newFake(t)
	s.Version, f.version = "0.3.0", "0.3.2"
	if code := Run([]string{"--force", "--quiet"}, s); code != 0 || len(f.runs) != 1 || slices.Contains(f.runs[0], "--force") {
		t.Fatalf("exit %d runs %q", code, f.runs)
	}

	// Same or newer, and dev builds, are never refused.
	for _, v := range [][2]string{{"0.3.2", "0.3.2"}, {"0.4.0", "0.3.2"}, {"dev", "0.3.2"}, {"0.3.0", "dev"}} {
		f, s = newFake(t)
		s.Version, f.version = v[0], v[1]
		if code := Run([]string{"--quiet"}, s); code != 0 {
			t.Fatalf("setup %s over %s: exit %d\n%s", v[0], v[1], code, f.out.String())
		}
	}
}

// --uninstall-from-temp only ever empties RigControl's program folder.
func TestUninstallFromTemp_OnlyTheProgramFolder(t *testing.T) {
	f, s := newFake(t)
	other := t.TempDir()
	keep := filepath.Join(other, "rc.exe")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"--uninstall-from-temp", other, "--quiet"}, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if len(f.runs) != 0 || !exists(keep) || !strings.Contains(f.out.String(), "not RigControl's program folder") {
		t.Fatalf("runs %q output %q", f.runs, f.out.String())
	}
	// Case and a trailing separator do not matter.
	f, s = newFake(t)
	stageInstall(t, s, "rc.exe")
	if code := Run([]string{"--uninstall-from-temp", strings.ToUpper(s.InstallDir) + string(filepath.Separator), "--quiet"}, s); code != 0 && filepath.Separator == '\\' {
		t.Fatalf("exit %d\n%s", code, f.out.String())
	}
}

func TestUninstallFromTemp_RefusesLinkedFolder(t *testing.T) {
	f, s := newFake(t)
	target := t.TempDir()
	keep := filepath.Join(target, "rc.exe")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirLink(t, target, s.InstallDir)
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if len(f.runs) != 0 || !exists(keep) || !strings.Contains(f.out.String(), "is a link") {
		t.Fatalf("runs %q output %q", f.runs, f.out.String())
	}
}

// The uninstall's temp copy has itself and its folder deleted at the next
// restart; a setup run from anywhere else does not.
func TestUninstallFromTemp_CopyDeletedAtReboot(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe")
	dir := filepath.Join(s.TempRoot, "rigcontrol-uninstall-abc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.Self = filepath.Join(dir, "rc-setup.exe")
	if err := os.WriteFile(s.Self, []byte("SETUP"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if want := []string{s.Self, dir, s.TempRoot}; !slices.Equal(f.reboot, want) {
		t.Fatalf("delete at reboot %q, want %q", f.reboot, want)
	}

	f, s = newFake(t) // Self outside TempRoot
	stageInstall(t, s, "rc.exe")
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 0 || len(f.reboot) != 0 {
		t.Fatalf("exit %d, delete at reboot %q", code, f.reboot)
	}
}

// The warning names the files that are still in use.
func TestUninstallFromTemp_LockedFileNamed(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe", "rc-setup.exe")
	f.fail["rc.exe"] = -1
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "warning: rc.exe is still in use: close the program using it, then delete " + s.InstallDir
	if out := f.out.String(); !strings.Contains(out, want) || strings.Contains(out, "Viewer") {
		t.Fatalf("output %q", out)
	}
}

// The protected temp root is prepared before any temp folder is made in it;
// what it could not fix is a warning, a hard failure (e.g. a link) stops.
func TestPrepareTempRoot(t *testing.T) {
	for _, args := range [][]string{{"--quiet"}, {"--uninstall", "--quiet"}} {
		f, s := newFake(t)
		f.prepareWarn = []string{`C:\Program Files\RigControl.tmp is not protected even after resetting its permissions`}
		if code := Run(args, s); code != 0 || !slices.Equal(f.prepared, []string{s.TempRoot}) {
			t.Fatalf("%q: exit %d prepared %q", args, code, f.prepared)
		}
		if !strings.Contains(f.out.String(), `warning: C:\Program Files\RigControl.tmp is not protected`) {
			t.Fatalf("%q: output %q", args, f.out.String())
		}
		f, s = newFake(t)
		f.prepareErr = errors.New(`C:\Program Files\RigControl.tmp is a link or not a folder`)
		if code := Run(args, s); code != 1 || len(f.temps)+len(f.runs)+len(f.starts) != 0 {
			t.Fatalf("%q: exit %d temps %q runs %q starts %q", args, code, f.temps, f.runs, f.starts)
		}
		if !strings.Contains(f.out.String(), "is a link") {
			t.Fatalf("%q: output %q", args, f.out.String())
		}
	}
}

// The folder and every exe in it are held from right after they are written
// until rc.exe has run, and released before the folder is deleted.
func TestInstall_HoldsUntilRun(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := []string{
		"hold dir", "hold rc-setup.exe", "hold rc.exe", "hold rc-viewer.exe", "run",
		"release rc-viewer.exe", "release rc.exe", "release rc-setup.exe", "release dir", "removeall",
	}
	if !slices.Equal(f.events, want) {
		t.Fatalf("events\n got %q\nwant %q", f.events, want)
	}
}

// The uninstall copy and its folder are held until the copy has started.
func TestUninstall_HoldsUntilStart(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--uninstall", "--quiet"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := []string{"hold dir", "hold rc-setup.exe", "start", "release rc-setup.exe", "release dir"}
	if !slices.Equal(f.events, want) {
		t.Fatalf("events\n got %q\nwant %q", f.events, want)
	}
}

// A file that cannot be held stops the install before anything runs.
func TestInstall_HoldFailureStops(t *testing.T) {
	f, s := newFake(t)
	s.Hold = func(p string, dir bool) (func(), error) {
		if filepath.Base(p) == "rc.exe" {
			return nil, errors.New("sharing violation")
		}
		return func() {}, nil
	}
	if code := Run([]string{"--quiet"}, s); code != 1 || len(f.runs) != 0 {
		t.Fatalf("exit %d runs %q", code, f.runs)
	}
	if !strings.Contains(f.out.String(), "could not lock") || exists(f.temps[0]) {
		t.Fatalf("output %q", f.out.String())
	}
}

// An unprotected Program Files is a warning in the uninstall, never a refusal.
func TestUninstallFromTemp_ProgramFilesWarning(t *testing.T) {
	f, s := newFake(t)
	stageInstall(t, s, "rc.exe")
	f.pfWarning = `C:\Program Files on this PC is owned by PC\me, not by Windows (TrustedInstaller).`
	if code := Run([]string{"--uninstall-from-temp", s.InstallDir, "--quiet"}, s); code != 0 || len(f.runs) != 1 {
		t.Fatalf("exit %d runs %q", code, f.runs)
	}
	if !strings.Contains(f.out.String(), "warning: "+f.pfWarning) {
		t.Fatalf("output %q", f.out.String())
	}
}

// A relaunch that fails does not leave its temp folder behind.
func TestUninstall_RelaunchFailureRemovesTemp(t *testing.T) {
	f, s := newFake(t)
	s.Start = func(string, []string) error { return errors.New("blocked") }
	if code := Run([]string{"--uninstall", "--quiet"}, s); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if len(f.temps) != 1 || exists(f.temps[0]) || !strings.Contains(f.out.String(), "blocked") {
		t.Fatalf("temps %q kept %v output %q", f.temps, len(f.temps) == 1 && exists(f.temps[0]), f.out.String())
	}

	f, s = newFake(t)
	s.CopyFile = func(string, string) error { return errors.New("disk full") }
	if code := Run([]string{"--uninstall", "--quiet"}, s); code != 1 || exists(f.temps[0]) || len(f.starts) != 0 {
		t.Fatalf("exit %d starts %q", code, f.starts)
	}
}

// A refused uninstall still has its temp copy deleted at the next restart.
func TestUninstallFromTemp_RefusedStillCleansUp(t *testing.T) {
	for name, prep := range map[string]func(f *fake, s *System) []string{
		"wrong folder": func(f *fake, s *System) []string { return []string{"--uninstall-from-temp", t.TempDir(), "--quiet"} },
		"busy": func(f *fake, s *System) []string {
			f.busy = true
			return []string{"--uninstall-from-temp", s.InstallDir, "--quiet"}
		},
	} {
		f, s := newFake(t)
		stageInstall(t, s, "rc.exe")
		dir := filepath.Join(s.TempRoot, "rigcontrol-uninstall-abc")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		s.Self = filepath.Join(dir, "rc-setup.exe")
		if err := os.WriteFile(s.Self, []byte("SETUP"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code := Run(prep(f, s), s); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if want := []string{s.Self, dir, s.TempRoot}; !slices.Equal(f.reboot, want) {
			t.Fatalf("%s: delete at reboot %q, want %q", name, f.reboot, want)
		}
	}
}

// A work folder that is not the one the setup made stops it.
func TestWorkFolderChanged(t *testing.T) {
	for _, args := range [][]string{{"--quiet"}, {"--uninstall", "--quiet"}} {
		f, s := newFake(t)
		s.Hold = func(string, bool) (func(), error) { return nil, ErrWorkFolderChanged }
		if code := Run(args, s); code != 1 || len(f.runs)+len(f.starts) != 0 {
			t.Fatalf("%q: exit %d runs %q starts %q", args, code, f.runs, f.starts)
		}
		if !strings.Contains(f.out.String(), "RigControl Setup's work folder was changed by another program — stopped") {
			t.Fatalf("%q: output %q", args, f.out.String())
		}
	}
}

func TestInstall_OpensViewerAfterSuccess(t *testing.T) {
	f, s := newFake(t)
	if code := Run([]string{"--data-dir", `D:\rc data`, "--force"}, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := []string{filepath.Join(s.InstallDir, "rc-viewer.exe"), "--data-dir", `D:\rc data`}
	if len(f.viewers) != 1 || !slices.Equal(f.viewers[0], want) {
		t.Fatalf("viewers %q, want %q", f.viewers, want)
	}
	out := f.out.String()
	if !strings.Contains(out, "RigControl Viewer is open.") || !strings.HasSuffix(out, "Press Enter to close.") {
		t.Fatalf("output %q", out)
	}
	// After the install, before the pause.
	if i, j := slices.Index(f.events, "run"), slices.Index(f.events, "viewer"); i < 0 || j < i {
		t.Fatalf("events %q", f.events)
	}
}

func TestInstall_ViewerNotOpenedWhenInstallFailsOrQuiet(t *testing.T) {
	f, s := newFake(t)
	f.code = 1
	Run(nil, s)
	if len(f.viewers) != 0 || strings.Contains(f.out.String(), "Viewer is open") {
		t.Fatalf("viewer opened after a failed install: %q", f.viewers)
	}
	f, s = newFake(t)
	Run([]string{"--quiet"}, s)
	if len(f.viewers) != 0 {
		t.Fatalf("viewer opened under --quiet: %q", f.viewers)
	}
}

func TestInstall_ViewerFailureIsAHint(t *testing.T) {
	f, s := newFake(t)
	f.viewerErr = errors.New("no desktop is running")
	if code := Run(nil, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := f.out.String()
	if strings.Contains(out, "Viewer is open") || !strings.Contains(out, "Open RigControl Viewer from the Start menu") || !strings.Contains(out, "no desktop is running") {
		t.Fatalf("output %q", out)
	}
}

func TestViewerArgs(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{nil, nil},
		{[]string{"--force"}, nil},
		{[]string{"--data-dir", `D:\x`, `--pipe=\\.\pipe\p`}, []string{"--data-dir", `D:\x`, "--pipe", `\\.\pipe\p`}},
		{[]string{`--data-dir=D:\x`}, []string{"--data-dir", `D:\x`}},
	} {
		if got := viewerArgs(c.in); !slices.Equal(got, c.want) {
			t.Errorf("viewerArgs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestConsoleQuietDuringInstallAndRestored(t *testing.T) {
	f, s := newFake(t)
	Run(nil, s)
	if f.consoleOff != 1 || f.consoleBack != 1 || !f.consoleDuring {
		t.Fatalf("console off %d back %d during run %v", f.consoleOff, f.consoleBack, f.consoleDuring)
	}
}

// The uninstall's first process hands the console to its copy, which makes it quiet itself.
func TestConsoleUntouchedWhereAnotherProgramTakesOver(t *testing.T) {
	f, s := newFake(t)
	Run([]string{"--uninstall"}, s)
	if f.consoleOff != 0 {
		t.Fatalf("console changed by the relaunching process")
	}
	f, s = newFake(t)
	Run([]string{"--uninstall-from-temp", s.InstallDir}, s)
	if f.consoleOff != 1 || f.consoleBack != 1 {
		t.Fatalf("console off %d back %d", f.consoleOff, f.consoleBack)
	}
}

func TestQuietConsoleMode(t *testing.T) {
	const processed, lineInput, echo, quick, insert, ext = 0x1, 0x2, 0x4, 0x40, 0x20, 0x80
	in := uint32(processed | lineInput | echo | quick | insert)
	got := quietConsoleMode(in)
	if got&quick != 0 || got&insert != 0 || got&ext == 0 {
		t.Fatalf("mode %#x", got)
	}
	if got&(processed|lineInput|echo) != processed|lineInput|echo {
		t.Fatalf("other bits lost: %#x", got)
	}
}

func TestCheckSameUser(t *testing.T) {
	const a, b = "S-1-5-21-1-2-3-1001", "S-1-5-21-1-2-3-1002"
	if err := checkSameUser(a, a); err != nil {
		t.Fatal(err)
	}
	if err := checkSameUser(a, strings.ToLower(a)); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{a, b}, {"", a}, {a, ""}} {
		if err := checkSameUser(c[0], c[1]); !errors.Is(err, ErrOtherUser) {
			t.Errorf("checkSameUser(%q, %q) = %v", c[0], c[1], err)
		}
	}
}

// A desktop that belongs to another user ends in the Start-menu hint, not in a viewer started there.
func TestInstall_OtherUsersDesktopGetsTheHint(t *testing.T) {
	f, s := newFake(t)
	f.viewerErr = ErrOtherUser
	if code := Run(nil, s); code != 0 {
		t.Fatalf("exit %d", code)
	}
	out := f.out.String()
	if strings.Contains(out, "Viewer is open") || !strings.Contains(out, "Open RigControl Viewer from the Start menu") {
		t.Fatalf("output %q", out)
	}
}
