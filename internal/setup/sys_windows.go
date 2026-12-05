//go:build windows

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// adminOnlySDDL is the security descriptor of the setup's temp folders:
// owned by Administrators, with a DACL (not inherited) that lets only SYSTEM
// and Administrators in.
//
// The setup runs elevated and starts programs from these folders. They are
// made in %SystemRoot%\Temp (systemTempRoot), where a non-elevated program
// may at most add its own entries: it cannot rename or delete the setup's
// folder (no delete-child right there), nor, with this DACL, change, add or
// delete anything in it. (In %TEMP% the user could rename the folder away
// and put their own in its place.) What is not covered: the setup reads its
// own exe once, from where it was started (e.g. Downloads), as its first step.
const adminOnlySDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// systemTempRoot is %SystemRoot%\Temp, the Windows folder taken from the API
// (GetSystemWindowsDirectory) rather than from the environment.
func systemTempRoot() string {
	win, err := windows.GetSystemWindowsDirectory()
	if err != nil || win == "" {
		win = `C:\Windows`
	}
	return filepath.Join(win, "Temp")
}

// mkdirTempAdminOnly makes a new folder in root with adminOnlySDDL set when
// it is created (there is no moment with an inherited DACL).
func mkdirTempAdminOnly(root, pattern string) (string, error) {
	return mkdirTempSD(root, pattern, adminOnlySDDL)
}

// mkdirTempSD makes a new folder in parent named after pattern (its last "*"
// replaced by a random string) with the security descriptor sddl.
func mkdirTempSD(parent, pattern, sddl string) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return "", err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	prefix, suffix := pattern, ""
	if i := strings.LastIndex(pattern, "*"); i >= 0 {
		prefix, suffix = pattern[:i], pattern[i+1:]
	}
	for range 100 {
		var b [8]byte
		_, _ = rand.Read(b[:])
		dir := filepath.Join(parent, prefix+hex.EncodeToString(b[:])+suffix)
		p, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return "", err
		}
		err = windows.CreateDirectory(p, sa)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return "", &os.PathError{Op: "mkdir", Path: dir, Err: err}
		}
	}
	return "", errors.New("could not find a free temporary folder name in " + parent)
}

// moveFileDelayed has Windows delete path at the next restart.
func moveFileDelayed(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

// setupMutex is the machine-wide lock one running setup holds.
const setupMutex = `Global\RigControlSetup`

func lockSetup() (func(), error) {
	name, err := windows.UTF16PtrFromString(setupMutex)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(h)
		return nil, ErrAlreadyRunning
	}
	if err != nil {
		return nil, err
	}
	return func() { windows.CloseHandle(h) }, nil
}

// uninstallKey is RigControl's Installed-apps entry (winsvc writes it).
const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\RigControl`

func installedVersion() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, uninstallKey, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue("DisplayVersion")
	if err != nil {
		return ""
	}
	return v
}
