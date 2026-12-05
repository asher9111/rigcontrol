//go:build windows

package setup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"rigcontrol/internal/acl"
)

// adminOnlySDDL is the security descriptor of the setup's folders: owned by
// Administrators, with a DACL (not inherited) that lets only SYSTEM and
// Administrators in.
//
// The setup runs elevated and starts programs from its temp folders, so no
// non-elevated program may swap them. The protection is open handles, which
// work whatever the folder permissions are: from right after it is made
// until the program in it has started, the setup holds each run's folder
// and every exe it writes there open without FILE_SHARE_DELETE (holdPath;
// exes also without FILE_SHARE_WRITE). Then the folder cannot be renamed or
// deleted, nor can its parents (NTFS refuses to rename a folder with open
// handles below it), and the exes cannot be changed, renamed or deleted;
// TestHoldPath checks this. Permissions are a second layer: the folders are
// made in <Program Files>\RigControl.tmp (tempRootPath, from the known-folder
// API, not the environment), which prepareTempRoot creates with this
// descriptor, or checks and resets to it; each run's folder gets it too. If
// RigControl.tmp is still not protected after the reset, the setup warns and
// carries on; Program Files itself is only checked (acl.ProgramFilesWarning)
// and never changed. What is not covered: the setup reads its own exe once,
// from where it was started (e.g. Downloads), as its first step.
const adminOnlySDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// tempRootName is the setup's folder in Program Files.
const tempRootName = "RigControl.tmp"

// tempRootPath is <Program Files>\RigControl.tmp, or "" if Windows does not
// say where Program Files is.
func tempRootPath() string {
	pf, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil || pf == "" {
		return ""
	}
	return filepath.Join(pf, tempRootName)
}

// verifyPath runs acl.CheckProtected on path's owner and DACL.
func verifyPath(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return acl.CheckProtected(sd)
}

// prepareTempRoot makes sure root (<Program Files>\RigControl.tmp) is a
// folder, protected if possible; see adminOnlySDDL. What could not be made
// protected comes back as warnings.
func prepareTempRoot(root string) ([]string, error) {
	if root == "" {
		return nil, errors.New("could not find the Program Files folder")
	}
	return prepareTempRootWith(root, adminOnlySDDL, verifyPath)
}

// prepareTempRootWith is prepareTempRoot with the descriptor and the check
// injectable (tests use their own account, not Administrators).
func prepareTempRootWith(root, sddl string, verify func(string) error) ([]string, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := createDir(root, sd); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, fmt.Errorf("create %s: %w", root, err)
		}
		if fi, err = os.Lstat(root); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	}
	// A link would take the elevated writes somewhere else.
	if fi.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("%s is a link or not a folder; delete it, then run the setup again", root)
	}
	if verify(root) == nil {
		return nil, nil
	}
	// Ours, and we are elevated: put the protected descriptor back.
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner, nil, dacl, nil); err != nil {
		return []string{fmt.Sprintf("could not reset the permissions of %s (%v); carrying on", root, err)}, nil
	}
	if err := verify(root); err != nil {
		return []string{fmt.Sprintf("%s is not protected even after resetting its permissions (%v); carrying on", root, err)}, nil
	}
	return nil, nil
}

// createDir makes dir with the security descriptor sd.
func createDir(dir string, sd *windows.SECURITY_DESCRIPTOR) error {
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(p, sa)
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

// holdPath opens path so that, until release, nobody can delete or rename it
// (no FILE_SHARE_DELETE) and, for a file, nobody can write it (no
// FILE_SHARE_WRITE). Reading and running it stay possible.
func holdPath(path string, dir bool) (release func(), err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	share, flags := uint32(windows.FILE_SHARE_READ), uint32(0)
	if dir {
		share |= windows.FILE_SHARE_WRITE
		flags = windows.FILE_FLAG_BACKUP_SEMANTICS
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "hold", Path: path, Err: err}
	}
	return func() { windows.CloseHandle(h) }, nil
}
