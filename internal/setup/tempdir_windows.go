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
)

// adminOnlySDDL is the DACL of the setup's temp folders: SYSTEM and
// Administrators only, not inherited from %TEMP%. The setup runs elevated
// and starts the programs it puts there; a non-elevated program of the same
// account must not be able to swap them or plant a DLL next to them.
const adminOnlySDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// mkdirTempAdminOnly is os.MkdirTemp("", pattern) with adminOnlySDDL set when
// the folder is created (so there is no moment with the inherited DACL).
func mkdirTempAdminOnly(pattern string) (string, error) {
	return mkdirTempSD(os.TempDir(), pattern, adminOnlySDDL)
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
