package setup

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"time"

	"rigcontrol/internal/acl"
	"rigcontrol/internal/config"
)

// NewSystem is the real PC: payload holds the embedded rc.exe and
// rc-viewer.exe; programs run on this console.
func NewSystem(payload fs.FS, version string) *System {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	return &System{
		Version:             version,
		Payload:             payload,
		Self:                self,
		InstallDir:          InstallDir,
		DataDir:             config.BuiltinDataDir(),
		TempRoot:            tempRootPath(),
		PrepareTempRoot:     prepareTempRoot,
		Hold:                holdPath,
		ProgramFilesWarning: acl.ProgramFilesWarning,
		MkdirTemp:           mkdirTempAdminOnly,
		Run:                 runAttached,
		Start:               startAttached,
		Console:             consoleGuard,
		OpenViewer:          openViewerAsShellUser,
		CopyFile:            CopyFile,
		Remove:              os.Remove,
		RemoveAll:           os.RemoveAll,
		Sleep:               time.Sleep,
		DeleteAtReboot:      moveFileDelayed,
		Lock:                lockSetup,
		InstalledVersion:    installedVersion,
		Stdin:               os.Stdin,
		Stdout:              os.Stdout,
		Stderr:              os.Stderr,
	}
}

// command is exe on this console (same window, same input).
func command(exe string, args []string) *exec.Cmd {
	c := exec.Command(exe, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	return c
}

func runAttached(exe string, args []string) (int, error) {
	err := command(exe, args).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func startAttached(exe string, args []string) error {
	c := command(exe, args)
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}
