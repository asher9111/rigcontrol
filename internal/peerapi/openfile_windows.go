package peerapi

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/fsops"
)

// openShared opens path for reading while letting other processes keep
// reading, writing and deleting it (imaging software may still be writing).
func openShared(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(fsops.LongPath(path))
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

func isSharingViolation(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
