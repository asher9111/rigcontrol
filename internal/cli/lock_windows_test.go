package cli_test

import (
	"testing"

	"golang.org/x/sys/windows"

	"rigcontrol/internal/fsops"
)

// lockFile holds path open with no sharing until the test ends.
func lockFile(t *testing.T, path string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(fsops.LongPath(path))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { windows.CloseHandle(h) })
}
